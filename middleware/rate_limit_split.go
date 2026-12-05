package middleware

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

// Budgets kept apart from the shared "CT" bucket, so that a client reading its
// balance every few minutes can no longer use up the login budget of everyone
// behind the same IP. Each bucket has its own mark.
const (
	tokenReadMark    = "TR"
	publicReadMark   = "PR"
	passkeyBeginMark = "PB"
)

func redisSubjectRateLimitKey(mark string, subject string) string {
	return fmt.Sprintf("%s:%s:%s", redisRateLimitNamespace, mark, subject)
}

// takeSubject counts one request for subject in the bucket named by mark and
// writes a 429 (or 500 on a Redis failure) when the budget is used up.
func takeSubject(c *gin.Context, maxRequestNum int, duration int64, mark string, subject string) {
	if common.RedisEnabled {
		userRedisRateLimiter(c, maxRequestNum, duration, redisSubjectRateLimitKey(mark, subject))
		return
	}
	inMemoryRateLimiter.Init(common.RateLimitKeyExpirationDuration)
	if !inMemoryRateLimiter.Request(mark+":"+subject, maxRequestNum, duration) {
		writeRateLimited(c, duration)
	}
}

// TokenReadRateLimit limits read-only token endpoints per token (default 120
// per minute). It must run after TokenAuthReadOnly, which sets token_id;
// requests that fail authentication never reach it and are covered by the
// global per-IP API limit.
func TokenReadRateLimit() gin.HandlerFunc {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	tokenReadLimitNum := common.GetEnvOrDefault("TOKEN_READ_RATE_LIMIT", 120)
	tokenReadLimitDuration := int64(common.GetEnvOrDefault("TOKEN_READ_RATE_LIMIT_DURATION", 60))
	return func(c *gin.Context) {
		tokenID := c.GetInt("token_id")
		if tokenID == 0 {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		takeSubject(c, tokenReadLimitNum, tokenReadLimitDuration, tokenReadMark, "token:"+strconv.Itoa(tokenID))
	}
}

// PublicReadRateLimit limits anonymous read-only endpoints per IP in a bucket
// of their own.
func PublicReadRateLimit() gin.HandlerFunc {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	limit := common.GetEnvOrDefault("PUBLIC_READ_RATE_LIMIT", 3*common.CriticalRateLimitNum)
	return func(c *gin.Context) {
		takeSubject(c, limit, common.CriticalRateLimitDuration, publicReadMark, "ip:"+c.ClientIP())
	}
}

// PasskeyBeginRateLimit limits starting a passkey login per IP. Starting one
// checks no credential, so it stays out of the login failure counts.
func PasskeyBeginRateLimit() gin.HandlerFunc {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	limit := common.GetEnvOrDefault("LOGIN_IP_FAIL_LIMIT", 200)
	return func(c *gin.Context) {
		takeSubject(c, limit, common.CriticalRateLimitDuration, passkeyBeginMark, "ip:"+c.ClientIP())
	}
}
