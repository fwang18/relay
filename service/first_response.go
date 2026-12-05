package service

import (
	"bytes"
	"encoding/json"
	"net/http"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relaydto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

const firstResponseKey = "relay:first-response"
const FirstResponseTimeoutCode types.ErrorCode = "first_response_timeout"
const FirstResponseDisconnectCode types.ErrorCode = "first_response_disconnected"

type firstResponsePolicy struct {
	attempts          int
	budget            int
	timeout           time.Duration
	replay, stateless bool
	upstreamRejected  bool
}

func ConfigureFirstResponse(c *gin.Context, info *relaycommon.RelayInfo) bool {
	seconds := common.GetEnvOrDefault("RELAY_FIRST_RESPONSE_TIMEOUT_SECONDS", 60)
	if seconds <= 0 || !info.IsStream {
		return false
	}
	// How many channels one request may try is the relay's own setting; a
	// client header never narrows it.
	policy := &firstResponsePolicy{timeout: time.Duration(seconds) * time.Second, budget: 3}
	switch request := info.Request.(type) {
	case *relaydto.OpenAIResponsesRequest:
		policy.replay = safeInferenceTools(request.Tools, false)
		policy.stateless = request.PreviousResponseID == "" && !present(request.Conversation) &&
			c.GetHeader("X-Codex-Turn-State") == "" &&
			!bytes.Contains(request.Input, []byte(`"encrypted_content"`)) &&
			!bytes.Contains(request.Input, []byte(`"function_call_output"`))
	case *relaydto.ClaudeRequest:
		tools, err := json.Marshal(request.Tools)
		policy.replay = err == nil && safeInferenceTools(tools, true) &&
			!present(request.McpServers) && !present(request.Container)
	default:
		return false
	}
	c.Set(firstResponseKey, policy)
	return true
}

func present(value json.RawMessage) bool {
	value = bytes.TrimSpace(value)
	return len(value) > 0 && !bytes.Equal(value, []byte("null")) && !bytes.Equal(value, []byte("[]"))
}

// Only tools dispatched by the local client and known read-only hosted tools
// can be sent again. Hosted execution, arbitrary MCP and unknown types close it.
func safeInferenceTools(raw json.RawMessage, claude bool) bool {
	if !present(raw) {
		return true
	}
	var tools []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &tools) != nil {
		return false
	}
	for _, tool := range tools {
		switch tool.Type {
		case "function", "custom", "web_search", "web_search_preview", "web_search_20250305", "web_search_20260209", "file_search":
		case "":
			if !claude {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func firstResponse(c *gin.Context) *firstResponsePolicy {
	if c == nil {
		return nil
	}
	policy, _ := c.Get(firstResponseKey)
	value, _ := policy.(*firstResponsePolicy)
	return value
}

func FirstResponseTimeout(c *gin.Context) time.Duration {
	if policy := firstResponse(c); policy != nil {
		return policy.timeout
	}
	return 0
}

func BeginFirstResponseAttempt(c *gin.Context) {
	if policy := firstResponse(c); policy != nil {
		policy.attempts++
		policy.upstreamRejected = false
	}
}

func NoteFirstResponseRejection(c *gin.Context, status int) {
	if policy := firstResponse(c); policy != nil {
		policy.upstreamRejected = retryableUpstreamRejection(status)
	}
}

// These statuses came from the selected upstream after our auth and billing
// checks. Its rejected credential is distinct from the customer's token.
func retryableUpstreamRejection(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden ||
		status == http.StatusTooManyRequests || (status >= 500 && status <= 599)
}

// preOutputFailure reports a failure of the selected upstream before any byte
// of the answer was produced: no first frame in time, the connection failed or
// dropped, or the upstream rejected the request with a retryable status
// (including a stream whose first frame was such an error).
func preOutputFailure(c *gin.Context, err *types.NewAPIError) bool {
	policy := firstResponse(c)
	if policy == nil || err == nil || IsViolationFeeCode(err.GetErrorCode()) || !policy.replay ||
		types.IsSkipRetryError(err) || GetChannelConstraints(c).SuppressesRetry() {
		return false
	}
	switch err.GetErrorCode() {
	case FirstResponseTimeoutCode, FirstResponseDisconnectCode, types.ErrorCodeDoRequestFailed:
		return true
	case types.ErrorCodeModelNotFound, types.ErrorCodeGetChannelFailed:
		return false
	}
	return policy.upstreamRejected && retryableUpstreamRejection(err.StatusCode)
}

// FirstResponseRetryDecision decides the stream failures the first-response
// layer knows to be safe to send to another channel. Everything else is left
// to DecideRelayRetry (decided is false), as in a relay without this layer.
func FirstResponseRetryDecision(c *gin.Context, err *types.NewAPIError, remaining int) (PolicyDecision, bool) {
	policy := firstResponse(c)
	if policy == nil || err == nil {
		return PolicyDecision{}, false
	}
	source := "first_response"
	if c.Writer.Written() {
		return PolicyDecision{Action: "stop", Reason: "output_already_sent", Source: source}, true
	}
	if c.Request.Context().Err() != nil {
		return PolicyDecision{Action: "stop", Reason: "client_gone", Source: source}, true
	}
	if !preOutputFailure(c, err) {
		return PolicyDecision{}, false
	}
	if remaining <= 0 || policy.attempts >= policy.budget {
		return PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: source}, true
	}
	if ShouldSkipRetryAfterChannelAffinityFailure(c) && !policy.stateless {
		return PolicyDecision{Action: "stop", Reason: "strict_session", Source: source}, true
	}
	return PolicyDecision{Action: "retry", Reason: "pre_output_upstream_failure", Source: source}, true
}

func ExcludeFailedFirstResponseChannel(c *gin.Context, id int) {
	GetChannelConstraints(c).AddFilter(dto.ChannelFilter{Kind: dto.FilterFailedResponseChannel, ExcludedChannelID: id})
}
