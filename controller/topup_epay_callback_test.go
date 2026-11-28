package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Calcium-Ion/go-epay/epay"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Each callback test uses an isolated database and a made-up merchant identity.
// No payment gateway or live credentials are contacted.
func setupTopUpEpayCallback(t *testing.T) (*gin.Engine, *gorm.DB, url.Values) {
	t.Helper()
	setupEpayCallbackTest(t)
	operation_setting.EpayKey = "fake-callback-key"
	operation_setting.GetPaymentSetting().EpaySignType = operation_setting.EpaySignTypeMD5

	previousLogDB := model.LOG_DB
	previousQuotaPerUnit := common.QuotaPerUnit
	previousDirectRate := common.AffDirectRate
	previousParentRate := common.AffParentRate
	previousRedisEnabled := common.RedisEnabled
	previousBatchUpdateEnabled := common.BatchUpdateEnabled
	t.Cleanup(func() {
		model.LOG_DB = previousLogDB
		common.QuotaPerUnit = previousQuotaPerUnit
		common.AffDirectRate = previousDirectRate
		common.AffParentRate = previousParentRate
		common.RedisEnabled = previousRedisEnabled
		common.BatchUpdateEnabled = previousBatchUpdateEnabled
	})
	common.QuotaPerUnit = 500000
	common.AffDirectRate = 7
	common.AffParentRate = 3
	common.RedisEnabled = false
	common.BatchUpdateEnabled = false

	dsn := fmt.Sprintf("file:epay-callback-%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.TopUp{}, &model.AffRebate{}, &model.Log{}))
	model.DB = db
	model.LOG_DB = db
	require.NoError(t, db.Create(&model.User{Id: 91001, Username: "inviter", AffCode: "epay-inviter", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, db.Create(&model.User{Id: 91002, Username: "buyer", AffCode: "epay-buyer", InviterId: 91001, Status: common.UserStatusEnabled}).Error)
	const tradeNo = "EPAYCALLBACKORDER001"
	require.NoError(t, db.Create(&model.TopUp{
		UserId: 91002, Amount: 20, Money: 20, TradeNo: tradeNo,
		PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay,
		CreateTime: common.GetTimestamp(), Status: common.TopUpStatusPending,
	}).Error)

	params := url.Values{
		"pid": {"epay_id"}, "type": {"alipay"}, "money": {"20.00"},
		"name": {"TUC20"}, "out_trade_no": {tradeNo},
		"trade_status": {epay.StatusTradeSuccess}, "sign_type": {"MD5"},
	}
	params.Set("sign", epay.MD5String("money=20.00&name=TUC20&out_trade_no="+tradeNo+"&pid=epay_id&trade_status="+epay.StatusTradeSuccess+"&type=alipay", operation_setting.EpayKey))
	router := gin.New()
	router.Any("/api/user/epay/notify", EpayNotify)
	return router, db, params
}

func sendTopUpEpayCallback(t *testing.T, router *gin.Engine, params url.Values) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/user/epay/notify", strings.NewReader(params.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestTopUpEpayCallbackValidSignatureCreditsAndRecordsCommission(t *testing.T) {
	router, db, params := setupTopUpEpayCallback(t)
	response := sendTopUpEpayCallback(t, router, params)
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "success", response.Body.String())
	var buyer model.User
	require.NoError(t, db.First(&buyer, 91002).Error)
	require.Equal(t, 20*500000, buyer.Quota)
	var order model.TopUp
	require.NoError(t, db.Where("trade_no = ?", "EPAYCALLBACKORDER001").First(&order).Error)
	require.Equal(t, common.TopUpStatusSuccess, order.Status)
	var rebate model.AffRebate
	require.NoError(t, db.Where("order_no = ? AND level = 1", order.TradeNo).First(&rebate).Error)
	require.Equal(t, int64(140), rebate.AmountCents)
}

func TestTopUpEpayCallbackDuplicateCreditsAndCommissionsOnce(t *testing.T) {
	router, db, params := setupTopUpEpayCallback(t)
	for range 2 {
		response := sendTopUpEpayCallback(t, router, params)
		require.Equal(t, "success", response.Body.String())
	}
	var buyer model.User
	require.NoError(t, db.First(&buyer, 91002).Error)
	require.Equal(t, 20*500000, buyer.Quota)
	var count int64
	require.NoError(t, db.Model(&model.AffRebate{}).Where("order_no = ?", "EPAYCALLBACKORDER001").Count(&count).Error)
	require.Equal(t, int64(1), count)
}

func TestTopUpEpayCallbackInvalidSignatureRejectsWithoutCredit(t *testing.T) {
	router, db, params := setupTopUpEpayCallback(t)
	params.Set("sign", "invalid")
	response := sendTopUpEpayCallback(t, router, params)
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "fail", response.Body.String())
	var buyer model.User
	require.NoError(t, db.First(&buyer, 91002).Error)
	require.Zero(t, buyer.Quota)
	var order model.TopUp
	require.NoError(t, db.Where("trade_no = ?", "EPAYCALLBACKORDER001").First(&order).Error)
	require.Equal(t, common.TopUpStatusPending, order.Status)
	var count int64
	require.NoError(t, db.Model(&model.AffRebate{}).Count(&count).Error)
	require.Zero(t, count)
}

