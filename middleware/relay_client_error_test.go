package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayAbortKeepsStatusAndCodeWithChineseMessage(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   types.ErrorCode
		want   string
	}{
		{http.StatusServiceUnavailable, types.ErrorCodeModelNotFound, "BL-1202"},
		{http.StatusUnauthorized, "", "BL-1102"},
	} {
		// Banlv clients keep the fault-code contract.
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set(common.RequestIdKey, "local-trace")
		c.Set("token_name", "办侣-test")
		RouteTag("relay")(c)
		abortWithOpenAiMessage(c, tc.status, "original gateway error", tc.code)
		var body struct{ Error types.OpenAIError }
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
		require.Equal(t, common.BanlvFaultOf(tc.status, string(tc.code), "new_api_error", "", false).Status, recorder.Code)
		require.Equal(t, "banlv_error", body.Error.Type)
		require.Equal(t, tc.want, body.Error.Code)
		require.Contains(t, body.Error.Message, "["+tc.want+"]")
		require.Contains(t, body.Error.Message, "(request id: local-trace)")
	}
}

func TestRelayHTTPErrorPreservesProtocolAndDistinguishesQuota(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		origin types.ErrorType
		code   string
		want   string
	}{
		{"upstream 502", http.StatusBadGateway, types.ErrorTypeOpenAIError, "unknown_error", "server_error"},
		{"upstream quota", http.StatusForbidden, types.ErrorTypeOpenAIError, "insufficient_user_quota", "server_error"},
		{"local quota", http.StatusForbidden, types.ErrorTypeNewAPIError, "insufficient_user_quota", "insufficient_quota"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			c.Set(common.RequestIdKey, "local-trace")
			c.Set("use_channel", []string{"11"})
			c.Set(common.RelayErrorTypeKey, tc.origin)
			RouteTag("relay")(c)
			body := `{"error":{"message":"ExampleRelay https://example.invalid support@example.invalid (request id: private)","type":"upstream_error","code":"` + tc.code + `","metadata":{"provider_name":"ExampleRelay"}}}`
			c.Header("Content-Length", strconv.Itoa(len(body)))
			c.Data(tc.status, "application/json", []byte(body))
			var result struct{ Error types.OpenAIError }
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
			require.Equal(t, tc.status, recorder.Code)
			require.Equal(t, tc.want, result.Error.Code)
			require.NotContains(t, result.Error.Message, "ExampleRelay")
			require.NotContains(t, result.Error.Message, "example.invalid")
			require.NotContains(t, result.Error.Message, "request id")
			require.NotContains(t, recorder.Body.String(), "banlv")
			require.Empty(t, result.Error.Metadata)
			require.Equal(t, "req_local-trace", recorder.Header().Get("X-Request-Id"))
			require.Equal(t, strconv.Itoa(recorder.Body.Len()), recorder.Header().Get("Content-Length"))
		})
	}
}
