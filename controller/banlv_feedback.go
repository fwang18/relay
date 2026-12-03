package controller

import (
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

type banlvFeedbackRequest struct {
	RunID     string `json:"run_id" binding:"required"`
	ObjectKey string `json:"object_key" binding:"required"`
	Text      string `json:"text"`
	Source    string `json:"source"`
	Version   string `json:"version"`
	System    string `json:"system"`
}

func shortField(value string, limit int) string {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > limit {
		value = string([]rune(value)[:limit])
	}
	return value
}

// CreateBanlvFeedback records feedback whose package the same user already
// uploaded through SignBanlvTaskRecordUpload, then posts a Feishu card.
func CreateBanlvFeedback(c *gin.Context) {
	var input banlvFeedbackRequest
	userID := c.GetInt("id")
	if userID <= 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "login required"})
		return
	}
	if err := c.ShouldBindJSON(&input); err != nil ||
		!banlvRunIDPattern.MatchString(input.RunID) ||
		!strings.HasPrefix(input.RunID, "feedback_") ||
		len(input.ObjectKey) > 255 ||
		!strings.HasPrefix(input.ObjectKey, strconv.Itoa(userID)+"/") ||
		!strings.Contains(input.ObjectKey, "/"+input.RunID+"/") ||
		!strings.HasSuffix(input.ObjectKey, ".jsonl.gz") ||
		utf8.RuneCountInString(input.Text) > 1000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid feedback"})
		return
	}
	row := model.BanlvFeedback{
		UserID:    userID,
		RunID:     input.RunID,
		ObjectKey: input.ObjectKey,
		Text:      strings.TrimSpace(input.Text),
		Source:    shortField(input.Source, 24),
		Version:   shortField(input.Version, 40),
		System:    shortField(input.System, 40),
	}
	created, err := model.CreateBanlvFeedback(&row)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not save feedback"})
		return
	}
	if created {
		service.NotifyBanlvFeedback(row)
	}
	c.JSON(http.StatusOK, gin.H{"id": row.ID})
}
