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

// RedirectBanlvDownload serves a tagged installer (unsigned Windows exe, or a Mac
// DMG prepared with an attribution placeholder) or sends the user to the
// original file with URL-based attribution.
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
		if platform == "mac" && streamTaggedMacImage(c, client, u, code) {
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

	tag := banlvInstallerTag(code)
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

// Keep this fixed-width ASCII format in sync with installer.nsh,
// dmg-aff-tag.py and downloadSource.ts.
func banlvInstallerTag(code string) string {
	prefix := "BANLVAFF01" + code + strings.Repeat("_", 32-len(code))
	return fmt.Sprintf("%s%08x", prefix, crc32.ChecksumIEEE([]byte(prefix)))
}

// banlvMacPlaceholder is the com.apple.application-instance value that
// scripts/banlv/dmg-aff-tag.py leaves uncompressed inside the DMG.
const banlvMacPlaceholder = "BANLVAFF01________________________________PLACEHLD"

type macTagSegment struct{ offset, from, length int64 }

// parseMacTagMeta reads x-cos-meta-banlv-aff: "v1;<size>;<offset>:<from>:<len>,...".
func parseMacTagMeta(value string, size int64) ([]macTagSegment, bool) {
	fields := strings.Split(value, ";")
	if len(fields) != 3 || fields[0] != "v1" || fields[1] != strconv.FormatInt(size, 10) || fields[2] == "" {
		return nil, false
	}
	var segments []macTagSegment
	next := int64(0)
	for _, part := range strings.Split(fields[2], ",") {
		numbers := strings.Split(part, ":")
		if len(numbers) != 3 {
			return nil, false
		}
		var values [3]int64
		for i, number := range numbers {
			value, err := strconv.ParseInt(number, 10, 64)
			if err != nil || value < 0 {
				return nil, false
			}
			values[i] = value
		}
		segment := macTagSegment{offset: values[0], from: values[1], length: values[2]}
		if segment.offset < next || segment.length == 0 || segment.from+segment.length > int64(len(banlvMacPlaceholder)) ||
			segment.offset > size-segment.length {
			return nil, false
		}
		next = segment.offset + segment.length
		segments = append(segments, segment)
	}
	return segments, len(segments) <= 8
}

// The DMG has no UDIF checksums, so overwriting the placeholder bytes in the
// stream is enough; the app's code signature does not cover the xattr.
func streamTaggedMacImage(c *gin.Context, client *http.Client, target *url.URL, code string) bool {
	if target.Scheme != "https" || target.Host != banlvCOSHost || target.User != nil ||
		!strings.HasPrefix(target.Path, "/banlv/download/") || !strings.EqualFold(path.Ext(target.Path), ".dmg") {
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
	if response.StatusCode != http.StatusOK || response.ContentLength <= 0 {
		return false
	}
	if encoding := response.Header.Get("Content-Encoding"); encoding != "" && encoding != "identity" {
		return false
	}
	segments, ok := parseMacTagMeta(response.Header.Get("X-Cos-Meta-Banlv-Aff"), response.ContentLength)
	if !ok {
		return false
	}

	disposition := response.Header.Get("Content-Disposition")
	if disposition == "" {
		disposition = `attachment; filename="Banlv.dmg"`
	}
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", disposition)
	c.Header("Content-Length", strconv.FormatInt(response.ContentLength, 10))
	c.Header("Accept-Ranges", "none")
	c.Status(http.StatusOK)

	tag := banlvInstallerTag(code)
	position := int64(0)
	buffer := make([]byte, len(banlvMacPlaceholder))
	for _, segment := range segments {
		if _, err := io.CopyN(c.Writer, response.Body, segment.offset-position); err != nil {
			return true
		}
		original := buffer[:segment.length]
		if _, err := io.ReadFull(response.Body, original); err != nil {
			return true
		}
		// Only replace an intact placeholder; anything else passes through unchanged.
		window := segment.from + segment.length
		if string(original) == banlvMacPlaceholder[segment.from:window] {
			_, err = io.WriteString(c.Writer, tag[segment.from:window])
		} else {
			_, err = c.Writer.Write(original)
		}
		if err != nil {
			return true
		}
		position = segment.offset + segment.length
	}
	_, _ = io.CopyN(c.Writer, response.Body, response.ContentLength-position)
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
