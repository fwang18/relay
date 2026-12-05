package service

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

const (
	stripReasoningKey       = "relay:strip-reasoning-state"
	affinityBoundChannelKey = "relay:affinity-bound-channel"
)

// Opaque reasoning state (Claude thinking signatures, Responses encrypted
// reasoning) only verifies on the upstream account that minted it. An attempt
// on any other channel sends the conversation without it.

// ShouldStripReasoningState reports whether this attempt drops the opaque
// reasoning state: the session is bound to another channel, or an upstream
// already rejected that state in this request.
func ShouldStripReasoningState(c *gin.Context, channelID int) bool {
	if c == nil {
		return false
	}
	if c.GetBool(stripReasoningKey) {
		return true
	}
	bound, ok := c.Get(affinityBoundChannelKey)
	return ok && bound != channelID
}

// StripClaudeThinking removes thinking and redacted_thinking blocks from the
// assistant turns. When the last assistant turn loses one, thinking is turned
// off for this request, because Anthropic requires that turn's thinking to be
// sent back unchanged while thinking is on.
func StripClaudeThinking(request *dto.ClaudeRequest) bool {
	stripped, lastStripped := false, false
	for i := range request.Messages {
		message := &request.Messages[i]
		if message.Role != "assistant" {
			continue
		}
		raw, err := common.Marshal(message.Content)
		if err != nil {
			continue
		}
		var blocks []map[string]any
		if common.Unmarshal(raw, &blocks) != nil {
			continue
		}
		kept := make([]any, 0, len(blocks))
		for _, block := range blocks {
			if kind, _ := block["type"].(string); kind == "thinking" || kind == "redacted_thinking" {
				continue
			}
			kept = append(kept, block)
		}
		if len(kept) == len(blocks) {
			lastStripped = false
			continue
		}
		stripped, lastStripped = true, true
		message.Content = kept
	}
	if lastStripped {
		request.Thinking = nil
	}
	return stripped
}

// StripResponsesReasoning removes reasoning items from a Responses input.
func StripResponsesReasoning(input json.RawMessage) (json.RawMessage, bool) {
	if common.GetJsonType(input) != "array" {
		return input, false
	}
	var items []json.RawMessage
	if common.Unmarshal(input, &items) != nil {
		return input, false
	}
	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var head struct {
			Type string `json:"type"`
		}
		if common.Unmarshal(item, &head) == nil && head.Type == "reasoning" {
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) == len(items) {
		return input, false
	}
	out, err := common.Marshal(kept)
	if err != nil {
		return input, false
	}
	return out, true
}

// IsReasoningStateRejection reports an upstream 400 that rejected the opaque
// reasoning state of the conversation rather than the request itself.
func IsReasoningStateRejection(err *types.NewAPIError) bool {
	if err == nil || err.StatusCode != http.StatusBadRequest || err.GetErrorType() == types.ErrorTypeNewAPIError {
		return false
	}
	text := strings.ToLower(err.Error() + " " + err.UpstreamBody)
	return strings.Contains(text, "signature") && strings.Contains(text, "thinking") ||
		strings.Contains(text, "encrypted_content") || strings.Contains(text, "encrypted content")
}

// ReasoningStateRetryDecision sends a request whose reasoning state was
// rejected once more without that state. The channel is not excluded: the
// same channel accepts the conversation once the foreign state is gone.
func ReasoningStateRetryDecision(c *gin.Context, err *types.NewAPIError, remaining int) (PolicyDecision, bool) {
	if !IsReasoningStateRejection(err) || c.GetBool(stripReasoningKey) {
		return PolicyDecision{}, false
	}
	stop := PolicyDecision{Action: "stop", Source: "reasoning_state"}
	switch {
	case c.Writer.Written() || c.Request.Context().Err() != nil:
		stop.Reason = "output_already_sent"
	case GetChannelConstraints(c).SuppressesRetry():
		stop.Reason = "pinned_channel"
	case remaining <= 0:
		stop.Reason = "attempt_budget_exhausted"
	default:
		c.Set(stripReasoningKey, true)
		return PolicyDecision{Action: "retry", Reason: "strip_reasoning_state", Source: "reasoning_state"}, true
	}
	return stop, true
}

// NoteReasoningStateStripped records in the routing log that this attempt
// went out without the opaque reasoning state.
func NoteReasoningStateStripped(c *gin.Context, channelID int) {
	RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: channelID, Decision: PolicyDecision{Action: "rewrite", Reason: "reasoning_state_stripped", Source: "reasoning_state"}})
}
