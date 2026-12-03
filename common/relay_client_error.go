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
	if !bytes.Contains(body, []byte(`"error"`)) || !gjson.ValidBytes(body) {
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
	code := gjson.GetBytes(body, prefix+"code").String()
	if code == "" {
		code = gjson.GetBytes(body, prefix+"type").String()
	}
	original := gjson.GetBytes(body, prefix+field).String()
	message := RelayClientErrorMessage(status, types.ErrorCode(code), original, upstream)
	if !upstream && message == original {
		return body
	}
	if requestID != "" {
		message = MessageWithRequestId(message, requestID)
	}
	updated, err := sjson.SetBytes(body, prefix+field, message)
	if err != nil {
		return body
	}
	for _, field := range []string{prefix + "metadata", prefix + "request_id", prefix + "upstream_request_id", "request_id", "upstream_request_id", "response.request_id", "response.upstream_request_id"} {
		if gjson.GetBytes(updated, field).Exists() {
			if next, err := sjson.DeleteBytes(updated, field); err == nil {
				updated = next
			}
		}
	}
	return updated
}
