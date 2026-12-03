package model

import (
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestCreateBanlvFeedbackOncePerRun(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:banlv-feedback?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&BanlvFeedback{}))
	oldDB := DB
	DB = db
	t.Cleanup(func() { DB = oldDB })

	first := BanlvFeedback{UserID: 7, RunID: "feedback_a_1", ObjectKey: "7/2026-12-02/feedback_a_1/x.jsonl.gz", Text: "打不开"}
	created, err := CreateBanlvFeedback(&first)
	require.NoError(t, err)
	assert.True(t, created)
	again := BanlvFeedback{UserID: 7, RunID: "feedback_a_1", Text: "retry"}
	created, err = CreateBanlvFeedback(&again)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, first.ID, again.ID)
	assert.Equal(t, "打不开", again.Text)

	pending, err := PendingBanlvFeedback(0, 10)
	require.NoError(t, err)
	assert.Len(t, pending, 1)
	require.NoError(t, MarkBanlvFeedbackNotified(first.ID))
	pending, err = PendingBanlvFeedback(0, 10)
	require.NoError(t, err)
	assert.Empty(t, pending)
}
