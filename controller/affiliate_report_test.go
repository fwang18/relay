package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestAffiliateReportRangeTreeAndCSV(t *testing.T) {
	oldDB := model.DB
	t.Cleanup(func() { model.DB = oldDB })
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.TopUp{}, &model.AffRebate{}, &model.AffWithdrawal{}))
	model.DB = db
	for _, u := range []model.User{
		{Id: 101, Username: "a", AffCode: "a", Status: common.UserStatusEnabled},
		{Id: 102, Username: "=evil", AffCode: "b", InviterId: 101, Status: common.UserStatusEnabled},
		{Id: 103, Username: "c", AffCode: "c", InviterId: 102, Status: common.UserStatusEnabled},
		{Id: 104, Username: "d", AffCode: "d", InviterId: 101, Status: common.UserStatusEnabled},
	} {
		require.NoError(t, db.Create(&u).Error)
	}
	for _, order := range []model.TopUp{
		{UserId: 103, TradeNo: "ORD-C", Money: 100, PaidMoney: 100, CompleteTime: 1000, Status: common.TopUpStatusSuccess},
		{UserId: 104, TradeNo: "ORD-D", Money: 50, PaidMoney: 50, CompleteTime: 2000, Status: common.TopUpStatusRefunded},
	} {
		require.NoError(t, db.Create(&order).Error)
	}
	for _, rebate := range []model.AffRebate{
		{InviterId: 102, InviteeId: 103, OrderKey: ptrReportKey("ORD-C:1"), OrderNo: "ORD-C", Level: 1, BaseCents: 10000, Rate: 7, AmountCents: 700, Status: model.AffPending, AvailableAt: 9999999999, CreatedAt: 1000},
		{InviterId: 101, InviteeId: 103, OrderKey: ptrReportKey("ORD-C:2"), OrderNo: "ORD-C", Level: 2, BaseCents: 10000, Rate: 3, AmountCents: 300, UsedCents: 200, Status: model.AffAvailable, CreatedAt: 1000},
		{InviterId: 101, InviteeId: 104, OrderKey: ptrReportKey("ORD-D:1"), OrderNo: "ORD-D", Level: 1, BaseCents: 5000, Rate: 28, AmountCents: 1400, UsedCents: 400, Status: model.AffReversed, CreatedAt: 2000},
	} {
		require.NoError(t, db.Create(&rebate).Error)
	}
	require.NoError(t, db.Create(&model.AffWithdrawal{UserId: 102, Kind: "payout", Status: model.AffPending, AmountCents: 300, CreatedAt: 3000}).Error)
	require.NoError(t, db.Create(&model.AffWithdrawal{UserId: 101, Kind: "payout", Status: model.AffWithdrawn, AmountCents: 200, CreatedAt: 3000}).Error)

	report, err := loadAffReport(0, 4000, 101)
	require.NoError(t, err)
	require.Len(t, report.Details, 3)
	require.Len(t, report.Tree, 3)
	byID := map[int]affReportPerson{}
	for _, row := range report.Summary {
		byID[row.ID] = row
	}
	assert.Equal(t, 2, byID[101].DirectCount)
	assert.Equal(t, int64(10000), byID[101].TopupCents)
	assert.Equal(t, int64(-300), byID[101].AvailableCents)
	assert.Equal(t, int64(200), byID[101].WithdrawnCents)
	assert.Equal(t, int64(1400), byID[101].ReversedCents)
	assert.Equal(t, int64(700), byID[102].PendingCents)
	assert.Equal(t, int64(300), byID[102].PendingWithdrawalCents)
	assert.Equal(t, int64(300), report.Tree[2].ContributionCents)
	assert.Equal(t, int64(10000), report.Tree[2].OwnPaidCents)

	short, err := loadAffReport(1500, 4000, 101)
	require.NoError(t, err)
	require.Len(t, short.Details, 1)
	assert.Equal(t, "ORD-D", short.Details[0].OrderNo)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/report", GetAdminAffReport)
	router.GET("/report.csv", GetAdminAffReportCSV)
	bad := httptest.NewRecorder()
	router.ServeHTTP(bad, httptest.NewRequest(http.MethodGet, "/report?start=4000&end=1", nil))
	assert.Contains(t, bad.Body.String(), "Invalid parameters")
	csvResponse := httptest.NewRecorder()
	router.ServeHTTP(csvResponse, httptest.NewRequest(http.MethodGet, "/report.csv?start=0&end=4000&promoter_id=101", nil))
	require.Equal(t, http.StatusOK, csvResponse.Code)
	assert.True(t, strings.HasPrefix(csvResponse.Body.String(), "\ufeff"))
	assert.Contains(t, csvResponse.Header().Get("Content-Disposition"), "filename*=")
	assert.Contains(t, csvResponse.Body.String(), "'=evil")
	assert.Contains(t, csvResponse.Body.String(), "ORD-C")
}

func ptrReportKey(s string) *string { return &s }
