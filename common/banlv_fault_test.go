package common

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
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
		{"pdf without text for a model that reads no pdf", "pdf_text_unavailable", "new_api_error", "pdf attachment has no readable text", "BL-1404", 400, false},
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

func TestDirectClientSeesOfficialOrSiteErrorsOnly(t *testing.T) {
	leaks := []string{"BL-", "request id", "渠道", "分组", "上游", "号源", "线路", "中转", "layso", "new-api", "one-api", "channel", "group", "provider", "http"}
	for _, tc := range []struct {
		name                  string
		claude, upstream      bool
		status                int
		kind, code, message   string
		wantStyle, wantType   string
		wantStatus            int
		wantMessage, wantCode string
	}{
		// Official sentences pass through unchanged.
		{"anthropic parameter check", true, true, 400, "invalid_request_error", "", "max_tokens: Field required",
			ErrorStyleOfficialPassthrough, "invalid_request_error", 400, "max_tokens: Field required", ""},
		// A thinking signature mismatch passes through so the user can start a
		// new conversation as the vendor says (decided 12-04).
		{"anthropic thinking signature", true, true, 400, "invalid_request_error", "", "messages.4.content.0: Invalid `signature` in `thinking` block",
			ErrorStyleOfficialPassthrough, "invalid_request_error", 400, "messages.4.content.0: Invalid `signature` in `thinking` block", ""},
		{"official sentence with a known tail", true, true, 400, "invalid_request_error", "", "prompt is too long: 210000 tokens > 200000 maximum (request id: 20261204abcdefgh)",
			ErrorStyleOfficialPassthrough, "invalid_request_error", 400, "prompt is too long: 210000 tokens > 200000 maximum", ""},
		{"anthropic prompt too long", true, true, 400, "invalid_request_error", "", "prompt is too long: 210345 tokens > 200000 maximum",
			ErrorStyleOfficialPassthrough, "invalid_request_error", 400, "prompt is too long: 210345 tokens > 200000 maximum", ""},
		// Service faults are retried elsewhere and then shown in the vendor's
		// words, never passed through.
		{"anthropic overloaded", true, true, 529, "overloaded_error", "", "Overloaded",
			ErrorStyleOfficialMimic, "overloaded_error", 529, "Overloaded", ""},
		{"openai rate limit of a provider account", false, true, 429, "requests", "rate_limit_exceeded", "Rate limit reached for gpt-5.1 in organization org-AAA on tokens per min (TPM): Limit 30000, Used 29000, Requested 2000. Please try again in 2s. Visit https://platform.openai.com/account/rate-limits to learn more.",
			ErrorStyleOfficialMimic, "service_unavailable_error", 503, officialOpenAIOverloaded, "server_is_overloaded"},
		{"anthropic rate limit of a provider account", true, true, 429, "rate_limit_error", "", "Number of request tokens has exceeded your per-minute rate limit",
			ErrorStyleOfficialMimic, "overloaded_error", 529, "Overloaded", ""},
		{"openai context length", false, true, 400, "invalid_request_error", "context_length_exceeded", "Your input exceeds the context window of this model. Please adjust your input and try again.",
			ErrorStyleOfficialPassthrough, "invalid_request_error", 400, "Your input exceeds the context window of this model. Please adjust your input and try again.", "context_length_exceeded"},
		{"openai unsupported parameter", false, true, 400, "invalid_request_error", "unsupported_parameter", "Unsupported parameter: 'temperature' is not supported with this model.",
			ErrorStyleOfficialPassthrough, "invalid_request_error", 400, "Unsupported parameter: 'temperature' is not supported with this model.", "unsupported_parameter"},
		// Official wording on the wrong protocol or with the wrong type is not trusted.
		{"openai sentence on claude client", true, true, 400, "invalid_request_error", "", "Unknown parameter: 'foo'.",
			ErrorStyleSiteText, "invalid_request_error", 400, "这个模型不支持这次请求", ""},
		{"official words wrong type", true, true, 500, "upstream_error", "", "Overloaded",
			ErrorStyleOfficialMimic, "overloaded_error", 529, "Overloaded", ""},
		// Other gateways' words become vendor-style provider errors.
		{"layso", true, true, 502, "", "", "The request could not be completed through LAYSO. Please visit https://layso.ai or contact support@layso.ai. (request id: 2026)",
			ErrorStyleOfficialMimic, "api_error", 500, "Internal server error", ""},
		{"new-api no channel upstream", true, true, 500, "new_api_error", "", "分组 auto 下模型 claude-sonnet-5-5 的可用渠道不存在（retry） (request id: 2026)",
			ErrorStyleOfficialMimic, "api_error", 500, "Internal server error", ""},
		{"claude code only channel", true, true, 403, "", "", "this channel only serves official Claude Code CLI requests; your request was not recognized as Claude Code (request id: x)",
			ErrorStyleOfficialMimic, "api_error", 500, "Internal server error", ""},
		{"provider balance", true, true, 403, "", "insufficient_user_quota", "预扣费额度失败, 用户剩余额度: ¥0.01, 需要预扣费额度: ¥0.02 (request id: x)",
			ErrorStyleOfficialMimic, "api_error", 500, "Internal server error", ""},
		{"please retry later", false, true, 404, "", "model_temporarily_unavailable", "Please retry later.",
			ErrorStyleOfficialMimic, "server_error", 500, officialOpenAIServerError, "server_error"},
		{"saturated", true, true, 429, "", "", "All providers are saturated; retry shortly (request id: x)",
			ErrorStyleOfficialMimic, "overloaded_error", 529, "Overloaded", ""},
		{"load saturated chinese", false, true, 503, "", "", "当前分组上游负载已饱和，请稍后再试",
			ErrorStyleOfficialMimic, "service_unavailable_error", 503, officialOpenAIOverloaded, "server_is_overloaded"},
		{"provider overloaded openai", false, true, 429, "", "", "Service resources busy. please try again later.",
			ErrorStyleOfficialMimic, "service_unavailable_error", 503, officialOpenAIOverloaded, "server_is_overloaded"},
		{"model unavailable chinese", true, true, 503, "", "", "该模型暂不可用",
			ErrorStyleOfficialMimic, "overloaded_error", 529, "Overloaded", ""},
		{"client anomaly", true, true, 400, "", "", "我们检测到您的客户端存在异常，请使用标准 Claude Code 客户端请求。",
			ErrorStyleOfficialMimic, "api_error", 500, "Internal server error", ""},
		{"standard client wording", true, true, 400, "invalid_request_error", "", "请使用标准 Claude Code 客户端",
			ErrorStyleSiteText, "invalid_request_error", 400, "这个模型不支持这次请求", ""},
		{"banned upstream account", true, true, 503, "", "", "用户已被封禁 ( ) (cch_session_id: 1) (request id: x)",
			ErrorStyleOfficialMimic, "overloaded_error", 529, "Overloaded", ""},
		{"response time threshold", false, true, 408, "", "channel:response_time_exceeded", "response time 119.99s exceeds the threshold of 60.00s",
			ErrorStyleOfficialMimic, "server_error", 500, officialOpenAIServerError, "server_error"},
		{"upstream moderation", true, true, 400, "", "", "request blocked by moderation policy (request id: x)",
			ErrorStyleSiteText, "invalid_request_error", 400, "内容没通过安全审核，请换个说法或新开对话", ""},
		{"gateway context length", false, true, 400, "", "", "prompt is too long (request id: x)",
			ErrorStyleOfficialMimic, "invalid_request_error", 400, officialContextExceeded, "context_length_exceeded"},
		{"gateway context length claude", true, true, 400, "", "", "超出最大长度",
			ErrorStyleOfficialMimic, "invalid_request_error", 400, "prompt is too long", ""},
		// Account and request errors are in the site's words.
		{"local balance", true, false, 403, "new_api_error", "insufficient_user_quota", "Not enough quota to pre-consume for this request",
			ErrorStyleSiteText, "billing_error", 403, "余额不足，请充值后再试", "insufficient_quota"},
		{"key spend cap", false, false, 403, "new_api_error", "pre_consume_token_quota_failed", "token quota is not enough",
			ErrorStyleSiteText, "insufficient_quota", 403, "密钥已达花费上限，请到控制台调高", "insufficient_quota"},
		{"invalid key", false, false, 401, "new_api_error", "", "Invalid token",
			ErrorStyleSiteText, "invalid_request_error", 401, "密钥无效，请到控制台复制正确的密钥", "invalid_api_key"},
		{"no channel locally", true, false, 503, "new_api_error", "model_not_found", "No available channel for model x under group auto (distributor)",
			ErrorStyleOfficialMimic, "overloaded_error", 529, "Overloaded", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := UpstreamErrorFields{Status: tc.status, Type: tc.kind, Code: tc.code, Message: tc.message}
			code := tc.code
			if code == "" {
				code = tc.kind
			}
			fault := BanlvFaultOf(tc.status, code, tc.kind, tc.message, tc.upstream)
			direct := fault.ForDirectClient(tc.claude, tc.upstream, raw)
			assert.Equal(t, tc.wantStyle, direct.Style)
			assert.Equal(t, tc.wantStatus, direct.Status)
			assert.Equal(t, fault.Code, direct.Code, "the log keeps the fault code")
			var body map[string]any
			if tc.claude {
				body = direct.ClaudeError("rid")
				assert.Equal(t, tc.wantType, body["type"])
				assert.Equal(t, "req_rid", direct.EnvelopeRequestID("rid"))
			} else {
				body = direct.OpenAIError("rid")
				assert.Equal(t, tc.wantType, body["type"])
				if tc.wantCode == "" {
					assert.Nil(t, body["code"])
				} else {
					assert.Equal(t, tc.wantCode, body["code"])
				}
				assert.Contains(t, body, "param")
			}
			assert.Equal(t, tc.wantMessage, body["message"])
			assert.NotContains(t, body, "banlv_code")
			assert.NotContains(t, body, "request_id")
			if direct.Style != ErrorStyleOfficialPassthrough {
				for _, leak := range leaks {
					assert.NotContains(t, strings.ToLower(body["message"].(string)), strings.ToLower(leak))
				}
			}
		})
	}
}

