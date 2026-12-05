package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func claudeRequestOf(t *testing.T, body string) *dto.ClaudeRequest {
	t.Helper()
	var request dto.ClaudeRequest
	require.NoError(t, common.UnmarshalJsonStr(body, &request))
	return &request
}

func TestStripClaudeThinking(t *testing.T) {
	t.Run("earlier turns only keep thinking on", func(t *testing.T) {
		request := claudeRequestOf(t, `{"model":"m","thinking":{"type":"enabled","budget_tokens":1024},"messages":[
			{"role":"user","content":"hi"},
			{"role":"assistant","content":[{"type":"thinking","thinking":"x","signature":"sig"},{"type":"text","text":"hello"}]},
			{"role":"user","content":"again"},
			{"role":"assistant","content":[{"type":"text","text":"plain"}]}]}`)
		require.True(t, StripClaudeThinking(request))
		out, err := common.Marshal(request.Messages)
		require.NoError(t, err)
		assert.JSONEq(t, `[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"text","text":"hello"}]},{"role":"user","content":"again"},{"role":"assistant","content":[{"type":"text","text":"plain"}]}]`, string(out))
		require.NotNil(t, request.Thinking)
	})
	t.Run("last tool turn turns thinking off", func(t *testing.T) {
		request := claudeRequestOf(t, `{"model":"m","thinking":{"type":"enabled","budget_tokens":1024},"messages":[
			{"role":"user","content":"hi"},
			{"role":"assistant","content":[{"type":"redacted_thinking","data":"opaque"},{"type":"tool_use","id":"t1","name":"Bash","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`)
		require.True(t, StripClaudeThinking(request))
		assert.Nil(t, request.Thinking)
	})
	t.Run("nothing to strip", func(t *testing.T) {
		request := claudeRequestOf(t, `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"plain"}]}`)
		assert.False(t, StripClaudeThinking(request))
	})
}

func TestStripResponsesReasoning(t *testing.T) {
	input := []byte(`[{"role":"user","content":"hi"},{"type":"reasoning","encrypted_content":"opaque","summary":[]},{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"ok"}]`)
	out, stripped := StripResponsesReasoning(input)
	require.True(t, stripped)
	assert.JSONEq(t, `[{"role":"user","content":"hi"},{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"ok"}]`, string(out))
	_, stripped = StripResponsesReasoning([]byte(`"just text"`))
	assert.False(t, stripped)
}

func TestReasoningStateRetryStripsOnceOnTheSameChannel(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	signature := types.WithClaudeError(types.ClaudeError{Type: "invalid_request_error", Message: "messages.1.content.0: Invalid `signature` in `thinking` block"}, http.StatusBadRequest)
	encrypted := types.WithOpenAIError(types.OpenAIError{Type: "invalid_request_error", Code: "invalid_encrypted_content", Message: "The encrypted content could not be verified."}, http.StatusBadRequest)
	other := types.WithClaudeError(types.ClaudeError{Type: "invalid_request_error", Message: "prompt is too long"}, http.StatusBadRequest)
	local := types.NewErrorWithStatusCode(errors.New("thinking signature"), types.ErrorCodeInvalidRequest, http.StatusBadRequest)

	assert.True(t, IsReasoningStateRejection(signature))
	assert.True(t, IsReasoningStateRejection(encrypted))
	assert.False(t, IsReasoningStateRejection(other))
	assert.False(t, IsReasoningStateRejection(local))

	assert.False(t, ShouldStripReasoningState(c, 7))
	got, decided := ReasoningStateRetryDecision(c, signature, 2)
	require.True(t, decided)
	assert.Equal(t, PolicyDecision{Action: "retry", Reason: "strip_reasoning_state", Source: "reasoning_state"}, got)
	assert.True(t, ShouldStripReasoningState(c, 7))
	_, decided = ReasoningStateRetryDecision(c, signature, 2)
	assert.False(t, decided, "a second rejection goes to the stock decision")
}

func TestReasoningStateStripsOnlyOffTheBoundChannel(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(affinityBoundChannelKey, 31)
	assert.False(t, ShouldStripReasoningState(c, 31))
	assert.True(t, ShouldStripReasoningState(c, 32))
}
