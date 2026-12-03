package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/bytedance/gopkg/util/gopool"
)

// Each Banlv feedback gets its own Feishu card in the 服务监控 group (the owner
// asked for this as an exception to the daily-report-only push rule).

var banlvFeedbackSources = map[string]string{
	"menu":        "头像菜单",
	"error":       "报错行",
	"about":       "关于页",
	"thread_menu": "对话菜单",
}

func banlvFeedbackWebhook() (string, string) {
	return strings.TrimSpace(os.Getenv("BANLV_FEEDBACK_FEISHU_URL")), os.Getenv("BANLV_FEEDBACK_FEISHU_SECRET")
}

// NotifyBanlvFeedback sends the card in the background and marks the row once
// Feishu acknowledges it; the retry loop picks up anything that failed.
func NotifyBanlvFeedback(row model.BanlvFeedback) {
	url, secret := banlvFeedbackWebhook()
	if url == "" {
		return
	}
	gopool.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		deliverBanlvFeedback(ctx, url, secret, row)
	})
}

func deliverBanlvFeedback(ctx context.Context, url, secret string, row model.BanlvFeedback) {
	username, _ := model.GetUsernameById(row.UserID, true)
	if err := postFeishuPayload(ctx, url, secret, BanlvFeedbackCard(row, username)); err != nil {
		logger.LogWarn(ctx, common.LogText("banlv feedback card will retry: id=%d err=%v", row.ID, err))
		return
	}
	if err := model.MarkBanlvFeedbackNotified(row.ID); err != nil {
		logger.LogWarn(ctx, common.LogText("banlv feedback notified flag not saved: id=%d err=%v", row.ID, err))
	}
}

func StartBanlvFeedbackNotifications() {
	url, secret := banlvFeedbackWebhook()
	if !common.IsMasterNode || url == "" {
		return
	}
	gopool.Go(func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			rows, err := model.PendingBanlvFeedback(time.Now().Add(-24*time.Hour).Unix(), 20)
			if err != nil {
				continue
			}
			for _, row := range rows {
				// Leave rows younger than a minute to the request's own send.
				if time.Now().Unix()-row.CreatedAt < 60 {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				deliverBanlvFeedback(ctx, url, secret, row)
				cancel()
			}
		}
	})
}

func clip(text string, limit int) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit]) + "…"
}

// BanlvFeedbackCard builds the interactive card. User text goes in plain_text
// so it cannot mention anyone or inject markdown.
func BanlvFeedbackCard(row model.BanlvFeedback, username string) map[string]any {
	source := banlvFeedbackSources[row.Source]
	if source == "" {
		source = row.Source
	}
	text := clip(row.Text, 300)
	if text == "" {
		text = "（没写说明，只发了诊断）"
	}
	who := fmt.Sprintf("用户 %d", row.UserID)
	if username != "" {
		who = fmt.Sprintf("%s（ID %d）", clip(username, 40), row.UserID)
	}
	field := func(label, value string) map[string]any {
		return map[string]any{"is_short": true, "text": map[string]string{"tag": "plain_text", "content": label + "：" + value}}
	}
	return map[string]any{
		"msg_type": "interactive",
		"card": map[string]any{
			"header": map[string]any{
				"template": "blue",
				"title":    map[string]string{"tag": "plain_text", "content": fmt.Sprintf("【办侣】用户反馈 #%d", row.ID)},
			},
			"elements": []any{
				map[string]any{"tag": "div", "text": map[string]string{"tag": "plain_text", "content": text}},
				map[string]any{"tag": "div", "fields": []any{
					field("谁", who),
					field("版本", clip(row.Version+" · "+row.System, 40)),
					field("从哪点的", source),
					field("时间", time.Unix(row.CreatedAt, 0).In(time.FixedZone("CST", 8*3600)).Format("01-02 15:04")),
				}},
				map[string]any{"tag": "note", "elements": []any{map[string]string{
					"tag":     "plain_text",
					"content": fmt.Sprintf("诊断和对话已存私有桶（30 天删）。要看就对办侣会话说「看反馈 #%d」。", row.ID),
				}}},
			},
		},
	}
}

func postFeishuPayload(ctx context.Context, url, secret string, payload map[string]any) error {
	if secret != "" {
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(timestamp+"\n"+secret))
		payload["timestamp"] = timestamp
		payload["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	body, err := common.Marshal(payload)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid Feishu webhook URL")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return errors.New("Feishu webhook connection failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Feishu webhook returned HTTP %d", response.StatusCode)
	}
	var result struct {
		Code       *int `json:"code"`
		StatusCode *int `json:"StatusCode"`
	}
	if common.DecodeJson(io.LimitReader(response.Body, 4096), &result) != nil {
		return errors.New("invalid Feishu webhook response")
	}
	code := result.Code
	if code == nil {
		code = result.StatusCode
	}
	if code == nil || *code != 0 {
		return errors.New("Feishu webhook rejected the card")
	}
	return nil
}
