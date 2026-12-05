package middleware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
)

// Login throttling follows the OWASP Authentication Cheat Sheet: failed
// attempts are counted per account and per IP. Only failures count, a
// successful login clears the account's failures, and an IP that has logged
// in to the account before is not locked out by failures from elsewhere, so
// knowing someone's username is not enough to lock them out. The per-IP
// failure budget is wide so that an office sharing one address is not stopped
// by a few mistyped passwords, and still stops password spraying.
const (
	loginFailIPMark      = "LFI"
	loginFailAccountMark = "LFA"
	loginKnownIPMark     = "LKI"
	loginKnownIPTTL      = 30 * 24 * time.Hour

	loginOutcomeKey = "login_rate_limit_outcome"
	loginAccepted   = "accepted"
	loginSucceeded  = "succeeded"
	loginUsersKey   = "login_rate_limit_users"
)

// NoteLoginCredentialAccepted marks a first factor that was right but still
// needs a second step, so it does not count as a failure.
func NoteLoginCredentialAccepted(c *gin.Context) {
	c.Set(loginOutcomeKey, loginAccepted)
}

// NoteLoginSucceeded marks a completed login. The limiter then clears the
// account's failures and remembers the client IP for the account, under each
// name the user can log in with.
func NoteLoginSucceeded(c *gin.Context, names ...string) {
	c.Set(loginOutcomeKey, loginSucceeded)
	c.Set(loginUsersKey, names)
}

// LoginRateLimit refuses a login while its IP or its account (from an IP the
// account has not logged in from) is over the failure budget, and records the
// outcome after the handler. Run it after AnonymousRequestBodyLimit so the
// body it reads is bounded; it restores the body for the handler.
func LoginRateLimit() gin.HandlerFunc {
	if !common.CriticalRateLimitEnable {
		return defNext
	}
	ipLimit := int64(common.GetEnvOrDefault("LOGIN_IP_FAIL_LIMIT", 200))
	accountLimit := int64(common.GetEnvOrDefault("LOGIN_ACCOUNT_FAIL_LIMIT", 10))
	window := time.Duration(common.CriticalRateLimitDuration) * time.Second
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		ip := c.ClientIP()
		ipSubject := "ip:" + ip
		account := loginAccountSubject(c)

		failures, ttl, err := loginStore.failures(ctx, loginFailIPMark, ipSubject)
		if err == nil && failures >= ipLimit {
			writeRateLimited(c, ttl)
			return
		}
		if err == nil && account != "" {
			failures, ttl, err = loginStore.failures(ctx, loginFailAccountMark, account)
			if err == nil && failures >= accountLimit {
				known, knownErr := loginStore.isKnownIP(ctx, account, ip)
				err = knownErr
				if err == nil && !known {
					writeRateLimited(c, ttl)
					return
				}
			}
		}
		if err != nil {
			logger.LogError(ctx, common.LogText("login rate limit check failed: %v", err))
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}

		c.Next()

		switch c.GetString(loginOutcomeKey) {
		case loginAccepted:
		case loginSucceeded:
			subjects := []string{}
			if account != "" {
				subjects = append(subjects, account)
			}
			names, _ := c.Get(loginUsersKey)
			if list, ok := names.([]string); ok {
				for _, name := range list {
					if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
						subjects = append(subjects, "user:"+hashedSubject(name))
					}
				}
			}
			for _, subject := range subjects {
				err = loginStore.clearFailures(ctx, loginFailAccountMark, subject)
				if err == nil {
					err = loginStore.rememberIP(ctx, subject, ip)
				}
				if err != nil {
					logger.LogError(ctx, common.LogText("login rate limit update failed: %v", err))
				}
			}
		default:
			if c.Writer.Status() == http.StatusTooManyRequests {
				return
			}
			err = loginStore.addFailure(ctx, loginFailIPMark, ipSubject, window)
			if err == nil && account != "" {
				err = loginStore.addFailure(ctx, loginFailAccountMark, account, window)
			}
			if err != nil {
				logger.LogError(ctx, common.LogText("login rate limit update failed: %v", err))
			}
		}
	}
}

// loginAccountSubject names the account a login request is for: the
// lower-cased username (or email) of a password login, or the flow token of
// the second step. The value is hashed so no identifier is stored in clear.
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

func hashedSubject(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

// loginThrottleStore keeps failure counts and known IPs in Redis when it is
// enabled, otherwise in this process.
type loginThrottleStore struct {
	mu       sync.Mutex
	counts   map[string]loginCount
	knownIPs map[string]time.Time
}

type loginCount struct {
	n       int64
	expires time.Time
}

var loginStore = &loginThrottleStore{counts: map[string]loginCount{}, knownIPs: map[string]time.Time{}}

func (s *loginThrottleStore) failures(ctx context.Context, mark, subject string) (int64, int64, error) {
	key := redisSubjectRateLimitKey(mark, subject)
	if common.RedisEnabled {
		n, err := common.RDB.Get(ctx, key).Int64()
		if err != nil {
			if errors.Is(err, redis.Nil) {
				return 0, 0, nil
			}
			return 0, 0, err
		}
		ttl, err := common.RDB.TTL(ctx, key).Result()
		return n, int64(ttl.Seconds()), err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.counts[key]
	if !ok || time.Now().After(entry.expires) {
		return 0, 0, nil
	}
	return entry.n, int64(time.Until(entry.expires).Seconds()) + 1, nil
}

// addFailure counts a failure in a fixed window that starts at the first one.
func (s *loginThrottleStore) addFailure(ctx context.Context, mark, subject string, window time.Duration) error {
	key := redisSubjectRateLimitKey(mark, subject)
	if common.RedisEnabled {
		_, _, _, err := redisFixedWindowTake(ctx, key, 1<<30, int64(window.Seconds()))
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.pruneLocked(now)
	entry, ok := s.counts[key]
	if !ok || now.After(entry.expires) {
		entry = loginCount{expires: now.Add(window)}
	}
	entry.n++
	s.counts[key] = entry
	return nil
}

func (s *loginThrottleStore) clearFailures(ctx context.Context, mark, subject string) error {
	key := redisSubjectRateLimitKey(mark, subject)
	if common.RedisEnabled {
		return common.RDB.Del(ctx, key).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.counts, key)
	return nil
}

func (s *loginThrottleStore) rememberIP(ctx context.Context, subject, ip string) error {
	key := redisSubjectRateLimitKey(loginKnownIPMark, subject+":"+hashedSubject(ip))
	if common.RedisEnabled {
		return common.RDB.Set(ctx, key, 1, loginKnownIPTTL).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(time.Now())
	s.knownIPs[key] = time.Now().Add(loginKnownIPTTL)
	return nil
}

func (s *loginThrottleStore) isKnownIP(ctx context.Context, subject, ip string) (bool, error) {
	key := redisSubjectRateLimitKey(loginKnownIPMark, subject+":"+hashedSubject(ip))
	if common.RedisEnabled {
		n, err := common.RDB.Exists(ctx, key).Result()
		return n > 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expires, ok := s.knownIPs[key]
	return ok && time.Now().Before(expires), nil
}

// pruneLocked drops expired entries once the maps grow, so an attacker cycling
// through accounts cannot grow memory without bound.
func (s *loginThrottleStore) pruneLocked(now time.Time) {
	if len(s.counts)+len(s.knownIPs) < 50000 {
		return
	}
	for key, entry := range s.counts {
		if now.After(entry.expires) {
			delete(s.counts, key)
		}
	}
	for key, expires := range s.knownIPs {
		if now.After(expires) {
			delete(s.knownIPs, key)
		}
	}
}
