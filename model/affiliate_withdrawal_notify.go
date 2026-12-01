package model

import (
	"context"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const affiliateWithdrawalFeishuState = "AffWithdrawalFeishuNotifiedIDs"

type AffWithdrawalNotice struct {
	ID          int
	AmountCents int64
}

// NotifyPendingAffWithdrawals records a notice only after delivery succeeds.
// The state row serializes notification runners without locking payout rows.
func NotifyPendingAffWithdrawals(ctx context.Context, deliver func([]AffWithdrawalNotice) error) (int, error) {
	var sent int
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		state := Option{Key: affiliateWithdrawalFeishuState, Value: "[]"}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&state).Error; err != nil {
			return err
		}
		if err := lockForUpdate(tx).Where(&Option{Key: state.Key}).Take(&state).Error; err != nil {
			return err
		}
		var previous []int
		if err := common.UnmarshalJsonStr(state.Value, &previous); err != nil {
			return err
		}
		seen := make(map[int]bool, len(previous))
		for _, id := range previous {
			seen[id] = true
		}

		var pending []AffWithdrawalNotice
		if err := tx.Model(&AffWithdrawal{}).Select("id", "amount_cents").
			Where("kind = ? AND status = ?", "payout", AffPending).
			Order("id").Find(&pending).Error; err != nil {
			return err
		}
		current := make([]int, 0, len(previous))
		var batch []AffWithdrawalNotice
		for _, row := range pending {
			if seen[row.ID] {
				current = append(current, row.ID)
			} else if len(batch) < 20 {
				batch = append(batch, row)
			}
		}
		if len(batch) > 0 {
			if err := deliver(batch); err != nil {
				return err
			}
			for _, row := range batch {
				current = append(current, row.ID)
			}
		}
		slices.Sort(current)
		if !slices.Equal(previous, current) {
			value, err := common.Marshal(current)
			if err != nil {
				return err
			}
			if err := tx.Model(&state).Update("value", string(value)).Error; err != nil {
				return err
			}
		}
		sent = len(batch)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return sent, nil
}
