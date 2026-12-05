package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAffiliatePublicRoutesHaveTheirOwnRateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousRedis := common.RedisEnabled
	previousCritical, previousCriticalNum := common.CriticalRateLimitEnable, common.CriticalRateLimitNum
	previousAff, previousAffNum := common.AffPublicRateLimitEnable, common.AffPublicRateLimitNum
	t.Cleanup(func() {
		common.RedisEnabled = previousRedis
		common.CriticalRateLimitEnable, common.CriticalRateLimitNum = previousCritical, previousCriticalNum
		common.AffPublicRateLimitEnable, common.AffPublicRateLimitNum = previousAff, previousAffNum
	})
	common.RedisEnabled = false
	common.CriticalRateLimitEnable, common.CriticalRateLimitNum = true, 1
	common.AffPublicRateLimitEnable, common.AffPublicRateLimitNum = true, 3

	engine := gin.New()
	require.NoError(t, engine.SetTrustedProxies(nil))
	SetApiRouter(engine)

	// 请求体故意写坏：只经过限流和参数校验，不碰数据库。
	status := func(method, path, ip string) int {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader("{"))
		request.RemoteAddr = ip + ":1234"
		engine.ServeHTTP(recorder, request)
		return recorder.Code
	}

	const visitor = "203.0.113.71"
	for range 3 {
		assert.NotEqual(t, http.StatusTooManyRequests, status(http.MethodPost, "/api/affiliate/download", visitor))
	}
	// 四个公开接口共用推广这一档
	assert.Equal(t, http.StatusTooManyRequests, status(http.MethodPost, "/api/affiliate/download", visitor))
	assert.Equal(t, http.StatusTooManyRequests, status(http.MethodGet, "/api/affiliate/preview/abcd", visitor))
	assert.Equal(t, http.StatusTooManyRequests, status(http.MethodGet, "/api/affiliate/qr/abcd", visitor))
	assert.Equal(t, http.StatusTooManyRequests, status(http.MethodGet, "/api/affiliate/guess", visitor))
	// 推广接口刷满后，同一 IP 仍能注册/登录
	assert.NotEqual(t, http.StatusTooManyRequests, status(http.MethodPost, "/api/user/login", visitor))
	assert.NotEqual(t, http.StatusTooManyRequests, status(http.MethodPost, "/api/user/register", visitor))

	// 反过来：注册额度用完，不影响邀请页；登录有自己的一档，也不受影响
	const other = "203.0.113.72"
	assert.NotEqual(t, http.StatusTooManyRequests, status(http.MethodPost, "/api/user/register", other))
	assert.Equal(t, http.StatusTooManyRequests, status(http.MethodPost, "/api/user/register", other))
	assert.NotEqual(t, http.StatusTooManyRequests, status(http.MethodPost, "/api/affiliate/download", other))
	assert.NotEqual(t, http.StatusTooManyRequests, status(http.MethodPost, "/api/user/login", other))
}
