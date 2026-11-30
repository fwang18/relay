package service

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClassifyBanlvFailure(t *testing.T) {
	cases := []struct {
		name string
		log  model.Log
		want string
	}{
		{"upstream quota", model.Log{Type: model.LogTypeError, ChannelId: 6, Other: `{"error_type":"upstream_error","status_code":403,"error_code":"insufficient_user_quota"}`}, "upstream_quota"},
		{"upstream auth", model.Log{Type: model.LogTypeError, ChannelId: 6, Other: `{"error_type":"upstream_error","status_code":401}`}, "upstream_auth"},
		{"upstream rate limit", model.Log{Type: model.LogTypeError, ChannelId: 6, Other: `{"error_type":"upstream_error","status_code":429}`}, "upstream_rate_limit"},
		{"upstream timeout", model.Log{Type: model.LogTypeError, ChannelId: 6, Other: `{"error_type":"upstream_error","error_code":"do_request_failed"}`}, "upstream_unavailable"},
		{"upstream 500", model.Log{Type: model.LogTypeError, ChannelId: 6, Other: `{"error_type":"upstream_error","status_code":502}`}, "upstream_unavailable"},
		{"site 500", model.Log{Type: model.LogTypeError, Other: `{"error_type":"new_api_error","status_code":500}`}, "site_error"},
		{"user 400", model.Log{Type: model.LogTypeError, ChannelId: 6, Other: `{"error_type":"upstream_error","status_code":400}`}, ""},
		{"user quota", model.Log{Type: model.LogTypeError, Other: `{"error_type":"new_api_error","status_code":403,"error_code":"insufficient_user_quota"}`}, ""},
		{"upstream content policy", model.Log{Type: model.LogTypeError, ChannelId: 6, Other: `{"error_type":"upstream_error","status_code":403,"error_code":"content_policy_violation"}`}, ""},
		{"success", model.Log{Type: model.LogTypeConsume, ChannelId: 6, Other: `{}`}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, classifyBanlvFailure(tc.log)) })
	}
}

func TestClassifyBanlvFailureExclusions(t *testing.T) {
	stopped := model.Log{Type: model.LogTypeError, ChannelId: 6, Other: `{"client_gone":true,"status_code":500,"error_code":"do_request_failed"}`}
	assert.Empty(t, classifyBanlvFailure(stopped))
	noChannel := model.Log{Type: model.LogTypeError, Other: `{"error_type":"new_api_error","status_code":503,"error_code":"model_not_found"}`}
	assert.Empty(t, classifyBanlvFailure(noChannel))
}

func TestEvaluateBanlvRunSubtractsEarlierTaskRefund(t *testing.T) {
	now := time.Now().Unix()
	logs := []model.Log{
		{Id: 1, Type: model.LogTypeConsume, CreatedAt: now - 100, Quota: 500, Other: `{"run_id":"r2"}`},
		{Id: 2, Type: model.LogTypeRefund, CreatedAt: now - 80, Quota: 200, Other: `{"run_id":"r2","task_id":"task_1"}`},
		{Id: 3, Type: model.LogTypeError, ChannelId: 6, CreatedAt: now - 10, Other: `{"run_id":"r2","status_code":502,"error_type":"upstream_error"}`},
	}
	assert.Equal(t, 300, evaluateBanlvRun(logs, "r2", now, false, 10).ConsumedQuota)
}

func TestEvaluateBanlvRunUsesFinalRequestAndSixHourCost(t *testing.T) {
	now := time.Now().Unix()
	logs := []model.Log{
		{Id: 1, Type: model.LogTypeConsume, CreatedAt: now - 100, Quota: 100, RequestId: "ok", Other: `{"run_id":"r1"}`},
		{Id: 2, Type: model.LogTypeError, ChannelId: 6, CreatedAt: now - 20, RequestId: "failed", Other: `{"run_id":"r1","error_type":"upstream_error","status_code":403,"error_code":"insufficient_user_quota"}`},
	}
	got := evaluateBanlvRun(logs, "r1", now, false, 10)
	assert.Equal(t, "upstream_quota", got.Reason)
	assert.Equal(t, 100, got.ConsumedQuota)
	assert.Equal(t, "failed", got.FailedRequestID)
	logs = append(logs, model.Log{Id: 3, Type: model.LogTypeConsume, CreatedAt: now - 1, Quota: 50, Other: `{"run_id":"r1"}`})
	assert.Empty(t, evaluateBanlvRun(logs, "r1", now, false, 10).Reason)
	assert.Empty(t, evaluateBanlvRun(logs[:2], "r1", now, true, 60).Reason)
}

func TestEvaluateBanlvRunNoChannelNeedsListedModel(t *testing.T) {
	require.NoError(t, model.DB.AutoMigrate(&model.Ability{}))
	require.NoError(t, model.DB.Create(&model.Ability{Group: "cc", Model: "banlv-listed", ChannelId: 9901}).Error)
	t.Cleanup(func() { model.DB.Where("channel_id = ?", 9901).Delete(&model.Ability{}) })
	now := time.Now().Unix()
	evaluate := func(group, modelName string) string {
		logs := []model.Log{
			{Id: 1, Type: model.LogTypeConsume, CreatedAt: now - 100, Quota: 100, RequestId: "ok", Other: `{"run_id":"r3"}`},
			{Id: 2, Type: model.LogTypeError, CreatedAt: now - 20, RequestId: "failed", Group: group, ModelName: modelName,
				Other: `{"run_id":"r3","error_type":"new_api_error","status_code":503,"error_code":"model_not_found"}`},
		}
		return evaluateBanlvRun(logs, "r3", now, false, 10).Reason
	}
	assert.Equal(t, "no_available_channel", evaluate("cc", "banlv-listed"))
	assert.Equal(t, "no_available_channel", evaluate("auto", "banlv-listed"))
	assert.Empty(t, evaluate("other", "banlv-listed"))
	assert.Empty(t, evaluate("cc", "banlv-typo"))
}
