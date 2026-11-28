package controller

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestAffiliatePublicClientIPIgnoresSharedAndPrivateRanges(t *testing.T) {
	for remote, want := range map[string]string{
		"203.0.113.9:1234": "203.0.113.9",
		"100.64.0.3:1234":  "",
		"10.1.2.3:1234":    "",
		"[fd12::1]:1234":   "",
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/", nil)
		c.Request.RemoteAddr = remote
		assert.Equal(t, want, publicClientIP(c), remote)
	}
}