func TestMaskRelayErrorJSONForDirectClient(t *testing.T) {
	claudeBody := []byte(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"},"request_id":"req_upstream"}`)
	out := MaskRelayErrorJSONFor(claudeBody, 529, "rid", true, true)
	assert.JSONEq(t, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"},"request_id":"req_rid"}`, string(out))

	leaky := []byte(`{"error":{"message":"当前分组上游负载已饱和 (request id: abc)","type":"new_api_error","code":"","request_id":"abc"}}`)
	out = MaskRelayErrorJSONFor(leaky, 503, "rid", true, true)
	assert.JSONEq(t, `{"error":{"message":"`+officialOpenAIOverloaded+`","type":"service_unavailable_error","param":null,"code":"server_is_overloaded"}}`, string(out))

	failed := []byte(`{"type":"response.failed","response":{"id":"resp_1","error":{"code":"context_length_exceeded","message":"上游说太长了"}}}`)
	out = MaskRelayErrorJSONFor(failed, 0, "rid", true, true)
	assert.JSONEq(t, `{"type":"response.failed","response":{"id":"resp_1","object":"response","status":"failed","error":{"code":"context_length_exceeded","message":"`+officialContextExceeded+`"}}}`, string(out))

	// Banlv clients keep the fault-code contract.
	out = MaskRelayErrorJSONFor(leaky, 503, "rid", true, false)
	assert.Contains(t, string(out), `"banlv_code":"BL-1301"`)
}

// upstreamErrorSample is one line of testdata/upstream_error_samples.jsonl,
// the sample library of the judgment rules (relay docs 上游报错判定规则.md).
type upstreamErrorSample struct {
	ID           string  `json:"id"`
	Protocol     string  `json:"protocol"`
	Stream       bool    `json:"stream"`
	Status       int     `json:"status"`
	Body         *string `json:"body"`
	Message      *string `json:"message"`
	ExpectOrigin string  `json:"expect_origin"`
	ExpectRule   string  `json:"expect_rule"`
}

// TestUpstreamErrorSamplesMatchReference keeps the Go judgment equal to
// judge_ref.py on the sample library: no other gateway's sample is ever
// official, and only the decided rules pass through to direct clients.
func TestUpstreamErrorSamplesMatchReference(t *testing.T) {
	passthroughRules := []string{"A-ctx-1", "A-think-1", "A-think-2", "O-ctx-1"}
	file, err := os.Open("testdata/upstream_error_samples.jsonl")
	require.NoError(t, err)
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	count := 0
	for scanner.Scan() {
		var sample upstreamErrorSample
		require.NoError(t, Unmarshal(scanner.Bytes(), &sample))
		count++
		t.Run(sample.ID, func(t *testing.T) {
			bodies := []string{}
			if sample.Body != nil {
				bodies = append(bodies, *sample.Body)
			} else {
				// A production sample kept only the message: wrapped in either
				// vendor envelope it must still be another gateway's wording.
				require.NotNil(t, sample.Message)
				message, _ := Marshal(*sample.Message)
				bodies = append(bodies,
					`{"type":"error","error":{"type":"api_error","message":`+string(message)+`}}`,
					`{"error":{"message":`+string(message)+`,"type":"upstream_error","param":null,"code":null}}`)
			}
			for _, body := range bodies {
				frame := body
				if _, data, found := strings.Cut(body, "data:"); found && strings.HasPrefix(body, "event:") {
					frame = strings.TrimSpace(data)
				}
				fields, ok := RelayErrorFieldsOfJSON([]byte(frame))
				fields.Status = sample.Status
				fields.Body = body
				if !ok {
					fields.Message = frame
				}
				verdict := JudgeUpstreamError(sample.Protocol, fields)
				assert.Equal(t, sample.ExpectOrigin, verdict.Origin)
				if sample.ExpectOrigin == UpstreamOriginOfficial {
					require.NotNil(t, verdict.Rule)
					assert.Equal(t, sample.ExpectRule, verdict.Rule.ID)
				}
				wantPass := sample.ExpectOrigin == UpstreamOriginOfficial && slices.Contains(passthroughRules, sample.ExpectRule)
				assert.Equal(t, wantPass, verdict.Passthrough())

				fault := BanlvFaultOf(sample.Status, fields.Code, fields.Type, fields.Message, true)
				direct := fault.ForDirectClient(sample.Protocol == "claude", true, fields)
				assert.Equal(t, wantPass, direct.Style == ErrorStyleOfficialPassthrough)
				for _, leak := range []string{"request id", "cch_", "layso", "upstream", "channel", "group", "provider", "http", "@", "渠道", "分组", "额度", "封禁"} {
					assert.NotContains(t, strings.ToLower(direct.Message), leak)
				}
			}
		})
	}
	require.NoError(t, scanner.Err())
	assert.Equal(t, 60, count)
}

// Protocol v2 (docs/故障码.md §0.3): every Banlv error object carries what the
// client shows, in both shells; direct clients never see these fields.
func TestBanlvFaultProtocolFields(t *testing.T) {
	for _, tc := range []struct {
		code      string
		retryable bool
		action    string
	}{
		{"BL-1001", false, "topUp"},
		{"BL-1102", false, "signIn"},
		{"BL-1202", true, "switchModel"},
		{"BL-1303", true, "none"},
		{"BL-1310", false, "newThread"},
		{"BL-1404", false, "editAttachment"},
		{"BL-1999", true, "none"},
	} {
		fault := BanlvFaultOf(0, tc.code, "", "", false)
		fault.Attempts = 3
		for _, object := range []map[string]any{fault.ClaudeError("rid"), fault.OpenAIError("rid"), fault.ResponseError("rid")} {
			assert.Equal(t, tc.retryable, object["retryable"], tc.code)
			assert.Equal(t, tc.action, object["user_action"], tc.code)
			assert.Equal(t, 3, object["attempts"], tc.code)
		}
	}
	direct := BanlvFaultOf(503, "BL-1303", "", "", false).ForDirectClient(true, false, UpstreamErrorFields{Status: 503})
	assert.NotContains(t, direct.ClaudeError("rid"), "user_action")
}

func TestIsBanlvClientByProtocolHeader(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	c.Set("token_name", "any-name")
	assert.False(t, IsBanlvClient(c))
	c.Request.Header.Set("X-Client-Error-Protocol", BanlvErrorProtocol)
	assert.True(t, IsBanlvClient(c))
	c.Request.Header.Del("X-Client-Error-Protocol")
	c.Set("token_name", "办侣-mac")
	assert.True(t, IsBanlvClient(c), "pre-protocol app versions")
}
