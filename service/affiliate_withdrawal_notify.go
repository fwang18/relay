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

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/bytedance/gopkg/util/gopool"
)

func StartAffiliateWithdrawalNotifications() {
	url := strings.TrimSpace(os.Getenv("AFF_WITHDRAWAL_FEISHU_URL"))
	if !common.IsMasterNode || url == "" {
		return
	}
	secret := os.Getenv("AFF_WITHDRAWAL_FEISHU_SECRET")
	gopool.Go(func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			sent, err := model.NotifyPendingAffWithdrawals(ctx, func(rows []model.AffWithdrawalNotice) error {
				return sendAffiliateWithdrawalNotice(ctx, url, secret, rows)
			})
			cancel()
			if err != nil {
				logger.LogWarn(context.Background(), common.LogText("affiliate withdrawal notification will retry: %v", err))
			} else if sent > 0 {
				logger.LogInfo(context.Background(), common.LogText("affiliate withdrawal reminders delivered: count=%d", sent))
			}
			<-ticker.C
		}
	})
}

func sendAffiliateWithdrawalNotice(ctx context.Context, url, secret string, rows []model.AffWithdrawalNotice) error {
	var message strings.Builder
	fmt.Fprintf(&message, "[relay] <at user_id=\"all\">所有人</at> 推广佣金提现待处理（%d 笔）", len(rows))
	for _, row := range rows {
		fmt.Fprintf(&message, "\n申请 #%d · ¥%d.%02d", row.ID, row.AmountCents/100, row.AmountCents%100)
	}
	message.WriteString("\n审核入口 https://guizhiapi.com/console/invite")
	payload := map[string]any{
		"msg_type": "text",
		"content":  map[string]string{"text": message.String()},
	}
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
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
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
	if code == nil {
		return errors.New("Feishu webhook did not acknowledge delivery")
	}
	if *code != 0 {
		return fmt.Errorf("Feishu webhook rejected the notification (code %d)", *code)
	}
	return nil
}
