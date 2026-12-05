package middleware

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

// Budgets kept apart from the shared "CT" bucket, so that a client reading its
// balance every few minutes can no longer use up the login budget of everyone
// behind the same IP. Each bucket has its own mark.
const (
	tokenReadMark    = "TR"
	loginIPMark      = "LI"
	loginAccountMark = "LA"
	publicReadMark   = "PR"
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

func hashedSubject(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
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

// LoginRateLimit throttles login attempts per account (strict) with a wider
// per-IP backstop, following the OWASP Authentication Cheat Sheet. The account
// is the lower-cased username for a password login, or the flow token for the
// second step of a login. Run it after AnonymousRequestBodyLimit so the body
// it reads is bounded; it restores the body for the handler.
func LoginRateLimit() gin.HandlerFunc {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	ipLimit := common.GetEnvOrDefault("LOGIN_IP_RATE_LIMIT", 100)
	accountLimit := common.GetEnvOrDefault("LOGIN_ACCOUNT_RATE_LIMIT", common.CriticalRateLimitNum)
	duration := common.CriticalRateLimitDuration
	return func(c *gin.Context) {
		takeSubject(c, ipLimit, duration, loginIPMark, "ip:"+c.ClientIP())
		if c.IsAborted() {
			return
		}
		account := loginAccountSubject(c)
		if account == "" {
			return
		}
		takeSubject(c, accountLimit, duration, loginAccountMark, account)
	}
}

func loginAccountSubject(c *gin.Context) string {
	if c.Request.Body == nil {
		return ""
	}
	body, err := io.ReadAll(c.Request.Body)
	_ = c.Request.Body.Close()
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil || len(body) == 0 {
		return ""
	}
	var request struct {
		Username  string `json:"username"`
		FlowToken string `json:"flow_token"`
	}
	if common.Unmarshal(body, &request) != nil {
		return ""
	}
	if username := strings.ToLower(strings.TrimSpace(request.Username)); username != "" {
		return "user:" + hashedSubject(username)
	}
	if flowToken := strings.TrimSpace(request.FlowToken); flowToken != "" {
		return "flow:" + hashedSubject(flowToken)
	}
	return ""
}
