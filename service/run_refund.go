package service

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/tidwall/gjson"
)

// A run's cost is counted over the six hours before its last request.
const banlvRunWindowSeconds = 6 * 3600

type BanlvRefundResult struct {
	Status         string  `json:"status"`
	RefundedPoints float64 `json:"refunded_points"`
	Reason         string  `json:"reason"`
}

type banlvRefundConfig struct {
	enabled      bool
	perRunQuota  int
	dailyQuota   int
	monthlyCount int
	quietSeconds int64
}

func currentBanlvRefundConfig() banlvRefundConfig {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	readNumber := func(key string, fallback float64) float64 {
		value, err := strconv.ParseFloat(common.OptionMap[key], 64)
		if err != nil || value < 0 {
			return fallback
		}
		return value
	}
	return banlvRefundConfig{
		enabled:      common.OptionMap["BanlvRunRefundEnabled"] == "true",
		perRunQuota:  int(math.Round(readNumber("BanlvRunRefundPerRunYuan", 5) * common.QuotaPerUnit)),
		dailyQuota:   int(math.Round(readNumber("BanlvRunRefundDailyYuan", 10) * common.QuotaPerUnit)),
		monthlyCount: int(readNumber("BanlvRunRefundMonthlyCount", 3)),
		quietSeconds: int64(readNumber("BanlvRunRefundQuietMinutes", 10) * 60),
	}
}

func banlvRefundResult(refund *model.RunRefund) BanlvRefundResult {
	return BanlvRefundResult{Status: refund.Status,
		RefundedPoints: math.Round(float64(refund.RefundedQuota)/common.QuotaPerUnit*6000) / 100,
		Reason:         refund.Reason}
}

func ProcessBanlvRunRefund(userID int, runID string, scanner bool) (BanlvRefundResult, error) {
	if userID <= 0 || !model.ValidBanlvRunID(runID) {
		return BanlvRefundResult{Status: "not_found"}, nil
	}
	if existing, err := model.GetBanlvRunRefund(userID, runID); err != nil {
		return BanlvRefundResult{}, err
	} else if existing != nil {
		return banlvRefundResult(existing), nil
	}
	config := currentBanlvRefundConfig()
	if !config.enabled {
		return BanlvRefundResult{Status: "pending_review", Reason: "automatic_refunds_disabled"}, nil
	}
	now := time.Now().Unix()
	logs, err := model.GetBanlvRunLogs(userID, now-2*banlvRunWindowSeconds)
	if err != nil {
		return BanlvRefundResult{}, err
	}
	var found bool
	for _, log := range logs {
		if gjson.Get(log.Other, "run_id").String() == runID {
			found = true
			break
		}
	}
	if !found {
		return BanlvRefundResult{Status: "not_found"}, nil
	}
	// A video or image task that is still running may yet refund itself; paying
	// the run now would return the same charge twice.
	if pending, err := model.HasUnfinishedBanlvRunTask(userID, runID, now-2*banlvRunWindowSeconds); err != nil {
		return BanlvRefundResult{}, err
	} else if pending {
		return BanlvRefundResult{Status: "not_found", Reason: "task_in_progress"}, nil
	}
	candidate := evaluateBanlvRun(logs, runID, now, scanner, config.quietSeconds)
	if candidate.Reason == "" {
		return BanlvRefundResult{Status: "not_eligible"}, nil
	}
	candidate.UserID = userID
	candidate.RunID = runID
	result, err := model.ApplyBanlvRunRefund(candidate, config.perRunQuota, config.dailyQuota, config.monthlyCount)
	if err != nil {
		return BanlvRefundResult{}, err
	}
	return banlvRefundResult(result), nil
}

func evaluateBanlvRun(logs []model.Log, runID string, now int64, scanner bool, quietSeconds int64) model.RunRefund {
	var runLogs []model.Log
	for _, log := range logs {
		if gjson.Get(log.Other, "run_id").String() == runID && log.Type != model.LogTypeRefund {
			runLogs = append(runLogs, log)
		}
	}
	if len(runLogs) == 0 {
		return model.RunRefund{}
	}
	last := runLogs[len(runLogs)-1]
	if scanner && now-last.CreatedAt < quietSeconds {
		return model.RunRefund{}
	}
	reason := classifyBanlvFailure(last)
	if isBanlvNoChannel(last) && BanlvModelListed(last.Group, last.ModelName) {
		reason = "no_available_channel"
	}
	if reason == "" {
		return model.RunRefund{}
	}
	// Net cost of the run: charges minus what task billing already gave back.
	var consumed int
	for _, log := range runLogsAll(logs, runID) {
		if log.CreatedAt < last.CreatedAt-banlvRunWindowSeconds || log.Quota <= 0 {
			continue
		}
		switch log.Type {
		case model.LogTypeConsume:
			// A charged request did not fail, whatever was logged on the way.
			if log.RequestId == last.RequestId && last.RequestId != "" {
				return model.RunRefund{}
			}
			consumed += log.Quota
		case model.LogTypeRefund:
			consumed -= log.Quota
		}
	}
	if consumed <= 0 {
		return model.RunRefund{}
	}
	return model.RunRefund{Reason: reason, FailedRequestID: last.RequestId, ConsumedQuota: consumed}
}

