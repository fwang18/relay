package service

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
)

const moderationSwitchKey = "relay:moderation-switch"

// IsModerationBlock reports whether err is an upstream content moderation
// rejection (HTTP 400 whose body matches common.ModerationBlockKeywords).
// Billing violation errors are excluded: they stay on their own path.
func IsModerationBlock(err *types.NewAPIError) bool {
	if err == nil || err.GetErrorType() == types.ErrorTypeNewAPIError || IsViolationFeeCode(err.GetErrorCode()) || HasCSAMViolationMarker(err) {
		return false
	}
	return common.IsModerationBlockText(err.StatusCode, string(err.GetErrorCode()), string(err.GetErrorType()), err.Error())
}

// ModerationRetryDecision lets a request rejected by upstream content moderation
// move to the next channel of the group once. Nothing was generated and nothing
// has reached the client, so replaying is safe whatever the tools or session
// mode; a strict session binding does not hold the request on the blocked
// channel. A second rejection, or an error of another kind, is left to the
// callers' normal retry decision (decided is false for the latter).
func ModerationRetryDecision(c *gin.Context, channelID int, err *types.NewAPIError, remaining int) (decision PolicyDecision, decided bool) {
	if !IsModerationBlock(err) {
		return PolicyDecision{}, false
	}
	state := RequestPolicy(c)
	stop := PolicyDecision{Action: "stop", Source: "moderation"}
	switch {
	case state.ModerationSwitches >= 1:
		stop.Reason = "moderation_still_blocked"
	case c.Writer.Written() || c.Request.Context().Err() != nil:
		stop.Reason = "output_already_sent"
	case GetChannelConstraints(c).SuppressesRetry():
		stop.Reason = "pinned_channel"
	case remaining <= 0:
		stop.Reason = "attempt_budget_exhausted"
	default:
		state.ModerationSwitches++
		c.Set(moderationSwitchKey, true)
		ExcludeFailedFirstResponseChannel(c, channelID)
		return PolicyDecision{Action: "retry", Reason: "moderation_block_switch_channel", Source: "moderation"}, true
	}
	return stop, true
}

// DecideRelayRetry is the single retry decision for relay attempts. The reason
// is recorded in the request policy decision events of the log details.
func DecideRelayRetry(c *gin.Context, err *types.NewAPIError, retryTimes int) PolicyDecision {
	if err == nil {
		return PolicyDecision{Action: "stop", Reason: "request_completed", Source: "system"}
	}
	if ShouldSkipRetryAfterChannelAffinityFailure(c) {
		source := RequestPolicy(c).SessionModeSource
		if source == "" {
			source = "session_rule"
		}
		return PolicyDecision{Action: "stop", Reason: "strict_session", Source: source}
	}
	if GetChannelConstraints(c).SuppressesRetry() {
		return PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}
	}
	if types.IsChannelError(err) {
		return PolicyDecision{Action: "retry", Reason: "channel_error", Source: "system"}
	}
	if types.IsSkipRetryError(err) {
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}
	}
	if retryTimes <= 0 {
		return PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}
	}
	code := err.StatusCode
	if code >= 200 && code < 300 {
		return PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}
	}
	if code < 100 || code > 599 {
		return PolicyDecision{Action: "retry", Reason: "unrecognized_status", Source: "system"}
	}
	if operation_setting.IsAlwaysSkipRetryCode(err.GetErrorCode()) {
		return PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}
	}
	// A timeout status (408/504/524) may arrive after part of the answer;
	// only a response that has not started can go to another channel.
	if c.Writer.Written() {
		return PolicyDecision{Action: "stop", Reason: "output_already_sent", Source: "system"}
	}
	if operation_setting.ShouldRetryByStatusCode(code) {
		return PolicyDecision{Action: "retry", Reason: "retry_status_matched", Source: "global"}
	}
	return PolicyDecision{Action: "stop", Reason: "status_not_retryable", Source: "global"}
}

func ShouldRetryRelayError(c *gin.Context, openaiErr *types.NewAPIError, retryTimes int) bool {
	return DecideRelayRetry(c, openaiErr, retryTimes).Action == "retry"
}

