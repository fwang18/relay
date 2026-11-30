package controller

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

func TestIssueBanlvGatewayTicketRequiresLiveSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := bytes.Repeat([]byte("a"), 32)
	t.Setenv("BANLV_GATEWAY_TICKET_SECRET", base64.RawURLEncoding.EncodeToString(secret))
	call := func(session bool, body string) *httptest.ResponseRecorder {
		router := gin.New()
		router.POST("/ticket", func(c *gin.Context) {
			if session {
				c.Set("id", 42)
				c.Set("session_id", "live-session")
				c.Set("auth_version", int64(1))
				c.Set("session_version", int64(1))
			}
			IssueBanlvGatewayTicket(c)
		})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/ticket", strings.NewReader(body)))
		return w
	}
	if got := call(false, `{"scope":"api"}`).Code; got != http.StatusForbidden {
		t.Fatalf("no session: %d", got)
	}
	if got := call(true, `{"scope":"admin"}`).Code; got != http.StatusBadRequest {
		t.Fatalf("bad scope: %d", got)
	}
	w := call(true, `{"scope":"api","uid":999}`)
	if w.Code != http.StatusOK {
		t.Fatalf("issue status: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("ticket may be cached")
	}
	var reply struct {
		Data struct {
			Ticket string `json:"ticket"`
		} `json:"data"`
	}
	if err := common.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(reply.Data.Ticket, ".")
	if len(parts) != 2 {
		t.Fatal("invalid compact ticket")
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var payload banlvGatewayTicket
	if err := common.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.UserID != 42 || payload.Scope != "api" || payload.Expires <= time.Now().Unix() || payload.Expires > time.Now().Add(5*time.Minute).Unix() {
		t.Fatalf("bad payload: %+v", payload)
	}
}
