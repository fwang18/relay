package model

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// BanlvFeedback is one feedback the Banlv desktop app sent with a diagnostics
// package already uploaded to the private task record bucket.
type BanlvFeedback struct {
	ID        int64  `json:"id" gorm:"primaryKey"`
	UserID    int    `json:"user_id" gorm:"uniqueIndex:idx_banlv_feedback_user_run;index"`
	RunID     string `json:"run_id" gorm:"type:varchar(128);uniqueIndex:idx_banlv_feedback_user_run"`
	ObjectKey string `json:"object_key" gorm:"type:varchar(255)"`
	Text      string `json:"text" gorm:"type:text"`
	Source    string `json:"source" gorm:"type:varchar(24)"`
	Version   string `json:"version" gorm:"type:varchar(40)"`
	System    string `json:"system" gorm:"type:varchar(40)"`
	Notified  bool   `json:"notified" gorm:"index"`
	CreatedAt int64  `json:"created_at" gorm:"index"`
}

// CreateBanlvFeedback stores a feedback once per user and run; a retried
// request returns the row created the first time.
func CreateBanlvFeedback(feedback *BanlvFeedback) (created bool, err error) {
	var existing BanlvFeedback
	err = DB.Where("user_id = ? AND run_id = ?", feedback.UserID, feedback.RunID).First(&existing).Error
	if err == nil {
		*feedback = existing
		return false, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return false, err
	}
	feedback.CreatedAt = time.Now().Unix()
	if err := DB.Create(feedback).Error; err != nil {
		if DB.Where("user_id = ? AND run_id = ?", feedback.UserID, feedback.RunID).First(&existing).Error == nil {
			*feedback = existing
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func MarkBanlvFeedbackNotified(id int64) error {
	return DB.Model(&BanlvFeedback{}).Where("id = ?", id).Update("notified", true).Error
}

// PendingBanlvFeedback lists recent feedback whose Feishu card has not gone out.
func PendingBanlvFeedback(since int64, limit int) ([]BanlvFeedback, error) {
	var rows []BanlvFeedback
	err := DB.Where("notified = ? AND created_at >= ?", false, since).Order("id ASC").Limit(limit).Find(&rows).Error
	return rows, err
}
