package router

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestSessionRenewalRateLimits(t *testing.T) {
	t.Run("memory", func(t *testing.T) { testSessionRenewalRateLimits(t, false) })
	t.Run("redis", func(t *testing.T) { testSessionRenewalRateLimits(t, true) })
}

func testSessionRenewalRateLimits(t *testing.T, redisEnabled bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	previousDB, previousRedis := model.DB, common.RedisEnabled
	previousRDB := common.RDB
	previousCritical, previousNum, previousDuration := common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration
	previousGlobal, previousSecure := common.GlobalApiRateLimitEnable, common.SessionCookieSecure
	t.Cleanup(func() {
		model.DB, common.RedisEnabled = previousDB, previousRedis
		common.RDB = previousRDB
		common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration = previousCritical, previousNum, previousDuration
		common.GlobalApiRateLimitEnable, common.SessionCookieSecure = previousGlobal, previousSecure
	})
	common.RedisEnabled, common.GlobalApiRateLimitEnable = redisEnabled, false
	if redisEnabled {
		redisServer := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
		common.RDB = client
		t.Cleanup(func() { require.NoError(t, client.Close()) })
	}
	common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration = true, 20, 20*60
	common.SessionCookieSecure = true
	t.Setenv("BANLV_GATEWAY_TICKET_SECRET", base64.RawURLEncoding.EncodeToString(make([]byte, 32)))

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	model.DB = db
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.UserSession{}))

	engine := gin.New()
	require.NoError(t, engine.SetTrustedProxies(nil))
	SetApiRouter(engine)

	const sharedIP = "203.0.113.141"
	const refreshPath = "/api/user/auth/refresh"
	const ticketPath = "/api/user/gateway-ticket"
	const loginPath = "/api/user/login"

	send := func(path, ip, cookie, access string, userID int) *httptest.ResponseRecorder {
		body := ""
		switch path {
		case ticketPath:
			body = `{"scope":"api"}`
		case loginPath:
			body = "{"
		}
		request := httptest.NewRequest(http.MethodPost, "https://example.com"+path, strings.NewReader(body))
		request.RemoteAddr = ip + ":1234"
		request.Header.Set("Origin", "https://example.com")
		if cookie != "" {
			request.AddCookie(&http.Cookie{Name: service.RefreshCookieName, Value: cookie})
		}
		if access != "" {
			request.Header.Set("Authorization", "Bearer "+access)
			request.Header.Set("New-Api-User", fmt.Sprint(userID))
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		return recorder
	}

	var sessions [3]*service.AuthBundle
	var accounts [3]model.User
	for i := range accounts {
		accounts[i] = model.User{
			Id: 8001 + i, Username: fmt.Sprintf("renew-user-%d", i),
			Role: common.RoleCommonUser, Status: common.UserStatusEnabled,
			Group: "default", AuthVersion: 1, AffCode: fmt.Sprintf("r%03d", i),
		}
		require.NoError(t, db.Create(&accounts[i]).Error)
		sessions[i], err = service.CreateLoginSession(accounts[i].Id, "password", sharedIP, "test")
		require.NoError(t, err)
	}
	refresh := func(i int, ip string) *httptest.ResponseRecorder {
		response := send(refreshPath, ip, sessions[i].RefreshToken, "", 0)
		for _, cookie := range response.Result().Cookies() {
			if cookie.Name == service.RefreshCookieName && cookie.Value != "" {
				sessions[i].RefreshToken = cookie.Value
			}
		}
		return response
	}

	for range 15 {
		for i := range sessions {
			response := refresh(i, sharedIP)
			require.Equal(t, http.StatusOK, response.Code, "refresh account %d: %s", i, response.Body.String())
			response = send(ticketPath, sharedIP, "", sessions[i].AccessToken, accounts[i].Id)
			require.Equal(t, http.StatusOK, response.Code, "ticket account %d: %s", i, response.Body.String())
		}
	}

	// The two routes share the account budget across IPs. A rejected refresh
	// must leave the valid cookie usable and return a backoff hint.
	before, err := model.GetUserSessionBySID(sessions[0].Session.SID)
	require.NoError(t, err)
	response := refresh(0, "203.0.113.142")
	require.Equal(t, http.StatusTooManyRequests, response.Code)
	retryAfter, err := strconv.Atoi(response.Header().Get("Retry-After"))
	require.NoError(t, err)
	require.Positive(t, retryAfter)
	require.LessOrEqual(t, retryAfter, 1200)
	require.Empty(t, response.Header().Values("Set-Cookie"))
	session, err := model.GetUserSessionBySID(sessions[0].Session.SID)
	require.NoError(t, err)
	require.Equal(t, model.UserSessionStatusActive, session.Status)
	require.True(t, before.RefreshHash == session.RefreshHash, "a rejected refresh must not rotate the credential")
	require.Equal(t, http.StatusTooManyRequests, send(ticketPath, sharedIP, "", sessions[0].AccessToken, accounts[0].Id).Code)

	// A bogus secret for a known session only spends the IP budget.
	forged := sessions[0].Session.SID + "." + strings.Repeat("x", 43)
	require.Equal(t, http.StatusUnauthorized, send(refreshPath, sharedIP, forged, "", 0).Code)

	// Renewal traffic leaves the login IP bucket (100 attempts) available.
	for range 100 {
		require.NotEqual(t, http.StatusTooManyRequests, send(loginPath, sharedIP, "", "", 0).Code)
	}
	require.Equal(t, http.StatusTooManyRequests, send(loginPath, sharedIP, "", "", 0).Code)

	const anonymousIP = "203.0.113.143"
	for range 200 {
		require.Equal(t, http.StatusUnauthorized, send(refreshPath, anonymousIP, "", "", 0).Code)
	}
	require.Equal(t, http.StatusTooManyRequests, send(refreshPath, anonymousIP, "", "", 0).Code)
}
