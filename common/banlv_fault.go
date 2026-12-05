package common

import (
	"fmt"
	"net/http"
	"strings"
)

// BanlvFault is the public contract for a failed relay request. Raw provider
// diagnostics are used only to select a code; they never enter a response.
type BanlvFault struct {
	Code       string
	Status     int
	Message    string
	Retry      bool
	ClaudeType string
	OpenAICode string
	// OpenAIType and Style are set only on the view for a direct client; see
	// ForDirectClient. An empty Style is the Banlv fault-code contract.
	OpenAIType string
	Style      string
	// Attempts is how many channels this request tried; 0 leaves it out.
	Attempts int
}

// banlvUserActions is the button each code asks for (protocol v2, docs/故障码.md §0.3).
var banlvUserActions = map[string]string{
	"BL-1001": "topUp", "BL-1003": "topUp",
	"BL-1002": "signIn", "BL-1101": "signIn", "BL-1102": "signIn", "BL-1104": "signIn",
	"BL-1103": "contact",
	"BL-1201": "switchModel", "BL-1202": "switchModel", "BL-1203": "switchModel", "BL-1403": "switchModel",
	"BL-1310": "newThread", "BL-1401": "newThread",
	"BL-1402": "editContent",
	"BL-1404": "editAttachment",
}

// UserAction is the protocol v2 user_action of the fault.
func (f BanlvFault) UserAction() string {
	if action, ok := banlvUserActions[f.Code]; ok {
		return action
	}
	return "none"
}

// Retryable reports whether pressing retry can help: the relay has already
// tried its channels, so this is never a request for automatic retries.
func (f BanlvFault) Retryable() bool {
	switch f.Code {
	case "BL-1105", "BL-1202", "BL-1901", "BL-1999":
		return true
	case "BL-1310":
		return false
	}
	return strings.HasPrefix(f.Code, "BL-13")
}

// protocolFields adds the protocol v2 fields to a Banlv error object.
func (f BanlvFault) protocolFields(fields map[string]any) map[string]any {
	fields["retryable"] = f.Retryable()
	fields["user_action"] = f.UserAction()
	if f.Attempts > 0 {
		fields["attempts"] = f.Attempts
	}
	return fields
}

func (f BanlvFault) direct() bool {
	return f.Style != "" && f.Style != ErrorStyleBanlv
}

var banlvFaults = map[string]BanlvFault{
	"BL-1001": {Status: 402, Message: "余额不够了，充值后重试。"},
	"BL-1002": {Status: 402, Message: "这台电脑的令牌额度用完了，重新登录即可。"},
	"BL-1003": {Status: 402, Message: "余额不够了，充值后重试。"},
	"BL-1101": {Status: 400, Message: "登录已失效，请重新登录。"},
	"BL-1102": {Status: 400, Message: "登录已失效，请重新登录。"},
	"BL-1103": {Status: 400, Message: "账号暂时不可用，请联系客服。"},
	"BL-1104": {Status: 400, Message: "登录已失效，请重新登录。"},
	"BL-1105": {Status: 503, Message: "请求太频繁，请稍后再试。", Retry: true},
	"BL-1201": {Status: 400, Message: "这个模型已下架，请换一个模型。"},
	"BL-1202": {Status: 503, Message: "这个模型暂时没有可用线路，请换一个模型或稍后再试。"},
	"BL-1203": {Status: 400, Message: "你的账户暂时不能用这个模型。"},
	"BL-1301": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
	"BL-1302": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
	"BL-1303": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
	"BL-1304": {Status: 503, Message: "回复到一半断了，请重试。"},
	"BL-1305": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
	"BL-1306": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
	"BL-1307": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
	"BL-1308": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
	"BL-1309": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
	"BL-1310": {Status: 400, Message: "这段对话里有内容被模型服务方的安全审核拦下了，请换个说法，或新开一个对话再试。"},
	"BL-1401": {Status: 400, Message: "对话太长了，请压缩或新开对话。", OpenAICode: "context_length_exceeded"},
	"BL-1402": {Status: 400, Message: "内容没通过安全检查，请修改后再发。"},
	"BL-1403": {Status: 400, Message: "这个模型不支持这次请求。"},
	"BL-1404": {Status: 400, Message: "附件太大或格式不支持。"},
	"BL-1901": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
	"BL-1999": {Status: 503, Message: "线路波动，请稍后重试。", Retry: true},
}

