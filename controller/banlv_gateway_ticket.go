package controller

import (
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/geoip"
	"github.com/gin-gonic/gin"
)

type banlvGatewayTicket struct {
	UserID  int    `json:"uid"`
	Expires int64  `json:"exp"`
	Scope   string `json:"scope"`
	ID      string `json:"jti"`
}

func signBanlvGatewayTicket(secret []byte, ticket banlvGatewayTicket) (string, error) {
	if len(secret) < 32 || ticket.UserID <= 0 || ticket.Expires <= time.Now().Unix() || ticket.Expires > time.Now().Add(5*time.Minute).Unix() || ticket.ID == "" || (ticket.Scope != "api" && ticket.Scope != "site") {
		return "", errors.New("invalid gateway ticket")
	}
	data, err := common.Marshal(ticket)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(data)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Only a live dashboard login session may renew a gateway ticket. The model
// API key cannot mint one and the account ID is never accepted from the body.
func IssueBanlvGatewayTicket(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	identity, ok := requireBrowserSession(c)
	if !ok {
		return
	}
	if !middleware.AllowSessionRenewal(c, identity.UserID) {
		return
	}
	var input struct {
		Scope string `json:"scope"`
	}
	if err := common.DecodeJson(http.MaxBytesReader(c.Writer, c.Request.Body, 1024), &input); err != nil || (input.Scope != "api" && input.Scope != "site") {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "code": "GATEWAY_SCOPE_INVALID"})
		return
	}
	secret, err := base64.RawURLEncoding.DecodeString(os.Getenv("BANLV_GATEWAY_TICKET_SECRET"))
	if err != nil || len(secret) < 32 {
		c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "code": "GATEWAY_UNAVAILABLE"})
		return
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "code": "GATEWAY_UNAVAILABLE"})
		return
	}
	expires := time.Now().Add(4 * time.Minute).Unix()
	ticket, err := signBanlvGatewayTicket(secret, banlvGatewayTicket{UserID: identity.UserID, Expires: expires, Scope: input.Scope, ID: base64.RawURLEncoding.EncodeToString(random)})
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "code": "GATEWAY_UNAVAILABLE"})
		return
	}
	policy := currentBanlvGatewayConfig()
	group := ""
	if policy.AllowGroups != "" {
		group, err = model.GetUserGroup(identity.UserID, false)
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "code": "GATEWAY_POLICY_UNAVAILABLE"})
			return
		}
	}
	region := geoip.RegionCode(publicClientIP(c))
	connection := banlvGatewayPolicy(policy, identity.UserID, group, region)
	// The full client address is deliberately left out of this line.
	logger.LogInfo(c, fmt.Sprintf("banlv gateway decision: user=%d region=%s enabled=%t", identity.UserID, cmp.Or(region, "unknown"), connection.Enabled))
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{
		"ticket": ticket, "expires_at": expires,
		"remote_connection": connection,
	}})
}
