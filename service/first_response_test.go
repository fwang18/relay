package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func firstResponseContext(t *testing.T, request *dto.OpenAIResponsesRequest) *gin.Context {
	t.Helper()
	t.Setenv("RELAY_FIRST_RESPONSE_TIMEOUT_SECONDS", "60")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	c.Set(ginKeyChannelAffinitySkipRetry, true)
	if !ConfigureFirstResponse(c, &relaycommon.RelayInfo{Request: request, IsStream: true}) {
		t.Fatal("missing recovery policy")
	}
	return c
}

func TestFirstResponseStrictOnlyAllowsStatelessFallback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request dto.OpenAIResponsesRequest
		want    string
	}{
		{"stateless", dto.OpenAIResponsesRequest{Input: []byte(`[{"role":"user","content":"hello"}]`)}, "retry"},
		{"encrypted", dto.OpenAIResponsesRequest{Input: []byte(`[{"type":"reasoning","encrypted_content":"opaque"}]`)}, "stop"},
		{"previous response", dto.OpenAIResponsesRequest{PreviousResponseID: "resp_1"}, "stop"},
		{"tool already called", dto.OpenAIResponsesRequest{Input: []byte(`[{"type":"function_call_output"}]`)}, "stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := firstResponseContext(t, &tc.request)
			err := types.NewErrorWithStatusCode(errors.New("attempt timed out"), FirstResponseTimeoutCode, 504)
			got, decided := FirstResponseRetryDecision(c, err, 1)
			require.True(t, decided)
			assert.Equal(t, tc.want, got.Action)
			got, _ = FirstResponseRetryDecision(c, err, 0)
			assert.Equal(t, "stop", got.Action)
		})
	}
}

// Every failure before output is the relay's to retry: a timeout, a refused
// or dropped connection and a stream that opened with an error all switch
// channels. Failures the layer cannot vouch for go back to the stock decision
// instead of stopping the request.
func TestFirstResponsePreOutputFailuresSwitchChannels(t *testing.T) {
	for _, tc := range []struct {
		name     string
		request  dto.OpenAIResponsesRequest
		err      *types.NewAPIError
		rejected int
		decided  bool
		want     string
	}{
		{"first frame timeout", dto.OpenAIResponsesRequest{}, types.NewErrorWithStatusCode(errors.New("timed out"), FirstResponseTimeoutCode, 504), 0, true, "retry"},
		{"dropped before output", dto.OpenAIResponsesRequest{}, types.NewErrorWithStatusCode(errors.New("eof"), FirstResponseDisconnectCode, 502), 0, true, "retry"},
		{"connection refused", dto.OpenAIResponsesRequest{}, types.NewError(errors.New("dial tcp: connection refused"), types.ErrorCodeDoRequestFailed), 0, true, "retry"},
		{"stream opened with overload", dto.OpenAIResponsesRequest{}, types.NewErrorWithStatusCode(errors.New("Overloaded"), types.ErrorCodeBadResponseStatusCode, 529), 529, true, "retry"},
		{"upstream 503", dto.OpenAIResponsesRequest{}, types.NewErrorWithStatusCode(errors.New("server failed"), types.ErrorCodeBadResponseStatusCode, 503), 503, true, "retry"},
		{"hosted tool timeout", dto.OpenAIResponsesRequest{Tools: []byte(`[{"type":"mcp"}]`)}, types.NewErrorWithStatusCode(errors.New("timed out"), FirstResponseTimeoutCode, 504), 0, false, ""},
		{"upstream bad request", dto.OpenAIResponsesRequest{}, types.NewErrorWithStatusCode(errors.New("bad"), types.ErrorCodeBadResponseStatusCode, 400), 400, false, ""},
		{"model rejection", dto.OpenAIResponsesRequest{}, types.NewErrorWithStatusCode(errors.New("no channel for model"), types.ErrorCodeModelNotFound, 503), 503, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := firstResponseContext(t, &tc.request)
			c.Set(ginKeyChannelAffinitySkipRetry, false)
			BeginFirstResponseAttempt(c)
			if tc.rejected != 0 {
				NoteFirstResponseRejection(c, tc.rejected)
			}
			got, decided := FirstResponseRetryDecision(c, tc.err, 2)
			require.Equal(t, tc.decided, decided, "%+v", got)
			assert.Equal(t, tc.want, got.Action)
		})
	}
}

func TestFirstResponseStopsOnceOutputWasSent(t *testing.T) {
	c := firstResponseContext(t, &dto.OpenAIResponsesRequest{})
	BeginFirstResponseAttempt(c)
	NoteFirstResponseRejection(c, http.StatusServiceUnavailable)
	err := types.NewErrorWithStatusCode(errors.New("server failed"), types.ErrorCodeBadResponseStatusCode, 503)
	_, err2 := c.Writer.WriteString("data: {\"type\":\"content_block_delta\"}\n\n")
	require.NoError(t, err2)
	got, decided := FirstResponseRetryDecision(c, err, 2)
	require.True(t, decided)
	assert.Equal(t, PolicyDecision{Action: "stop", Reason: "output_already_sent", Source: "first_response"}, got)
}

func TestFirstResponseIgnoresClientAttemptBudget(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	createChannelSelectAutoGroupsChannel(t, db, 7101, "default", "probe-model")
	createChannelSelectAutoGroupsChannel(t, db, 7102, "default", "probe-model")
	model.InitChannelCache()
	c := firstResponseContext(t, &dto.OpenAIResponsesRequest{})
	c.Request.Header.Set("X-Banlv-Auto-Recovery", "1")
	c.Request.Header.Set("X-Banlv-Run-Id", "test-run")
	c.Request.Header.Set("X-Banlv-Attempt-Budget", "1")
	ConfigureFirstResponse(c, &relaycommon.RelayInfo{Request: &dto.OpenAIResponsesRequest{}, IsStream: true})
	BeginFirstResponseAttempt(c)
	err := types.NewErrorWithStatusCode(errors.New("first attempt timed out"), FirstResponseTimeoutCode, 504)
	got, _ := FirstResponseRetryDecision(c, err, 2)
	assert.Equal(t, "retry", got.Action)
	assert.Empty(t, c.Writer.Header().Get("X-Banlv-Retry-Safe"))
	param := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "probe-model", Retry: common.GetPointer(1)}
	ExcludeFailedFirstResponseChannel(c, 7101)
	next, _, selectErr := CacheGetRandomSatisfiedChannel(param)
	require.NoError(t, selectErr)
	require.NotNil(t, next)
	assert.Equal(t, 7102, next.Id)
	ExcludeFailedFirstResponseChannel(c, 7102)
	next, _, selectErr = CacheGetRandomSatisfiedChannel(param)
	require.NoError(t, selectErr)
	assert.Nil(t, next)
}

func TestFirstResponseOnlySwitchesForUpstreamAuthRejection(t *testing.T) {
	c := firstResponseContext(t, &dto.OpenAIResponsesRequest{})
	c.Set(ginKeyChannelAffinitySkipRetry, false)
	err := types.NewErrorWithStatusCode(errors.New("credential rejected"), types.ErrorCodeBadResponseStatusCode, http.StatusForbidden)
	_, decided := FirstResponseRetryDecision(c, err, 1)
	assert.False(t, decided, "a local rejection is left to the stock decision")
	NoteFirstResponseRejection(c, http.StatusForbidden)
	got, decided := FirstResponseRetryDecision(c, err, 1)
	require.True(t, decided)
	assert.Equal(t, "retry", got.Action)
}
