package common

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const RelayErrorTypeKey = "relay_error_type"

// RelayErrorProjectedKey marks a request whose final error body was already
// written in its public form, so the boundary writers leave it unchanged.
const RelayErrorProjectedKey = "relay_error_projected"

const relayBusyMessage = "模型服务暂时繁忙，请稍后重试。"

// RelayClientErrorMessage maps relay diagnostics to public text. Upstream
// wording can contain arbitrary vendor information, so it is never copied.
func RelayClientErrorMessage(status int, code types.ErrorCode, message string, upstream bool) string {
	switch code {
	case types.ErrorCodeModelNotFound, types.ErrorCodeGetChannelFailed, "model_temporarily_unavailable", "model_unavailable":
		return "该模型暂不可用，请稍后重试。"
	case types.ErrorCodeChannelResponseTimeExceeded:
		return "模型响应超时，请稍后重试。"
	case types.ErrorCodePromptBlocked, types.ErrorCodeSensitiveWordsDetected, types.ErrorCodeViolationFeeGrokCSAM, "content_filter":
		return "请求内容未通过安全检查，请调整后重试。"
	case "context_length_exceeded":
		return "请求内容过长，请缩短后重试。"
	case "stream_required":
		return "该模型需要流式请求，请开启 stream 后重试。"
	}

	if !upstream {
		switch code {
		case types.ErrorCodeInsufficientUserQuota:
			return "余额不足，请充值后重试。"
		case types.ErrorCodePreConsumeTokenQuotaFailed:
			return "令牌额度不足，请检查后重试。"
		}
		if status == http.StatusUnauthorized {
			return "令牌无效，请检查后重试。"
		}
		if status < http.StatusInternalServerError {
			return message
		}
	}

	if upstream {
		text := strings.ToLower(message)
		if strings.Contains(text, "prompt too long") || strings.Contains(text, "maximum context length") {
			return "请求内容过长，请缩短后重试。"
		}
	}

	switch status {
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "模型响应超时，请稍后重试。"
	case http.StatusRequestEntityTooLarge:
		return "请求内容过长，请缩短后重试。"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "请求参数有误，请检查后重试。"
	}
	return relayBusyMessage
}

// MaskRelayErrorJSON replaces public diagnostics on OpenAI and Claude error
// envelopes, including flat Responses events and errors nested in a response.
// It edits only error fields and retains protocol fields and numeric codes.
func MaskRelayErrorJSON(body []byte, status int, requestID string, upstream bool) []byte {
	return MaskRelayErrorJSONFor(body, status, requestID, upstream, false)
}

// MaskRelayErrorJSONFor is MaskRelayErrorJSON for a Banlv or a direct client;
// a direct client gets the vendor-style view of ForDirectClient.
func MaskRelayErrorJSONFor(body []byte, status int, requestID string, upstream bool, direct bool) []byte {
	if !bytes.Contains(body, []byte(`"error"`)) || !gjson.ValidBytes(body) {
		return body
	}
	if gjson.GetBytes(body, "error.banlv_code").Exists() || gjson.GetBytes(body, "response.error.banlv_code").Exists() {
		return body
	}
	prefix, field := "", "message"
	switch {
	case gjson.GetBytes(body, "error").IsObject():
		prefix = "error."
	case gjson.GetBytes(body, "error").Type == gjson.String:
		field = "error"
	case gjson.GetBytes(body, "response.error").IsObject():
		prefix = "response.error."
	case gjson.GetBytes(body, "type").Str != "error" || !gjson.GetBytes(body, "message").Exists():
		return body
	}
	if status < 400 {
		status = int(gjson.GetBytes(body, "status").Int())
	}
	rawCode := gjson.GetBytes(body, prefix+"code").String()
	kind := gjson.GetBytes(body, prefix+"type").String()
	code := rawCode
	if code == "" {
		code = kind
	}
	original := gjson.GetBytes(body, prefix+field).String()
	fault := BanlvFaultOf(status, code, kind, original, upstream)
	claude := gjson.GetBytes(body, "type").Str == "error" && prefix == "error." && !gjson.GetBytes(body, "error.code").Exists() && !gjson.GetBytes(body, "status").Exists()
	if direct {
		fault = fault.ForDirectClient(claude, upstream, UpstreamErrorFields{Status: status, Type: kind, Code: rawCode, Message: original, Body: string(body)})
	}
	if prefix == "response.error." {
		payload := map[string]any{"type": "response.failed", "response": map[string]any{
			"id": gjson.GetBytes(body, "response.id").String(), "object": "response", "status": "failed",
			"error": fault.ResponseError(requestID),
		}}
		if eventID := gjson.GetBytes(body, "event_id").String(); eventID != "" {
			payload["event_id"] = eventID
		}
		updated, err := Marshal(payload)
		if err == nil {
			return updated
		}
		return body
	}
	if prefix == "error." {
		payload := map[string]any{"error": fault.OpenAIError(requestID)}
		if claude {
			payload["type"] = "error"
			payload["error"] = fault.ClaudeError(requestID)
			payload["request_id"] = fault.EnvelopeRequestID(requestID)
		} else if gjson.GetBytes(body, "type").Str == "error" {
			payload["type"] = "error"
			for _, key := range []string{"status", "event_id", "stream_id", "response_id"} {
				value := gjson.GetBytes(body, key)
				if value.Exists() {
					if key == "status" {
						payload[key] = value.Int()
					} else {
						payload[key] = value.String()
					}
				}
			}
		}
		updated, err := Marshal(payload)
		if err == nil {
			return updated
		}
		return body
	}
	updated, err := sjson.SetBytes(body, field, fault.PublicMessage(requestID, false))
	if err != nil {
		return body
	}
	updated, _ = sjson.SetBytes(updated, "code", fault.OpenAICode)
	if !direct {
		updated, _ = sjson.SetBytes(updated, "banlv_code", fault.Code)
	}
	for _, field := range []string{prefix + "metadata", prefix + "request_id", prefix + "upstream_request_id", "request_id", "upstream_request_id", "response.request_id", "response.upstream_request_id"} {
		if gjson.GetBytes(updated, field).Exists() {
			if next, err := sjson.DeleteBytes(updated, field); err == nil {
				updated = next
			}
		}
	}
	if !direct {
		updated, _ = sjson.SetBytes(updated, "request_id", requestID)
	}
	return updated
}

// RelayErrorFieldsOfJSON reads the error fields of an OpenAI, Claude or
// Responses error envelope.
func RelayErrorFieldsOfJSON(body []byte) (UpstreamErrorFields, bool) {
	for _, prefix := range []string{"error.", "response.error.", ""} {
		message := gjson.GetBytes(body, prefix+"message")
		if !message.Exists() {
			continue
		}
		return UpstreamErrorFields{
			Status:  int(gjson.GetBytes(body, "status").Int()),
			Type:    gjson.GetBytes(body, prefix+"type").String(),
			Code:    gjson.GetBytes(body, prefix+"code").String(),
			Message: message.String(),
		}, true
	}
	if text := gjson.GetBytes(body, "error"); text.Type == gjson.String {
		return UpstreamErrorFields{Message: text.String()}, true
	}
	return UpstreamErrorFields{}, false
}
