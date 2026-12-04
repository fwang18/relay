package common

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
)

// Public styles of a relay error. Banlv clients keep the fault-code contract;
// direct clients see what the model vendor itself would answer.
const (
	ErrorStyleBanlv               = "banlv"
	ErrorStyleOfficialPassthrough = "official_passthrough"
	ErrorStyleOfficialMimic       = "official_mimic"
	ErrorStyleSiteText            = "site_text"
)

// OfficialErrorRule recognizes one vendor sentence. Dialect is "claude" or
// "openai" (the client protocol it may be shown on); Type and Code must equal
// the upstream error fields when set; Pattern must match the whole message.
// Add a row here to pass a new official sentence through unchanged.
type OfficialErrorRule struct {
	Dialect string
	Type    string
	Code    string
	Pattern *regexp.Regexp
}

var OfficialErrorRules = []OfficialErrorRule{
	{Dialect: "claude", Type: "invalid_request_error", Pattern: regexp.MustCompile(`^prompt is too long: \d+ tokens > \d+ maximum$`)},
	{Dialect: "claude", Type: "overloaded_error", Pattern: regexp.MustCompile(`^Overloaded$`)},
	{Dialect: "claude", Type: "api_error", Pattern: regexp.MustCompile(`^Internal server error$`)},
	{Dialect: "claude", Type: "invalid_request_error", Pattern: regexp.MustCompile("^(messages|max_tokens|model|system|tools|tool_choice|thinking|temperature|top_p|top_k|metadata|stop_sequences)(\\.[\\w.]+)?: [\\x20-\\x7e]{1,300}$")},
	{Dialect: "openai", Type: "invalid_request_error", Code: "context_length_exceeded", Pattern: regexp.MustCompile(`^This model's maximum context length is \d+ tokens\. [\x20-\x7e]{1,300}$`)},
	{Dialect: "openai", Type: "invalid_request_error", Code: "context_length_exceeded", Pattern: regexp.MustCompile(`^Your input exceeds the context window of this model\. Please adjust your input and try again\.$`)},
	{Dialect: "openai", Type: "invalid_request_error", Pattern: regexp.MustCompile(`^Invalid value: '[^']{1,100}'\. Supported values are: [\x20-\x7e]{1,300}$`)},
	{Dialect: "openai", Type: "invalid_request_error", Pattern: regexp.MustCompile(`^Unsupported parameter: '[\w.\[\]]{1,100}' is not supported with this model\.$`)},
	{Dialect: "openai", Type: "invalid_request_error", Pattern: regexp.MustCompile(`^Unknown parameter: '[\w.\[\]]{1,100}'\.$`)},
	{Dialect: "openai", Type: "invalid_request_error", Pattern: regexp.MustCompile(`^Missing required parameter: '[\w.\[\]]{1,100}'\.$`)},
	{Dialect: "openai", Type: "invalid_request_error", Pattern: regexp.MustCompile(`^Invalid type for '[\w.\[\]]{1,100}': expected [\x20-\x7e]{1,200}$`)},
}

// NonOfficialMarkers are lowercase traces of another gateway. A message that
// contains any of them is never passed through, even if a rule matches.
var NonOfficialMarkers = []string{
	"http://", "https://", "www.", ".com", ".ai", ".io", ".net", ".cn", "@", "sk-", "request id", "request_id",
	"new-api", "new_api", "newapi", "one-api", "one_api", "oneapi", "channel", "group", "token quota", "quota",
	"balance", "credit", "retry later", "try again later", "provider", "upstream", "layso", "contact", "support@", "customer support",
	"saturated", "distributor", "cch_", "relay", "proxy",
	// Official wording, but on this site it means the conversation moved to
	// another account mid-way; it is not the user's error (12-04).
	"invalid `signature` in `thinking` block",
}

var nonASCII = regexp.MustCompile(`[^\x00-\x7f]`)