func runLogsAll(logs []model.Log, runID string) []model.Log {
	var result []model.Log
	for _, log := range logs {
		if gjson.Get(log.Other, "run_id").String() == runID {
			result = append(result, log)
		}
	}
	return result
}

func isBanlvNoChannel(log model.Log) bool {
	return log.Type == model.LogTypeError && log.ChannelId == 0 &&
		gjson.Get(log.Other, "error_code").String() == string(types.ErrorCodeModelNotFound)
}

// BanlvModelListed reports whether the site sells the model in the group. A
// mistyped model or a group that never had it has no ability row, while one
// whose channels are all disabled still does.
func BanlvModelListed(group, modelName string) bool {
	if modelName == "" || model.DB == nil {
		return false
	}
	query := model.DB.Model(&model.Ability{}).Where("model = ?", modelName)
	if group != "auto" {
		query = query.Where(&model.Ability{Group: group})
		if group == "" {
			return false
		}
	}
	var count int64
	return query.Count(&count).Error == nil && count > 0
}

var banlvRefundScannerOnce sync.Once

func StartBanlvRunRefundScanner() {
	if !common.IsMasterNode {
		return
	}
	banlvRefundScannerOnce.Do(func() {
		gopool.Go(func() {
			ticker := time.NewTicker(5 * time.Minute)
			defer ticker.Stop()
			for range ticker.C {
				if err := ScanBanlvRunRefunds(); err != nil {
					logger.LogWarn(context.Background(), common.LogText("Banlv run refund scan failed: %v", err))
				}
			}
		})
	})
}

func ScanBanlvRunRefunds() error {
	if !currentBanlvRefundConfig().enabled {
		return nil
	}
	logs, err := model.RecentBanlvRunFailureLogs(time.Now().Add(-time.Hour).Unix())
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, log := range logs {
		runID := gjson.Get(log.Other, "run_id").String()
		if !model.ValidBanlvRunID(runID) {
			continue
		}
		key := strconv.Itoa(log.UserId) + "/" + runID
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, err := ProcessBanlvRunRefund(log.UserId, runID, true); err != nil && !errors.Is(err, context.Canceled) {
			logger.LogWarn(context.Background(), common.LogText("Banlv run refund failed for user %d: %v", log.UserId, err))
		}
	}
	return nil
}

// classifyBanlvFailure deliberately ignores error text. An upstream new-api
// can report its own quota failure using wording that sounds like our user ran
// out of quota; channel ownership is the deciding fact.
func classifyBanlvFailure(log model.Log) string {
	// A request the user stopped is not our failure.
	if log.Type != model.LogTypeError || gjson.Get(log.Other, "client_gone").Bool() {
		return ""
	}
	status := gjson.Get(log.Other, "status_code").Int()
	code := strings.ToLower(gjson.Get(log.Other, "error_code").String())
	// Problems with the request itself, whatever status the upstream gave them.
	for _, userFault := range []string{"content_policy", "context_length", "sensitive_words", "violation_fee", "request_rejected", "invalid_request"} {
		if strings.Contains(code, userFault) {
			return ""
		}
	}
	if log.ChannelId > 0 {
		switch {
		case strings.Contains(code, "insufficient") && strings.Contains(code, "quota"):
			return "upstream_quota"
		case status == 401 || status == 402 || status == 403:
			return "upstream_auth"
		case status == 429:
			return "upstream_rate_limit"
		case status >= 500 || status == 408 || code == "do_request_failed" || strings.Contains(code, "timeout"):
			return "upstream_unavailable"
		}
	}
	if isBanlvNoChannel(log) {
		return "" // ours only for a listed model; see evaluateBanlvRun
	}
	if status >= 500 && gjson.Get(log.Other, "error_type").String() == "new_api_error" {
		return "site_error"
	}
	return ""
}