func TestTopUpEpayCallbackSignedWrongAmountRejectsWithoutCredit(t *testing.T) {
	for _, money := range []string{"1.00", "21.00"} {
		t.Run(money, func(t *testing.T) {
			router, db, params := setupTopUpEpayCallback(t)
			params.Set("money", money)
			params.Set("sign", epay.MD5String("money="+money+"&name=TUC20&out_trade_no=EPAYCALLBACKORDER001&pid=epay_id&trade_status="+epay.StatusTradeSuccess+"&type=alipay", operation_setting.EpayKey))
			response := sendTopUpEpayCallback(t, router, params)
			require.Equal(t, "fail", response.Body.String())
			var buyer model.User
			require.NoError(t, db.First(&buyer, 91002).Error)
			require.Zero(t, buyer.Quota)
			var order model.TopUp
			require.NoError(t, db.Where("trade_no = ?", "EPAYCALLBACKORDER001").First(&order).Error)
			require.Equal(t, common.TopUpStatusPending, order.Status)
			var count int64
			require.NoError(t, db.Model(&model.AffRebate{}).Count(&count).Error)
			require.Zero(t, count)
		})
	}
}

func postAdminEpayReversal(t *testing.T, router *gin.Engine, action, reason string) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"trade_no": "EPAYCALLBACKORDER001", "action": action,
		"reason": reason, "confirmed": true,
	})
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/user/topup/reverse", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	var response map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	return response
}

func TestAdminEpayRefundCallsGatewayAndReversesOnce(t *testing.T) {
	router, db, params := setupTopUpEpayCallback(t)
	require.Equal(t, "success", sendTopUpEpayCallback(t, router, params).Body.String())
	var calls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/api.php" || r.URL.Query().Get("act") != "refund" ||
			r.FormValue("pid") != "epay_id" || r.FormValue("key") != "fake-callback-key" ||
			r.FormValue("out_trade_no") != "EPAYCALLBACKORDER001" || r.FormValue("money") != "20.00" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer gateway.Close()
	operation_setting.PayAddress = gateway.URL
	router.POST("/api/user/topup/reverse", AdminReverseEpayTopUp)
	for range 2 {
		require.Equal(t, true, postAdminEpayReversal(t, router, "refund", "")["success"])
	}
	require.Equal(t, int32(1), calls.Load())
	var order model.TopUp
	require.NoError(t, db.Where("trade_no = ?", "EPAYCALLBACKORDER001").First(&order).Error)
	require.Equal(t, common.TopUpStatusRefunded, order.Status)
	var buyer model.User
	require.NoError(t, db.First(&buyer, 91002).Error)
	require.Zero(t, buyer.Quota)
	var rebate model.AffRebate
	require.NoError(t, db.Where("order_no = ?", order.TradeNo).First(&rebate).Error)
	require.Equal(t, model.AffReversed, rebate.Status)
}

func TestAdminEpayRefundFailureDoesNotReverse(t *testing.T) {
	router, db, params := setupTopUpEpayCallback(t)
	require.Equal(t, "success", sendTopUpEpayCallback(t, router, params).Body.String())
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":1,"msg":"not enabled"}`))
	}))
	defer gateway.Close()
	operation_setting.PayAddress = gateway.URL
	router.POST("/api/user/topup/reverse", AdminReverseEpayTopUp)
	require.NotEqual(t, true, postAdminEpayReversal(t, router, "refund", "")["success"])
	var order model.TopUp
	require.NoError(t, db.Where("trade_no = ?", "EPAYCALLBACKORDER001").First(&order).Error)
	require.Equal(t, common.TopUpStatusSuccess, order.Status)
	var buyer model.User
	require.NoError(t, db.First(&buyer, 91002).Error)
	require.Equal(t, 20*500000, buyer.Quota)
	var rebate model.AffRebate
	require.NoError(t, db.Where("order_no = ?", order.TradeNo).First(&rebate).Error)
	require.NotEqual(t, model.AffReversed, rebate.Status)
}

func TestAdminEpayChargebackMarkReversesWithoutGateway(t *testing.T) {
	router, db, params := setupTopUpEpayCallback(t)
	require.Equal(t, "success", sendTopUpEpayCallback(t, router, params).Body.String())
	router.POST("/api/user/topup/reverse", AdminReverseEpayTopUp)
	require.Equal(t, true, postAdminEpayReversal(t, router, "chargeback", "provider dispute confirmed")["success"])
	var order model.TopUp
	require.NoError(t, db.Where("trade_no = ?", "EPAYCALLBACKORDER001").First(&order).Error)
	require.Equal(t, common.TopUpStatusChargeback, order.Status)
	var rebate model.AffRebate
	require.NoError(t, db.Where("order_no = ?", order.TradeNo).First(&rebate).Error)
	require.Equal(t, model.AffReversed, rebate.Status)
}

func TestAdminEpayUncertainRefundRequiresReconciliation(t *testing.T) {
	router, db, params := setupTopUpEpayCallback(t)
	require.Equal(t, "success", sendTopUpEpayCallback(t, router, params).Body.String())
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"msg":"missing status"}`))
	}))
	defer gateway.Close()
	operation_setting.PayAddress = gateway.URL
	router.POST("/api/user/topup/reverse", AdminReverseEpayTopUp)
	require.NotEqual(t, true, postAdminEpayReversal(t, router, "refund", "")["success"])
	var order model.TopUp
	require.NoError(t, db.Where("trade_no = ?", "EPAYCALLBACKORDER001").First(&order).Error)
	require.Equal(t, common.TopUpStatusRefundReview, order.Status)
	require.NotEqual(t, true, postAdminEpayReversal(t, router, "refund", "")["success"])
	// The operator has verified the refund in the provider dashboard.
	require.Equal(t, true, postAdminEpayReversal(t, router, "mark_refunded", "provider refund confirmed")["success"])
	require.NoError(t, db.Where("trade_no = ?", "EPAYCALLBACKORDER001").First(&order).Error)
	require.Equal(t, common.TopUpStatusRefunded, order.Status)
	var rebate model.AffRebate
	require.NoError(t, db.Where("order_no = ?", order.TradeNo).First(&rebate).Error)
	require.Equal(t, model.AffReversed, rebate.Status)
}
