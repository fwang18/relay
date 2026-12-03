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
		{"hosted side effect", dto.OpenAIResponsesRequest{Tools: []byte(`[{"type":"mcp"}]`)}, "stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := firstResponseContext(t, &tc.request)
			err := types.NewErrorWithStatusCode(errors.New("attempt timed out"), FirstResponseTimeoutCode, 504)
			if got, _ := FirstResponseRetryDecision(c, err, 1); got.Action != tc.want {
				t.Fatalf("decision %+v", got)
			}
			if got, _ := FirstResponseRetryDecision(c, err, 0); got.Action != "stop" {
				t.Fatalf("exhausted: %+v", got)
			}
		})
	}
}

func TestFirstResponseSelectsDifferentChannelWithinCallerBudget(t *testing.T) {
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
	if got, _ := FirstResponseRetryDecision(c, err, 2); got.Action != "stop" {
		t.Fatalf("caller budget exceeded: %+v", got)
	}
	param := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "probe-model", Retry: common.GetPointer(1)}
	ExcludeFailedFirstResponseChannel(c, 7101)
	next, _, selectErr := CacheGetRandomSatisfiedChannel(param)
	if selectErr != nil || next == nil || next.Id != 7102 {
		t.Fatalf("next: %v, %v", next, selectErr)
	}
	ExcludeFailedFirstResponseChannel(c, 7102)
	next, _, selectErr = CacheGetRandomSatisfiedChannel(param)
	if selectErr != nil || next != nil {
		t.Fatalf("all failed: %v, %v", next, selectErr)
	}
}

func TestFirstResponseOnlySwitchesForUpstreamAuthRejection(t *testing.T) {
	c := firstResponseContext(t, &dto.OpenAIResponsesRequest{})
	err := types.NewErrorWithStatusCode(errors.New("credential rejected"), types.ErrorCodeBadResponseStatusCode, http.StatusForbidden)
	if decision, _ := FirstResponseRetryDecision(c, err, 1); decision.Action != "stop" {
		t.Fatalf("local rejection: %+v", decision)
	}
	NoteFirstResponseRejection(c, http.StatusForbidden)
	if decision, _ := FirstResponseRetryDecision(c, err, 1); decision.Action != "retry" {
		t.Fatalf("upstream rejection: %+v", decision)
	}
}

func TestFirstResponseNeverRetriesAfterCommitOrLocalRejection(t *testing.T) {
	c := firstResponseContext(t, &dto.OpenAIResponsesRequest{})
	NoteFirstResponseRejection(c, http.StatusServiceUnavailable)
	err := types.NewErrorWithStatusCode(errors.New("no channel for model"), types.ErrorCodeModelNotFound, 503)
	if decision, _ := FirstResponseRetryDecision(c, err, 1); decision.Action != "stop" {
		t.Fatalf("model rejection: %+v", decision)
	}
	err = types.NewErrorWithStatusCode(errors.New("server failed"), types.ErrorCodeBadResponseStatusCode, 503)
	c.Writer.WriteHeaderNow()
	if decision, _ := FirstResponseRetryDecision(c, err, 1); decision.Action != "stop" {
		t.Fatalf("after output: %+v", decision)
	}
}

type preOutputTestFunding struct {
	err   error
	calls int
}

func (*preOutputTestFunding) Source() string       { return BillingSourceWallet }
func (*preOutputTestFunding) PreConsume(int) error { return nil }
func (*preOutputTestFunding) Settle(int) error     { return nil }
func (f *preOutputTestFunding) Refund() error      { f.calls++; return f.err }

func TestFirstResponseMarkerRequiresCompletedRefund(t *testing.T) {
	for _, test := range []struct {
		name        string
		refundError error
		settled     bool
		want        bool
		calls       int
	}{
		{"released", nil, false, true, 1},
		{"refund failed", errors.New("refund failed"), false, false, 1},
		{"settled", nil, true, false, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := firstResponseContext(t, &dto.OpenAIResponsesRequest{})
			c.Request.Header.Set("X-Banlv-Run-Id", "test-run")
			c.Request.Header.Set("X-Banlv-Auto-Recovery", "1")
			funding := &preOutputTestFunding{err: test.refundError}
			info := &relaycommon.RelayInfo{IsPlayground: true}
			BeginFirstResponseAttempt(c)
			info.Billing = &BillingSession{relayInfo: info, funding: funding, tokenConsumed: 5, settled: test.settled}
			err := types.NewErrorWithStatusCode(errors.New("stream dropped before output"), FirstResponseDisconnectCode, 502)
			if got := MarkFirstResponseReplaySafe(c, info, err); got != test.want {
				t.Fatalf("marker = %v", got)
			}
			if funding.calls != test.calls {
				t.Fatalf("refund calls = %d", funding.calls)
			}
			if got := c.Writer.Header().Get("X-Banlv-Retry-Safe") != ""; got != test.want {
				t.Fatalf("header = %v", got)
			}
		})
	}
}
