package controller

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

// RedirectBanlvDownload serves /dl/:platform?aff=CODE. It records the download
// for IP attribution and keeps the code on the installer URL: the operating
// system saves that URL next to the downloaded file, and the desktop app reads
// it back after installation. The target host is never taken from the request.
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
			if u, err := url.Parse(target); err == nil {
				query := u.Query()
				query.Set("aff", code)
				u.RawQuery = query.Encode()
				target = u.String()
			}
		}
	}
	c.Redirect(http.StatusFound, target)
}