// ModerationBlockKeywords are the lowercase markers of an upstream content
// moderation rejection. Add a marker here to recognize a new provider wording.
var ModerationBlockKeywords = []string{
	"blocked by moderation", "moderation policy", "content_policy", "content policy", "content_filter",
	"content filter", "data_inspection_failed", "sensitive", "违规", "敏感", "内容安全",
}

// IsModerationBlockText reports whether an upstream 400 was a content moderation
// rejection of the request. The upstream did not process the request, so the
// same request may be sent to another channel.
func IsModerationBlockText(status int, code, kind, message string) bool {
	if status != http.StatusBadRequest {
		return false
	}
	text := strings.ToLower(code + "\n" + kind + "\n" + message)
	for _, keyword := range ModerationBlockKeywords {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

func banlvFault(code string) BanlvFault {
	fault, ok := banlvFaults[code]
	if !ok {
		fault = banlvFaults["BL-1999"]
		code = "BL-1999"
	}
	fault.Code = code
	fault.ClaudeType = "api_error"
	if code == "BL-1001" || code == "BL-1002" || code == "BL-1003" {
		fault.ClaudeType = "billing_error"
	} else if code == "BL-1305" || code == "BL-1105" {
		fault.ClaudeType = "overloaded_error"
	}
	if fault.OpenAICode == "" {
		fault.OpenAICode = code
	}
	return fault
}

// BanlvFaultOf follows the ordered local/upstream mapping in docs/故障码.md.
// Explicit BL codes survive a later retry or protocol conversion.
func BanlvFaultOf(status int, code, kind, message string, upstream bool) BanlvFault {
	if strings.HasPrefix(code, "BL-") {
		return banlvFault(code)
	}
	code = strings.ToLower(code)
	kind = strings.ToLower(kind)
	text := strings.ToLower(message)
	// Request-plugin stops are produced by this gateway even after an
	// upstream connection exists. Their explicit code takes precedence over
	// incidental provider wording in the surrounding frame.
	if code == "request_rejected" || code == "response_rejected" {
		return banlvFault("BL-1402")
	}
	has := func(words ...string) bool {
		for _, word := range words {
			if strings.Contains(code, word) || strings.Contains(kind, word) || strings.Contains(text, word) {
				return true
			}
		}
		return false
	}
	if upstream {
		switch {
		case has("context_length_exceeded", "prompt is too long", "prompt too long", "maximum context length", "input is too long", "超出最大长度", "reduce the length"):
			return banlvFault("BL-1401")
		case status == 413 || has("request_too_large", "image too large", "unsupported image", "file too large"):
			return banlvFault("BL-1404")
		case IsModerationBlockText(status, code, kind, message):
			return banlvFault("BL-1310")
		case has("content_filter", "content_policy_violation", "data_inspection_failed", "sensitive", "内容安全", "违规"):
			return banlvFault("BL-1402")
		case status == 400 && has("invalid_request_error", "unsupported_parameter", "invalid_value", "stream_required"):
			return banlvFault("BL-1403")
		case status == 402 || has("insufficient_user_quota", "insufficient_quota", "预扣费额度失败", "用户额度不足", "余额不足", "credit balance is too low", "billing"):
			return banlvFault("BL-1308")
		case status == 401 || status == 403 || has("invalid_api_key", "authentication_error", "permission_error", "用户已被封禁", "only serves official", "客户端存在异常", "account suspended", "organization disabled"):
			return banlvFault("BL-1306")
		case status == 429 || status == 529 || has("rate_limit", "overloaded", "saturated", "resources busy", "too many requests", "请求过于频繁"):
			return banlvFault("BL-1305")
		case status == 408 || status == 504 || status == 524 || has("timeout", "deadline", "超时"):
			return banlvFault("BL-1302")
		case has("stream disconnected", "other side closed", "eof"):
			return banlvFault("BL-1304")
		case has("empty_response", "bad_response_body", "read_response_body_failed"):
			return banlvFault("BL-1307")
		case status == 404 || status >= 500 || has("model_not_found", "model_temporarily_unavailable", "no available channel", "service_unavailable", "econnreset", "upstream resources unavailable"):
			return banlvFault("BL-1301")
		default:
			return banlvFault("BL-1999")
		}
	}
	if status == http.StatusRequestEntityTooLarge || status == http.StatusUnsupportedMediaType {
		return banlvFault("BL-1404")
	}
	if code == "pdf_text_unavailable" {
		// A model that cannot read PDF files got a PDF without readable text.
		fault := banlvFault("BL-1404")
		fault.Message = "这个型号读不了 PDF 原件，这份 PDF 里也没读出文字（可能是扫描件或加了密）。请换 GPT 或 Claude 型号，或把内容复制成文字再发。"
		return fault
	}
	if status == http.StatusNotFound && code != "model_not_found" {
		return banlvFault("BL-1403")
	}
	switch {
	case code == "insufficient_user_quota" || has("not enough quota to pre-consume", "insufficient user quota"):
		if has("subscription") {
			return banlvFault("BL-1003")
		}
		return banlvFault("BL-1001")
	case code == "pre_consume_token_quota_failed" || has("token quota is not enough", "token quota"):
		return banlvFault("BL-1002")
	case status == 401:
		if has("not provided") {
			return banlvFault("BL-1101")
		}
		return banlvFault("BL-1102")
	case status == 403 && has("banned"):
		return banlvFault("BL-1103")
	case status == 403 && has("access", "permission", "allowlist", "group", "gateway"):
		return banlvFault("BL-1104")
	case status == 429:
		return banlvFault("BL-1105")
	case code == "model_not_found":
		return banlvFault("BL-1202")
	case code == "get_channel_failed":
		return banlvFault("BL-1202")
	case code == "model_price_error" || status == 403 && has("model", "token has no access"):
		return banlvFault("BL-1203")
	case code == "first_response_timeout":
		return banlvFault("BL-1303")
	case code == "first_response_disconnected":
		return banlvFault("BL-1304")
	case code == "do_request_failed" || strings.HasPrefix(code, "channel:"):
		if has("timeout", "deadline") {
			return banlvFault("BL-1302")
		}
		return banlvFault("BL-1301")
	case code == "prompt_blocked" || code == "sensitive_words_detected" || code == "request_rejected" || code == "response_rejected" || strings.HasPrefix(code, "violation_fee"):
		return banlvFault("BL-1402")
	case code == "read_request_body_failed" && status == 413:
		return banlvFault("BL-1404")
	case code == "invalid_request" || code == "convert_request_failed" || code == "bad_request_body" || code == "invalid_api_type" || code == "read_request_body_failed":
		return banlvFault("BL-1403")
	case code == "bad_response" || code == "bad_response_body" || code == "read_response_body_failed" || code == "empty_response":
		return banlvFault("BL-1307")
	case code == "count_token_failed" || code == "query_data_error" || code == "update_data_error" || code == "gen_relay_info_failed":
		return banlvFault("BL-1901")
	case status == 413:
		return banlvFault("BL-1404")
	case status == 400:
		return banlvFault("BL-1403")
	case status >= 500:
		return banlvFault("BL-1901")
	default:
		fault := banlvFault("BL-1999")
		if status >= 400 && status < 500 {
			fault.Status = http.StatusBadRequest
		}
		return fault
	}
}

func (f BanlvFault) PublicMessage(requestID string, claude bool) string {
	if f.direct() {
		return f.Message
	}
	message := fmt.Sprintf("[%s] %s", f.Code, f.Message)
	if claude && f.Code == "BL-1401" {
		message += " (prompt is too long)"
	}
	return MessageWithRequestId(message, requestID)
}

func (f BanlvFault) OpenAIError(requestID string) map[string]any {
	if f.direct() {
		var code any
		if f.OpenAICode != "" {
			code = f.OpenAICode
		}
		return map[string]any{"message": f.Message, "type": f.OpenAIType, "param": nil, "code": code}
	}
	return f.protocolFields(map[string]any{"message": f.PublicMessage(requestID, false), "type": "banlv_error", "code": f.OpenAICode,
		"param": nil, "banlv_code": f.Code, "request_id": requestID})
}

func (f BanlvFault) ClaudeError(requestID string) map[string]any {
	if f.direct() {
		return map[string]any{"type": f.ClaudeType, "message": f.Message}
	}
	return f.protocolFields(map[string]any{"type": f.ClaudeType, "message": f.PublicMessage(requestID, true),
		"banlv_code": f.Code, "request_id": requestID})
}
