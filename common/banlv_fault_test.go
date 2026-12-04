package common

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBanlvFaultOfSeparatesCustomerAndProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		name, code, kind, message, want string
		status                          int
		upstream                        bool
	}{
		{"local balance", "insufficient_user_quota", "new_api_error", "Not enough quota to pre-consume", "BL-1001", 403, false},
		{"provider balance", "insufficient_user_quota", "openai_error", "预扣费额度失败", "BL-1308", 403, true},
		{"invalid token", "", "new_api_error", "Invalid token", "BL-1102", 401, false},
		{"withdrawn model", "model_not_found", "new_api_error", "No available channel", "BL-1202", 503, false},
		{"provider 404", "model_not_found", "openai_error", "No available channel", "BL-1301", 404, true},
		{"provider limit", "rate_limit_exceeded", "openai_error", "Too many requests", "BL-1305", 429, true},
		{"provider timeout", "", "openai_error", "deadline exceeded", "BL-1302", 504, true},
		{"provider moderation block", "", "upstream_error", "request blocked by moderation policy", "BL-1310", 400, true},
		{"provider content filter 400", "content_filter", "openai_error", "", "BL-1310", 400, true},
		{"provider sensitive wording 400", "", "openai_error", "输入内容包含敏感信息", "BL-1310", 400, true},
		{"provider content filter other status", "content_filter", "openai_error", "", "BL-1402", 403, true},
		{"provider plain 400 stays unsupported", "invalid_request_error", "openai_error", "bad field", "BL-1403", 400, true},
		{"context too long", "context_length_exceeded", "openai_error", "", "BL-1401", 400, true},
		{"first response", "first_response_timeout", "new_api_error", "", "BL-1303", 504, false},
		{"plugin stop after upstream connection", "response_rejected", "billing_error", "billing provider unavailable", "BL-1402", 400, true},
		{"local route missing", "", "new_api_error", "not found", "BL-1403", 404, false},
		{"local model lookup missing", "model_not_found", "new_api_error", "model not found", "BL-1202", 404, false},
		{"unknown local", "", "new_api_error", "other", "BL-1999", 418, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fault := BanlvFaultOf(tc.status, tc.code, tc.kind, tc.message, tc.upstream)
			assert.Equal(t, tc.want, fault.Code)
			assert.Contains(t, fault.PublicMessage("req-1", false), "["+tc.want+"]")
			assert.Equal(t, http.StatusBadRequest, BanlvFaultOf(418, "", "new_api_error", "other", false).Status)
		})
	}
}

func TestMaskRelayFlatErrorKeepsLocalRequestID(t *testing.T) {
	input := []byte(`{"type":"error","code":"context_length_exceeded","message":"provider private detail","request_id":"upstream-secret"}`)
	projected := MaskRelayErrorJSON(input, http.StatusOK, "local-request", true)
	assert.Contains(t, string(projected), `"banlv_code":"BL-1401"`)
	assert.Contains(t, string(projected), `"request_id":"local-request"`)
	assert.NotContains(t, string(projected), "upstream-secret")
	assert.NotContains(t, string(projected), "provider private detail")
}

func TestMaskRelayErrorJSONDoesNotExposeProviderDetails(t *testing.T) {
	input := []byte(`{"type":"response.failed","response":{"id":"resp-1","status":"failed","error":{"code":"insufficient_quota","message":"ProviderName https://private.invalid sk-secret"},"output":[{"text":"private"}]}}`)
	projected := MaskRelayErrorJSON(input, http.StatusForbidden, "req-1", true)
	for _, secret := range []string{"ProviderName", "private.invalid", "sk-secret", "\"output\""} {
		require.NotContains(t, string(projected), secret)
	}
	assert.Contains(t, string(projected), `"banlv_code":"BL-1308"`)
	assert.Contains(t, string(projected), "(request id: req-1)")
}
