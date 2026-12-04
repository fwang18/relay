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
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set(common.RequestIdKey, "local-trace")
		RouteTag("relay")(c)
		abortWithOpenAiMessage(c, tc.status, "original gateway error", tc.code)
		var body struct{ Error types.OpenAIError }
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
		require.Equal(t, tc.status, recorder.Code)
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
		{"upstream 502", http.StatusBadGateway, types.ErrorTypeOpenAIError, "unknown_error", "BL-1301"},
		{"upstream quota", http.StatusForbidden, types.ErrorTypeOpenAIError, "insufficient_user_quota", "BL-1308"},
		{"local quota", http.StatusForbidden, types.ErrorTypeNewAPIError, "insufficient_user_quota", "BL-1001"},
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
			require.Equal(t, "banlv_error", result.Error.Type)
			require.Contains(t, result.Error.Message, "["+tc.want+"]")
			require.Contains(t, result.Error.Message, "(request id: local-trace)")
			require.Empty(t, result.Error.Metadata)
			require.Equal(t, strconv.Itoa(recorder.Body.Len()), recorder.Header().Get("Content-Length"))
		})
	}
}
