package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	cos "github.com/tencentyun/cos-go-sdk-v5"
)

const banlvCOSHost = "banlv-dl-1476083927.cos.ap-guangzhou.myqcloud.com"

// signedBanlvInstallerURL signs the response header override, not just the object URL.
// COS rejects response-content-disposition on anonymous GET requests.
func signedBanlvInstallerURL(target, code, secretID, secretKey string) (string, error) {
	if secretID == "" || secretKey == "" {
		return "", errors.New("COS signing credentials are missing")
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Host != banlvCOSHost || u.User != nil || !strings.HasPrefix(u.Path, "/banlv/download/") {
		return "", errors.New("download target is not the Banlv COS installer bucket")
	}
	extension := strings.ToLower(path.Ext(u.Path))
	if extension != ".dmg" && extension != ".exe" {
		return "", errors.New("download target is not an installer")
	}
	if len(code) == 0 || len(code) > 32 {
		return "", errors.New("invalid invitation code")
	}
	for _, char := range code {
		if !((char >= '0' && char <= '9') || (char >= 'A' && char <= 'Z') || (char >= 'a' && char <= 'z')) {
			return "", errors.New("invalid invitation code")
		}
	}
	bucketURL := &url.URL{Scheme: u.Scheme, Host: u.Host}
	client := cos.NewClient(&cos.BaseURL{BucketURL: bucketURL}, &http.Client{})
	query := u.Query()
	query.Set("aff", code)
	query.Set("response-content-disposition", fmt.Sprintf(`attachment; filename="Banlv-%s%s"`, code, extension))
	signed, err := client.Object.GetPresignedURL(context.Background(), http.MethodGet, strings.TrimPrefix(u.Path, "/"), secretID, secretKey, 5*time.Minute, &cos.PresignedURLOptions{Query: &query})
	if err != nil {
		return "", err
	}
	return signed.String(), nil
}

// RedirectBanlvDownload records the download and redirects to the configured
// installer object. Valid codes get a signed, coded filename when COS credentials
// are present; otherwise the old URL-based attribution remains available.
func RedirectBanlvDownload(c *gin.Context) {
	var target string
	switch c.Param("platform") {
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
	if code != "" && len(code) <= 32 {
		if _, err := affPreviewForCode(code); err == nil {
			// A failed attribution record must never block the download itself.
			if err := model.RecordAffDownloadOnce(code, publicClientIP(c), c.Request.UserAgent()); err != nil {
				common.SysLog(common.LogText("failed to record invite download: %s", err.Error()))
			}
			if signed, err := signedBanlvInstallerURL(target, code, os.Getenv("BANLV_COS_SECRET_ID"), os.Getenv("BANLV_COS_SECRET_KEY")); err == nil {
				target = signed
			} else if u, err := url.Parse(target); err == nil {
				query := u.Query()
				query.Set("aff", code)
				u.RawQuery = query.Encode()
				target = u.String()
			}
		}
	}
	c.Redirect(http.StatusFound, target)
}
