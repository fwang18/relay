package controller

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestBanlvInstallerSignedURLUsesCodedFilename(t *testing.T) {
	target := "https://banlv-dl-1476083927.cos.ap-guangzhou.myqcloud.com/banlv/download/banlv-mac-arm64-2026-11-23.dmg"
	signed, err := signedBanlvInstallerURL(target, "cI7Z", "test-id", "test-key")
	assert.NoError(t, err)
	u, err := url.Parse(signed)
	assert.NoError(t, err)
	assert.Equal(t, "banlv-dl-1476083927.cos.ap-guangzhou.myqcloud.com", u.Host)
	assert.Equal(t, "/banlv/download/banlv-mac-arm64-2026-11-23.dmg", u.Path)
	assert.Equal(t, "cI7Z", u.Query().Get("aff"))
	assert.Equal(t, `attachment; filename="Banlv-cI7Z.dmg"`, u.Query().Get("response-content-disposition"))
	assert.NotEmpty(t, u.Query().Get("q-signature"))
	assert.True(t, strings.Contains(u.Query().Get("q-url-param-list"), "response-content-disposition"))
}

func TestBanlvInstallerSignedURLRejectsOtherHostsAndMissingCredentials(t *testing.T) {
	target := "https://banlv-dl-1476083927.cos.ap-guangzhou.myqcloud.com/banlv/download/banlv-windows-x64.exe"
	_, err := signedBanlvInstallerURL(target, "cI7Z", "", "")
	assert.Error(t, err)
	_, err = signedBanlvInstallerURL("https://evil.example/banlv/download/setup.exe", "cI7Z", "test-id", "test-key")
	assert.Error(t, err)
	_, err = signedBanlvInstallerURL(target, "bad-code", "test-id", "test-key")
	assert.Error(t, err)
}

func TestBanlvInstallerSignedURLCOSResponse(t *testing.T) {
	secretID, secretKey := os.Getenv("BANLV_COS_SECRET_ID"), os.Getenv("BANLV_COS_SECRET_KEY")
	if secretID == "" || secretKey == "" {
		t.Skip("COS credentials not provided")
	}
	for _, fixture := range []struct{ target, suffix string }{
		{target: common.BanlvDownloadMacURL, suffix: ".dmg"},
		{target: common.BanlvDownloadWinURL, suffix: ".exe"},
	} {
		t.Run(fixture.suffix, func(t *testing.T) {
			signed, err := signedBanlvInstallerURL(fixture.target, "cI7Z", secretID, secretKey)
			if !assert.NoError(t, err) {
				return
			}
			request, err := http.NewRequest(http.MethodGet, signed, nil)
			if !assert.NoError(t, err) {
				return
			}
			request.Header.Set("Range", "bytes=0-0")
			response, err := (&http.Client{}).Do(request)
			if !assert.NoError(t, err) {
				return
			}
			defer response.Body.Close()
			_, _ = io.Copy(io.Discard, response.Body)
			assert.Equal(t, http.StatusPartialContent, response.StatusCode)
			assert.Equal(t, `attachment; filename="Banlv-cI7Z`+fixture.suffix+`"`, response.Header.Get("Content-Disposition"))
		})
	}
}

func TestRedirectBanlvDownloadWithoutCode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/dl/:platform", RedirectBanlvDownload)
	for platform, target := range map[string]string{"mac": common.BanlvDownloadMacURL, "win": common.BanlvDownloadWinURL} {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/dl/"+platform, nil))
		assert.Equal(t, http.StatusFound, recorder.Code)
		assert.Equal(t, target, recorder.Header().Get("Location"))
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/dl/linux", nil))
	assert.Equal(t, http.StatusNotFound, recorder.Code)
}
