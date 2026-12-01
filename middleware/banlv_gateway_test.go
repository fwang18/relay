package middleware

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestGatewayProofBindsIPAccountAndRoute(t *testing.T) {
	secret := bytes.Repeat([]byte("b"), 32)
	t.Setenv("BANLV_GATEWAY_IP_SECRET", base64.RawURLEncoding.EncodeToString(secret))
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	sign := func(uid, ip, method, path string) string {
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(uid + "\n" + ip + "\n" + stamp + "\n" + method + "\n" + path))
		return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	r.Header.Set("X-Banlv-Gateway-User-ID", "42")
	r.Header.Set("X-Real-IP", "203.0.113.8")
	r.Header.Set("X-Banlv-Client-IP-Time", stamp)
	r.Header.Set("X-Banlv-Client-IP-Signature", sign("42", "203.0.113.8", "POST", "/v1/responses"))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = r
	if ip, ok := GatewayClientIP(c); !ok || ip != "203.0.113.8" {
		t.Fatalf("proof: %q %v", ip, ok)
	}
	if !gatewayUserMatchesToken(c, 42) || gatewayUserMatchesToken(c, 43) {
		t.Fatal("account mismatch was accepted")
	}
	c.Request.URL.Path = "/v1/messages"
	if gatewayUserMatchesToken(c, 42) {
		t.Fatal("route replay was accepted")
	}
	c.Request.URL.Path = "/v1/responses"
	c.Request.Header.Set("X-Banlv-Client-IP-Time", strconv.FormatInt(time.Now().Add(-2*time.Minute).Unix(), 10))
	if gatewayUserMatchesToken(c, 42) {
		t.Fatal("expired proof was accepted")
	}
}

func TestGatewaySiteAccountBinding(t *testing.T) {
	secret := bytes.Repeat([]byte("b"), 32)
	t.Setenv("BANLV_GATEWAY_IP_SECRET", base64.RawURLEncoding.EncodeToString(secret))
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/api/user/self", nil)
	c.Request.Header.Set("X-Banlv-Gateway-User-ID", "42")
	c.Request.Header.Set("X-Real-IP", "203.0.113.8")
	c.Request.Header.Set("X-Banlv-Client-IP-Time", stamp)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("42\n203.0.113.8\n" + stamp + "\nGET\n/api/user/self"))
	c.Request.Header.Set("X-Banlv-Client-IP-Signature", base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
	if !gatewaySiteUserMatches(c, 42) || gatewaySiteUserMatches(c, 43) {
		t.Fatal("site ticket did not bind the authenticated account")
	}
	c.Request.Header.Del("X-Banlv-Client-IP-Signature")
	if gatewaySiteUserMatches(c, 42) {
		t.Fatal("invalid site proof was accepted")
	}
}
