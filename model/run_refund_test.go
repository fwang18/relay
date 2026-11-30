package model

import (
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestValidBanlvRunID(t *testing.T) {
	for _, id := range []string{"abc-123_X", "01JZ4C0Q0J3QEG3A4DYZ7RWJ9B", "a"} {
		assert.True(t, ValidBanlvRunID(id), id)
	}
	for _, id := range []string{"", "a/b", "a b", "中文", "a.b", string(make([]byte, 65))} {
		assert.False(t, ValidBanlvRunID(id), id)
	}
}

func TestApplyBanlvRunRefundOnceAndCap(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:banlv-refund?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&User{}, &Log{}, &RunRefund{}))
	oldDB, oldLogDB := DB, LOG_DB
	DB, LOG_DB = db, db
	t.Cleanup(func() { DB, LOG_DB = oldDB, oldLogDB })
	user := User{Username: "banlv_refund_test", Quota: 1000}
	require.NoError(t, db.Create(&user).Error)
	input := RunRefund{UserID: user.Id, RunID: "run-a", Reason: "upstream_quota", FailedRequestID: "req-a", ConsumedQuota: 700}
	got, err := ApplyBanlvRunRefund(input, 300, 600, 3)
	require.NoError(t, err)
	assert.Equal(t, "pending_review", got.Status)
	assert.Equal(t, 300, got.RefundedQuota)
	assert.Equal(t, 400, got.ReviewQuota)
	again, err := ApplyBanlvRunRefund(input, 300, 600, 3)
	require.NoError(t, err)
	assert.Equal(t, got.RefundedQuota, again.RefundedQuota)
	var saved User
	require.NoError(t, db.First(&saved, user.Id).Error)
	assert.Equal(t, 1300, saved.Quota)
	var count int64
	require.NoError(t, db.Model(&Log{}).Where("type = ?", LogTypeRefund).Count(&count).Error)
	assert.Equal(t, int64(1), count)
}