func ProcessChannelError(c *gin.Context, channelError types.ChannelError, err *types.NewAPIError, relayInfo *relaycommon.RelayInfo) {
	if err == nil {
		return
	}
	upstreamURLs := common.UpstreamAddresses(c)
	logger.LogError(c, common.LogText("channel error (channel #%d, status code: %d): %s", channelError.ChannelId, err.StatusCode, common.LocalLogPreview(err.MaskSensitiveErrorWithStatusCode(upstreamURLs...))))
	if ShouldDisableChannel(err) && channelError.AutoBan {
		reason := err.MaskSensitiveErrorWithStatusCode(upstreamURLs...)
		gopool.Go(func() {
			DisableChannel(channelError, reason)
		})
	}

	RecordRelayErrorLog(c, channelError.ChannelId, err, relayInfo)
}

// RecordRelayErrorLog writes the error log of a failed relay request when
// error logs are on. channelId is 0 for a request that reached no channel.
func RecordRelayErrorLog(c *gin.Context, channelId int, err *types.NewAPIError, relayInfo *relaycommon.RelayInfo) {
	if !constant.ErrorLogEnabled || err == nil {
		return
	}
	upstream := err.GetErrorType() != types.ErrorTypeNewAPIError
	fault := BanlvFaultOfError(err)
	if !types.IsRecordErrorLog(err) && !(channelId == 0 && (fault.Code == "BL-1001" || fault.Code == "BL-1002" || fault.Code == "BL-1003")) {
		return
	}
	userId := c.GetInt("id")
	tokenName := c.GetString("token_name")
	modelName := c.GetString("original_model")
	tokenId := c.GetInt("token_id")
	userGroup := c.GetString("group")
	other := model.NewLogOther()
	model.AppendBanlvRunID(c, other)
	if model.BanlvRunID(c) != "" && c.Request.Context().Err() != nil {
		other.SetPublic("client_gone", true)
	}
	if c.Request != nil && c.Request.URL != nil {
		other.SetPublic("request_path", c.Request.URL.Path)
	}
	other.SetPublic("error_type", err.GetErrorType())
	other.SetPublic("error_code", err.GetErrorCode())
	other.SetPublic("status_code", err.StatusCode)
	other.SetPublic("banlv_code", fault.Code)
	other.SetPublic("client_view", relayErrorClientView(c, fault, upstream, err))
	if c.GetBool(streamErrorLoggedKey) {
		other.SetAdmin("fault_stage", "mid_stream")
	}
	if upstream {
		other.SetAdmin("upstream_status", err.StatusCode)
		other.SetAdmin("upstream_code", err.GetErrorCode())
		other.SetAdmin("fault_source", "upstream")
		fields := UpstreamErrorFieldsOf(err)
		verdict := common.JudgeUpstreamError("claude", fields)
		if verdict.Rule == nil {
			verdict = common.JudgeUpstreamError("openai", fields)
		}
		other.SetAdmin("upstream_origin", verdict.Origin)
		if verdict.Rule != nil {
			other.SetAdmin("upstream_rule", verdict.Rule.ID)
		}
		if verdict.StrippedTail {
			other.SetAdmin("stripped_tail", true)
		}
		if err.UpstreamBody != "" {
			other.SetAdmin("upstream_raw", upstreamRawForLog(c, err.UpstreamBody))
		}
	} else {
		other.SetAdmin("fault_source", "local")
	}
	AppendRelayLogAdminInfo(c, relayInfo, other)
	appendRequestPluginRecord(relayInfo, other)
	AppendResponseModelLogInfo(relayInfo, other)
	AppendTaskPluginContextAuditInfo(c, other)
	startTime := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
	if startTime.IsZero() {
		startTime = time.Now()
	}
	useTimeSeconds := int(time.Since(startTime).Seconds())
	model.RecordErrorLog(c, userId, channelId, modelName, tokenName, relayErrorLogMessage(c, channelId, err), tokenId, useTimeSeconds, common.GetContextKeyBool(c, constant.ContextKeyIsStream), userGroup, other)
}

// upstreamRawLogLimit bounds other.admin_info.upstream_raw.
const upstreamRawLogLimit = 2048

var (
	upstreamRawEmail = regexp.MustCompile(`[\w.+-]+@[\w-]+\.[\w.]+`)
	upstreamRawKey   = regexp.MustCompile(`\b(sk|cr|key)-[A-Za-z0-9_\-]{6,}`)
)