// IsOfficialUpstreamError reports whether an upstream error is a vendor's
// own sentence that a client of the given dialect may see unchanged.
func IsOfficialUpstreamError(dialect, kind, code, message string) bool {
	if message == "" || nonASCII.MatchString(message) {
		return false
	}
	lower := strings.ToLower(message)
	for _, marker := range NonOfficialMarkers {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	for _, rule := range OfficialErrorRules {
		if rule.Dialect != dialect || rule.Type != kind || (rule.Code != "" && rule.Code != code) {
			continue
		}
		if rule.Pattern.MatchString(message) {
			return true
		}
	}
	return false
}

// IsBanlvClient reports whether the request comes from the Banlv app, which
// renders its own text from fault codes.
func IsBanlvClient(c *gin.Context) bool {
	if c == nil {
		return false
	}
	return strings.HasPrefix(c.GetString("token_name"), "办侣-") || (c.Request != nil && c.GetHeader("X-Banlv-Run-Id") != "")
}

// PublicRequestID is the request id a direct client sees, in the vendors'
// req_ form; support strips the prefix to find the log.
func PublicRequestID(requestID string) string {
	if requestID == "" {
		return ""
	}
	return "req_" + requestID
}

type siteErrorText struct {
	Status     int
	ClaudeType string
	OpenAIType string
	OpenAICode string
	Message    string
}

// siteErrorTexts are the account and request errors in the site's own words.
// A zero status keeps the status of the original error.
var siteErrorTexts = map[string]siteErrorText{
	"BL-1001": {0, "billing_error", "insufficient_quota", "insufficient_quota", "余额不足，请充值后再试"},
	"BL-1003": {0, "billing_error", "insufficient_quota", "insufficient_quota", "余额不足，请充值后再试"},
	"BL-1002": {0, "billing_error", "insufficient_quota", "insufficient_quota", "密钥已达花费上限，请到控制台调高"},
	"BL-1101": {http.StatusUnauthorized, "authentication_error", "invalid_request_error", "invalid_api_key", "没有提供密钥，请检查配置"},
	"BL-1102": {http.StatusUnauthorized, "authentication_error", "invalid_request_error", "invalid_api_key", "密钥无效，请到控制台复制正确的密钥"},
	"BL-1103": {http.StatusForbidden, "permission_error", "invalid_request_error", "account_deactivated", "账户暂时不可用，请联系客服"},
	"BL-1104": {http.StatusForbidden, "permission_error", "invalid_request_error", "permission_denied", "这个密钥没有权限，请到控制台检查"},
	"BL-1105": {http.StatusTooManyRequests, "rate_limit_error", "requests", "rate_limit_exceeded", "请求太频繁，请稍后再试"},
	"BL-1201": {http.StatusNotFound, "not_found_error", "invalid_request_error", "model_not_found", "没有这个模型，请换一个模型"},
	"BL-1203": {http.StatusForbidden, "permission_error", "invalid_request_error", "model_not_allowed", "你的账户暂时不能用这个模型"},
	"BL-1310": {http.StatusBadRequest, "invalid_request_error", "invalid_request_error", "content_policy_violation", "内容没通过安全审核，请换个说法或新开对话"},
	"BL-1402": {http.StatusBadRequest, "invalid_request_error", "invalid_request_error", "content_policy_violation", "内容没通过安全检查，请修改后再发"},
	"BL-1403": {http.StatusBadRequest, "invalid_request_error", "invalid_request_error", "", "这个模型不支持这次请求"},
	"BL-1404": {http.StatusRequestEntityTooLarge, "request_too_large", "invalid_request_error", "request_too_large", "附件太大或格式不支持"},
}

const (
	officialOpenAIServerError = "The server had an error while processing your request. Sorry about that!"
	officialOpenAIOverloaded  = "Model temporarily overloaded. Please try again later."
	officialContextExceeded   = "Your input exceeds the context window of this model. Please adjust your input and try again."
)

// UpstreamErrorFields are the vendor error fields a relay attempt saw.
type UpstreamErrorFields struct {
	Status  int
	Type    string
	Code    string
	Message string
}

// ForDirectClient turns a fault into what a direct API client sees: the
// vendor's own sentence when it is official, a vendor-style error for
// provider faults, or the site's text for account and request errors.
func (f BanlvFault) ForDirectClient(claude bool, upstream bool, raw UpstreamErrorFields) BanlvFault {
	dialect := "openai"
	if claude {
		dialect = "claude"
	}
	if upstream && IsOfficialUpstreamError(dialect, raw.Type, raw.Code, raw.Message) {
		// A stream frame carries no status; it is never sent as one.
		f.Style = ErrorStyleOfficialPassthrough
		f.Status = raw.Status
		if f.Status < 400 {
			f.Status = http.StatusInternalServerError
		}
		f.ClaudeType = raw.Type
		f.OpenAIType = raw.Type
		f.OpenAICode = raw.Code
		f.Message = raw.Message
		f.Retry = raw.Status == http.StatusTooManyRequests || raw.Status >= 500
		return f
	}
	if text, ok := siteErrorTexts[f.Code]; ok {
		f.Style = ErrorStyleSiteText
		f.Status = text.Status
		if f.Status == 0 {
			// Spending errors keep the status clients already handle.
			f.Status = http.StatusForbidden
			if raw.Status >= 400 {
				f.Status = raw.Status
			}
		}
		f.ClaudeType = text.ClaudeType
		f.OpenAIType = text.OpenAIType
		f.OpenAICode = text.OpenAICode
		f.Message = text.Message
		f.Retry = f.Code == "BL-1105"
		return f
	}
	if f.Code == "BL-1999" && raw.Status >= 400 && raw.Status < 500 && !upstream {
		f.Style = ErrorStyleSiteText
		f.Status = http.StatusBadRequest
		f.ClaudeType = "invalid_request_error"
		f.OpenAIType = "invalid_request_error"
		f.OpenAICode = ""
		f.Message = "请求有误，请检查后重试"
		f.Retry = false
		return f
	}
	f.Style = ErrorStyleOfficialMimic
	f.Retry = true
	switch f.Code {
	case "BL-1401":
		f.Status = http.StatusBadRequest
		f.ClaudeType = "invalid_request_error"
		f.OpenAIType = "invalid_request_error"
		f.OpenAICode = "context_length_exceeded"
		f.Message = officialContextExceeded
		if claude {
			f.Message = "prompt is too long"
		}
		f.Retry = false
		return f
	}
	// Busy or unavailable capacity reads as the vendor's overload error.
	if f.Code == "BL-1305" || f.Code == "BL-1202" || raw.Status == http.StatusServiceUnavailable ||
		raw.Status == http.StatusTooManyRequests || raw.Status == 529 {
		if claude {
			f.Status = 529
			f.ClaudeType = "overloaded_error"
			f.Message = "Overloaded"
			return f
		}
		f.Status = http.StatusServiceUnavailable
		f.OpenAIType = "service_unavailable_error"
		f.OpenAICode = "server_is_overloaded"
		f.Message = officialOpenAIOverloaded
		return f
	}
	f.Status = http.StatusInternalServerError
	f.ClaudeType = "api_error"
	f.OpenAIType = "server_error"
	f.OpenAICode = "server_error"
	f.Message = officialOpenAIServerError
	if claude {
		f.Message = "Internal server error"
	}
	return f
}

// EnvelopeRequestID is the top-level request_id of a Claude error envelope.
func (f BanlvFault) EnvelopeRequestID(requestID string) string {
	if f.Style != "" && f.Style != ErrorStyleBanlv {
		return PublicRequestID(requestID)
	}
	return requestID
}

// ResponseError is the error object of a failed Responses API response.
func (f BanlvFault) ResponseError(requestID string) map[string]any {
	if f.Style != "" && f.Style != ErrorStyleBanlv {
		return map[string]any{"code": f.OpenAICode, "message": f.Message}
	}
	return map[string]any{"code": f.OpenAICode, "message": f.PublicMessage(requestID, false),
		"banlv_code": f.Code, "request_id": requestID}
}

// ApplyClientRequestIDHeaders gives a direct client the request id in the
// vendors' headers instead of the gateway's own header name.
func ApplyClientRequestIDHeaders(c *gin.Context) {
	if c == nil || IsBanlvClient(c) {
		return
	}
	requestID := PublicRequestID(c.GetString(RequestIdKey))
	if requestID == "" {
		return
	}
	header := c.Writer.Header()
	header.Del(RequestIdKey)
	header.Del("X-New-Api-Version")
	header.Set("Request-Id", requestID)
	header.Set("X-Request-Id", requestID)
}
