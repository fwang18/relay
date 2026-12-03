package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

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