// upstreamRawForLog is the upstream error body kept in the admin log, with
// keys, e-mails and upstream hosts masked, cut to 2 KB.
func upstreamRawForLog(c *gin.Context, body string) string {
	body = common.MaskSensitiveInfo(body, common.UpstreamAddresses(c)...)
	body = upstreamRawEmail.ReplaceAllString(body, "***@***")
	body = upstreamRawKey.ReplaceAllString(body, "${1}-***")
	if len(body) > upstreamRawLogLimit {
		body = strings.ToValidUTF8(body[:upstreamRawLogLimit], "")
	}
	return body
}

// UpstreamErrorFieldsOf returns the vendor error fields an attempt received,
// before any gateway wording is added to the message.
// BanlvFaultOfError classifies a relay error. An upstream error is read by
// the upstream's own error type and code as well as the relay's wrapper, so an
// upstream "400 invalid_request_error" is not taken for a passing line fault.
func BanlvFaultOfError(err *types.NewAPIError) common.BanlvFault {
	upstream := err.GetErrorType() != types.ErrorTypeNewAPIError
	code, kind := string(err.GetErrorCode()), string(err.GetErrorType())
	if upstream {
		fields := UpstreamErrorFieldsOf(err)
		code = strings.TrimSpace(code + " " + fields.Code)
		kind = strings.TrimSpace(kind + " " + fields.Type)
	}
	return common.BanlvFaultOf(err.StatusCode, code, kind, err.Error(), upstream)
}

func UpstreamErrorFieldsOf(err *types.NewAPIError) common.UpstreamErrorFields {
	if err == nil {
		return common.UpstreamErrorFields{}
	}
	fields := common.UpstreamErrorFields{Status: err.StatusCode, Message: err.Error(), Body: err.UpstreamBody}
	switch relayErr := err.RelayError.(type) {
	case types.OpenAIError:
		fields.Type = relayErr.Type
		fields.Message = relayErr.Message
		if relayErr.Code != nil {
			fields.Code = fmt.Sprint(relayErr.Code)
		}
	case types.ClaudeError:
		fields.Type = relayErr.Type
		fields.Message = relayErr.Message
	}
	return fields
}

const streamErrorLoggedKey = "relay_stream_error_logged"

// relayErrorClientView names what the client saw: official (the vendor's own
// sentence), mimic (a vendor-style error), zh (the site's text) or banlv.
func relayErrorClientView(c *gin.Context, fault common.BanlvFault, upstream bool, err *types.NewAPIError) string {
	if common.IsBanlvClient(c) {
		return "banlv"
	}
	claude := c.Request != nil && c.Request.URL != nil && strings.HasPrefix(c.Request.URL.Path, "/v1/messages")
	switch fault.ForDirectClient(claude, upstream, UpstreamErrorFieldsOf(err)).Style {
	case common.ErrorStyleOfficialPassthrough:
		return "official"
	case common.ErrorStyleSiteText:
		return "zh"
	default:
		return "mimic"
	}
}

// RecordStreamErrorLog writes the error log of an upstream error that arrived
// inside a stream already sent to the client, once per request.
func RecordStreamErrorLog(c *gin.Context, relayInfo *relaycommon.RelayInfo, fields common.UpstreamErrorFields) {
	if c == nil || c.GetBool(streamErrorLoggedKey) {
		return
	}
	c.Set(streamErrorLoggedKey, true)
	status := fields.Status
	if status < 400 {
		status = http.StatusBadGateway
	}
	openAIError := types.OpenAIError{Message: fields.Message, Type: fields.Type}
	if fields.Code != "" {
		openAIError.Code = fields.Code
	}
	err := types.WithOpenAIError(openAIError, status)
	err.UpstreamBody = fields.Body
	channelID := common.GetContextKeyInt(c, constant.ContextKeyChannelId)
	RecordRelayErrorLog(c, channelID, err, relayInfo)
	if IsStreamOverloadError(fields) {
		NoteChannelModelOutcome(channelID, common.GetContextKeyString(c, constant.ContextKeyOriginalModel), err, time.Now())
	}
}

// IsStreamOverloadError reports an error frame inside a stream that says the
// upstream is overloaded, rate limited or failing on its side. Stream errors
// carry no HTTP status of their own, so the type, code and message decide.
func IsStreamOverloadError(fields common.UpstreamErrorFields) bool {
	if fields.Status == http.StatusTooManyRequests || fields.Status >= 500 {
		return true
	}
	text := strings.ToLower(fields.Type + " " + fields.Code + " " + fields.Message)
	for _, marker := range []string{"overload", "server_error", "api_error", "rate_limit", "capacity", "unavailable", "internal"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}
