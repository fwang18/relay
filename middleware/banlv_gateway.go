package middleware

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

// GatewayClientIP accepts the proxy's client address only with a fresh MAC.
// Public callers can omit these headers, but supplying an invalid proof fails
// closed in token-authenticated model requests.
func GatewayClientIP(c *gin.Context) (string, bool) {
	rawUser := c.GetHeader("X-Banlv-Gateway-User-ID")
	// The hosting edge rewrites X-Real-IP with the gateway's own address, so the
	// gateway also sends the client address in a header of its own.
	rawIP := c.GetHeader("X-Banlv-Client-IP")
	if rawIP == "" {
		rawIP = c.GetHeader("X-Real-IP")
	}
	rawTime := c.GetHeader("X-Banlv-Client-IP-Time")
	rawMAC := c.GetHeader("X-Banlv-Client-IP-Signature")
	if rawUser == "" && rawTime == "" && rawMAC == "" {
		return "", false
	}
	uid, err := strconv.Atoi(rawUser)
	if err != nil || uid < 0 {
		return "", false
	}
	ip := net.ParseIP(rawIP)
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() {
		return "", false
	}
	stamp, err := strconv.ParseInt(rawTime, 10, 64)
	if err != nil || stamp < time.Now().Add(-time.Minute).Unix() || stamp > time.Now().Add(time.Minute).Unix() {
		return "", false
	}
	secret, err := base64.RawURLEncoding.DecodeString(os.Getenv("BANLV_GATEWAY_IP_SECRET"))
	if err != nil || len(secret) < 32 {
		return "", false
	}
	provided, err := base64.RawURLEncoding.DecodeString(rawMAC)
	if err != nil {
		return "", false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(rawUser + "\n" + ip.String() + "\n" + rawTime + "\n" + c.Request.Method + "\n" + c.Request.URL.Path))
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return "", false
	}
	return ip.String(), true
}

// GatewayRealIP makes a proven gateway client address the request's peer, so
// rate limits, logs and token IP rules see the user and not the shared gateway.
func GatewayRealIP() gin.HandlerFunc {
	return func(c *gin.Context) {
		if ip, ok := GatewayClientIP(c); ok {
			c.Request.RemoteAddr = net.JoinHostPort(ip, "0")
			c.Request.Header.Del("X-Forwarded-For")
			c.Request.Header.Set("X-Real-IP", ip)
		}
		c.Next()
	}
}

func hasGatewayProof(c *gin.Context) bool {
	return c.GetHeader("X-Banlv-Gateway-User-ID") != "" || c.GetHeader("X-Banlv-Client-IP-Time") != "" || c.GetHeader("X-Banlv-Client-IP-Signature") != ""
}

func gatewayUserMatchesToken(c *gin.Context, userID int) bool {
	if !hasGatewayProof(c) {
		return true
	}
	_, valid := GatewayClientIP(c)
	claimed, err := strconv.Atoi(c.GetHeader("X-Banlv-Gateway-User-ID"))
	return valid && err == nil && claimed == userID
}

func gatewaySiteUserMatches(c *gin.Context, userID int) bool {
	if !hasGatewayProof(c) {
		return true
	}
	// Ticket issuance itself is an anonymous gateway route, so the gateway
	// signs uid=0 before the browser session is checked by the handler.
	if c.Request.Method == "POST" && c.Request.URL.Path == "/api/user/gateway-ticket" &&
		c.GetHeader("X-Banlv-Gateway-User-ID") == "0" {
		_, valid := GatewayClientIP(c)
		return valid
	}
	return gatewayUserMatchesToken(c, userID)
}
