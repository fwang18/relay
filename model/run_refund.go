package model

import (
	"errors"
	"fmt"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/bytedance/gopkg/util/gopool"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type RunRefund struct {
	ID              int64  `json:"id" gorm:"primaryKey"`
	UserID          int    `json:"user_id" gorm:"uniqueIndex:idx_run_refund_user_run;index:idx_run_refund_user_time"`
	RunID           string `json:"run_id" gorm:"type:varchar(64);uniqueIndex:idx_run_refund_user_run"`
	Status          string `json:"status" gorm:"type:varchar(24)"`
	Reason          string `json:"reason" gorm:"type:varchar(64)"`
	FailedRequestID string `json:"failed_request_id" gorm:"type:varchar(64)"`
	ConsumedQuota   int    `json:"consumed_quota"`
	RefundedQuota   int    `json:"refunded_quota"`
	ReviewQuota     int    `json:"review_quota"`
	CreatedAt       int64  `json:"created_at" gorm:"index:idx_run_refund_user_time"`
}

func GetBanlvRunRefund(userID int, runID string) (*RunRefund, error) {
	var refund RunRefund
	err := DB.Where("user_id = ? AND run_id = ?", userID, runID).First(&refund).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &refund, nil
}

func GetBanlvRunLogs(userID int, since int64) ([]Log, error) {
	var logs []Log
	err := LOG_DB.Where("user_id = ? AND created_at >= ? AND type IN ?", userID, since, []int{LogTypeConsume, LogTypeError, LogTypeRefund}).
		Order("created_at ASC, id ASC").Limit(5001).Find(&logs).Error
	if err != nil {
		return nil, err
	}
	if len(logs) > 5000 {
		return nil, errors.New("too many recent logs for automatic run refund")
	}
	return logs, nil
}

// HasUnfinishedBanlvRunTask reports whether an async task of the run has not
// reached a final status.
func HasUnfinishedBanlvRunTask(userID int, runID string, since int64) (bool, error) {
	var tasks []Task
	err := DB.Where("user_id = ? AND submit_time >= ? AND status NOT IN ?", userID, since,
		[]TaskStatus{TaskStatusFailure, TaskStatusSuccess}).Find(&tasks).Error
	if err != nil {
		return false, err
	}
	for _, task := range tasks {
		if task.PrivateData.BanlvRunID == runID {
			return true, nil
		}
	}
	return false, nil
}

func RecentBanlvRunFailureLogs(since int64) ([]Log, error) {
	var logs []Log
	err := LOG_DB.Where("type = ? AND created_at >= ? AND other LIKE ?", LogTypeError, since, `%"run_id"%`).
		Order("created_at DESC, id DESC").Limit(5001).Find(&logs).Error
	if err != nil {
		return nil, err
	}
	if len(logs) > 5000 {
		return nil, errors.New("too many recent errors for automatic run refund scan")
	}
	return logs, nil
}

// ApplyBanlvRunRefund keeps the unique claim, user balance and visible log in
// one database transaction. Separate log databases cannot provide that
// guarantee, so auto-refunds fail closed in that configuration.
func ApplyBanlvRunRefund(input RunRefund, perRunCap, dailyCap, monthlyCount int) (*RunRefund, error) {
	if DB == nil || LOG_DB != DB {
		return nil, errors.New("automatic run refunds require logs and users in the same database")
	}
	if !ValidBanlvRunID(input.RunID) || input.UserID <= 0 || input.ConsumedQuota <= 0 || input.Reason == "" {
		return nil, errors.New("invalid run refund")
	}
	var result RunRefund
	var credited int
	err := DB.Transaction(func(tx *gorm.DB) error {
		var user User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&user, input.UserID).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ? AND run_id = ?", input.UserID, input.RunID).First(&result).Error; err == nil {
			return nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		now := time.Now()
		zone := time.FixedZone("CST", 8*3600)
		local := now.In(zone)
		dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, zone).Unix()
		monthStart := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, zone).Unix()
		var spent int64
		if err := tx.Model(&RunRefund{}).Where("user_id = ? AND created_at >= ?", input.UserID, dayStart).
			Select("COALESCE(SUM(refunded_quota), 0)").Scan(&spent).Error; err != nil {
			return err
		}
		var count int64
		if err := tx.Model(&RunRefund{}).Where("user_id = ? AND created_at >= ? AND refunded_quota > 0", input.UserID, monthStart).Count(&count).Error; err != nil {
			return err
		}
		refund := input.ConsumedQuota
		if refund > perRunCap {
			refund = perRunCap
		}
		if remain := dailyCap - int(spent); refund > remain {
			refund = max(0, remain)
		}
		if count >= int64(monthlyCount) {
			refund = 0
		}
		if refund < 0 {
			refund = 0
		}
		input.CreatedAt = now.Unix()
		input.RefundedQuota = refund
		input.ReviewQuota = input.ConsumedQuota - refund
		input.Status = "refunded"
		if input.ReviewQuota > 0 {
			input.Status = "pending_review"
		}
		insert := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&input)
		if insert.Error != nil {
			return insert.Error
		}
		if insert.RowsAffected == 0 {
			return tx.Where("user_id = ? AND run_id = ?", input.UserID, input.RunID).First(&result).Error
		}
		result = input
		if refund == 0 {
			return nil
		}
		if err := common.ValidateWalletQuota(refund); err != nil {
			return err
		}
		updated := tx.Model(&User{}).Where("id = ? AND quota <= ?", input.UserID, common.MaxWalletQuota-refund).
			Update("quota", gorm.Expr("quota + ?", refund))
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return errors.New("user quota cannot be increased")
		}
		other := NewLogOther()
		other.SetPublic("run_id", input.RunID)
		other.SetPublic("reason", input.Reason)
		other.SetPublic("failed_request_id", input.FailedRequestID)
		other.SetPublic("consumed_quota", input.ConsumedQuota)
		other.SetPublic("refunded_quota", refund)
		other.SetPublic("capped", input.ReviewQuota > 0)
		log := Log{UserId: input.UserID, Username: user.Username, CreatedAt: input.CreatedAt,
			Type: LogTypeRefund, Content: fmt.Sprintf("任务因我们这边的问题中断，退回 %.2f 办公点", float64(refund)/common.QuotaPerUnit*60),
			Quota: refund, Other: other.JSONString()}
		ensureLogRequestId(&log)
		if err := tx.Create(&log).Error; err != nil {
			return err
		}
		credited = refund
		return nil
	})
	if err != nil {
		return nil, err
	}
	if credited > 0 {
		gopool.Go(func() {
			if err := cacheIncrUserQuota(input.UserID, int64(credited)); err != nil {
				common.SysError(common.LogText("failed to update run refund quota cache: %s", err.Error()))
			}
		})
	}
	return &result, nil
}
