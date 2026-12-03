package controller

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

const banlvCOSHost = "banlv-dl-1476083927.cos.ap-guangzhou.myqcloud.com"

var banlvInstallerClient = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 15 * time.Second
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}()

// RedirectBanlvDownload serves a tagged unsigned Windows installer or sends the
// user to the original file with URL-based attribution.
func RedirectBanlvDownload(c *gin.Context) {
	redirectBanlvDownload(c, banlvInstallerClient)
}

func redirectBanlvDownload(c *gin.Context, client *http.Client) {
	platform := c.Param("platform")
	var target string
	switch platform {
	case "mac":
		target = common.BanlvDownloadMacURL
	case "win":
		target = common.BanlvDownloadWinURL
	default:
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "no-store")
	code := strings.TrimSpace(c.Query("aff"))
	if code == "" || len(code) > 32 || strings.ContainsFunc(code, func(ch rune) bool {
		return !(ch >= '0' && ch <= '9' || ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z')
	}) {
		c.Redirect(http.StatusFound, target)
		return
	}
	if _, err := affPreviewForCode(code); err != nil {
		c.Redirect(http.StatusFound, target)
		return
	}
	// A failed attribution record must never block the download itself.
	if err := model.RecordAffDownloadOnce(code, publicClientIP(c), c.Request.UserAgent()); err != nil {
		common.SysLog(common.LogText("failed to record invite download: %s", err.Error()))
	}
	if u, err := url.Parse(target); err == nil {
		if platform == "win" && streamTaggedWindowsInstaller(c, client, u, code) {
			return
		}
		query := u.Query()
		query.Set("aff", code)
		u.RawQuery = query.Encode()
		target = u.String()
	}
	c.Redirect(http.StatusFound, target)
}

func streamTaggedWindowsInstaller(c *gin.Context, client *http.Client, target *url.URL, code string) bool {
	if target.Scheme != "https" || target.Host != banlvCOSHost || target.User != nil ||
		!strings.HasPrefix(target.Path, "/banlv/download/") || !strings.EqualFold(path.Ext(target.Path), ".exe") {
		return false
	}

	request, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, target.String(), nil)
	if err != nil {
		return false
	}
	request.Header.Set("Accept-Encoding", "identity")
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()

	// Keep this fixed-width ASCII format in sync with installer.nsh and downloadSource.ts.
	prefix := "BANLVAFF01" + code + strings.Repeat("_", 32-len(code))
	tag := fmt.Sprintf("%s%08x", prefix, crc32.ChecksumIEEE([]byte(prefix)))
	if response.StatusCode != http.StatusOK || response.ContentLength <= 0 ||
		response.ContentLength > math.MaxInt64-int64(len(tag)) {
		return false
	}
	if encoding := response.Header.Get("Content-Encoding"); encoding != "" && encoding != "identity" {
		return false
	}
	body := bufio.NewReaderSize(response.Body, 4096)
	// Raw EOF appends break Authenticode. When Windows signing ships, use a tag
	// in the Authenticode excluded area (Google Omaha certificate_tag).
	if !isUnsignedWindowsPE(body) {
		return false
	}

	disposition := response.Header.Get("Content-Disposition")
	if disposition == "" {
		disposition = `attachment; filename="Banlv-Windows.exe"`
	}
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", disposition)
	c.Header("Content-Length", strconv.FormatInt(response.ContentLength+int64(len(tag)), 10))
	c.Header("Accept-Ranges", "none")
	c.Status(http.StatusOK)

	// The tag belongs at EOF of the complete original file. A truncated COS
	// response leaves the client with a short download instead of a tagged prefix.
	if _, err := io.CopyN(c.Writer, body, response.ContentLength); err == nil {
		_, _ = io.WriteString(c.Writer, tag)
	}
	return true
}

// Check the PE certificate directory from the same response we will stream.
// Unrecognized headers fall back to the unmodified download.
func isUnsignedWindowsPE(reader *bufio.Reader) bool {
	dos, err := reader.Peek(64)
	if err != nil || string(dos[:2]) != "MZ" {
		return false
	}
	peOffset := int(binary.LittleEndian.Uint32(dos[60:]))
	if peOffset < 64 || peOffset > reader.Size()-24 {
		return false
	}
	headers, err := reader.Peek(peOffset + 24)
	if err != nil || string(headers[peOffset:peOffset+4]) != "PE\x00\x00" {
		return false
	}
	size := int(binary.LittleEndian.Uint16(headers[peOffset+20:]))
	optionalStart := peOffset + 24
	if size < 2 || size > reader.Size()-optionalStart {
		return false
	}
	headers, err = reader.Peek(optionalStart + size)
	if err != nil {
		return false
	}
	optional := headers[optionalStart:]
	var countOffset int
	switch binary.LittleEndian.Uint16(optional) {
	case 0x10b: // PE32
		countOffset = 92
	case 0x20b: // PE32+
		countOffset = 108
	default:
		return false
	}
	certOffset := countOffset + 4 + 4*8
	return len(optional) >= certOffset+8 && binary.LittleEndian.Uint32(optional[countOffset:]) > 4 &&
		binary.LittleEndian.Uint64(optional[certOffset:]) == 0
}
