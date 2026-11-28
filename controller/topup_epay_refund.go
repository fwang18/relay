package controller

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

type adminEpayReversalRequest struct {
	TradeNo   string `json:"trade_no"`
	Action    string `json:"action"` // refund, mark_refunded, chargeback
	Reason    string `json:"reason"`
	Confirmed bool   `json:"confirmed"`
}

var epayRefundHTTPClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
}
var errEpayRefundRejected = errors.New("epay refund rejected")
var errEpayRefundConfiguration = errors.New("epay V1 refund is not configured")

// requestEpayFullRefund uses the provider's documented V1 refund API. The
// merchant key stays in the POST body and is never included in error logs.
func requestEpayFullRefund(topUp *model.TopUp) error {
	if operation_setting.GetPaymentSetting().EpaySignType != operation_setting.EpaySignTypeMD5 ||
		operation_setting.EpayId == "" || operation_setting.EpayKey == "" {
		return errEpayRefundConfiguration
	}
	base, err := url.Parse(operation_setting.PayAddress)
	if err != nil || (base.Scheme != "https" && (base.Scheme != "http" || (base.Hostname() != "localhost" && base.Hostname() != "127.0.0.1"))) || base.Host == "" || base.User != nil {
		return errEpayRefundConfiguration
	}
	endpoint := base.JoinPath("api.php")
	query := endpoint.Query()
	query.Set("act", "refund")
	endpoint.RawQuery = query.Encode()
	form := url.Values{
		"pid":          {operation_setting.EpayId},
		"key":          {operation_setting.EpayKey},
		"out_trade_no": {topUp.TradeNo},
		"money":        {strconv.FormatFloat(topUp.Money, 'f', 2, 64)},
	}
	request, err := http.NewRequest(http.MethodPost, endpoint.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := epayRefundHTTPClient.Do(request)
	if err != nil {
		return errors.New("epay refund request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("epay refund gateway returned an error")
	}
	var result struct {
		Code *int `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 65536)).Decode(&result); err != nil || result.Code == nil {
		return errors.New("epay refund was not confirmed")
	}
	if *result.Code != 0 {
		return errEpayRefundRejected
	}
	return nil
}

// AdminReverseEpayTopUp is an explicit administrator order operation. A
// chargeback or already-completed external refund must be manually verified.
func AdminReverseEpayTopUp(c *gin.Context) {
	var req adminEpayReversalRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.TradeNo == "" || !req.Confirmed {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if req.Action != "refund" && req.Action != "mark_refunded" && req.Action != "chargeback" && req.Action != "clear_refund_review" {
		common.ApiErrorT(c, "Invalid reversal action")
		return
	}
	if req.Action != "refund" && strings.TrimSpace(req.Reason) == "" {
		common.ApiErrorT(c, "A verification note is required")
		return
	}
	LockOrder(req.TradeNo)
	defer UnlockOrder(req.TradeNo)
	topUp := model.GetTopUpByTradeNo(req.TradeNo)
	if topUp == nil || topUp.PaymentProvider != model.PaymentProviderEpay {
		common.ApiErrorT(c, "Epay order not found")
		return
	}
	status := common.TopUpStatusRefunded
	if req.Action == "chargeback" {
		status = common.TopUpStatusChargeback
	}
	if topUp.Status == status {
		common.ApiSuccess(c, nil)
		return
	}
	if req.Action == "clear_refund_review" {
		if topUp.Status != common.TopUpStatusRefundReview {
			common.ApiErrorT(c, "Order is not awaiting refund review")
			return
		}
		if err := model.ReleaseEpayRefundClaim(req.TradeNo); err != nil {
			common.ApiError(c, err)
			return
		}
		logger.LogInfo(c.Request.Context(), common.LogText("Epay refund review cleared trade_no=%s admin_id=%d reason=%q", req.TradeNo, c.GetInt("id"), strings.TrimSpace(req.Reason)))
		common.ApiSuccess(c, nil)
		return
	}
	if topUp.Status != common.TopUpStatusSuccess && !(topUp.Status == common.TopUpStatusRefundReview && req.Action != "refund") {
		common.ApiErrorT(c, "Only paid orders can be reversed")
		return
	}
	if req.Action == "refund" {
		if err := model.ClaimEpayRefund(req.TradeNo); err != nil {
			common.ApiError(c, err)
			return
		}
		if err := requestEpayFullRefund(topUp); err != nil {
			logger.LogWarn(c.Request.Context(), common.LogText("Epay refund not confirmed trade_no=%s error=%q", req.TradeNo, err.Error()))
			if errors.Is(err, errEpayRefundRejected) || errors.Is(err, errEpayRefundConfiguration) {
				if releaseErr := model.ReleaseEpayRefundClaim(req.TradeNo); releaseErr != nil {
					logger.LogError(c.Request.Context(), common.LogText("Epay refund claim release failed trade_no=%s error=%q", req.TradeNo, releaseErr.Error()))
				}
			}
			common.ApiErrorT(c, "Gateway refund was not confirmed; check the provider order before retrying")
			return
		}
	}
	alreadyDone, err := model.ReverseEpayTopUp(req.TradeNo, status)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Epay reversal database update failed trade_no=%s action=%s error=%q", req.TradeNo, req.Action, err.Error()))
		common.ApiErrorT(c, "Refund may have succeeded; verify provider order and mark it refunded manually")
		return
	}
	logger.LogInfo(c.Request.Context(), common.LogText("Epay reversal recorded trade_no=%s action=%s admin_id=%d already_done=%t reason=%q", req.TradeNo, req.Action, c.GetInt("id"), alreadyDone, strings.TrimSpace(req.Reason)))
	common.ApiSuccess(c, nil)
}
