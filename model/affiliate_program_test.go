package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func affiliateTestUser(t *testing.T, id, inviter int) *User {
	t.Helper()
	u := &User{Id: id, Username: fmt.Sprintf("affiliate_%d", id), AffCode: fmt.Sprintf("AF%d", id), Status: common.UserStatusEnabled, InviterId: inviter}
	require.NoError(t, DB.Create(u).Error)
	return u
}

func affiliateTestOrder(t *testing.T, buyer int, trade string, paid float64) *TopUp {
	t.Helper()
	o := &TopUp{UserId: buyer, TradeNo: trade, Money: paid, Status: common.TopUpStatusSuccess}
	require.NoError(t, DB.Create(o).Error)
	return o
}

func TestAffiliateTwoLevelsAndOneLevel(t *testing.T) {
	truncateTables(t)
	oldDirect, oldParent := common.AffDirectRate, common.AffParentRate
	common.AffDirectRate, common.AffParentRate = 7, 3
	t.Cleanup(func() { common.AffDirectRate, common.AffParentRate = oldDirect, oldParent })
	a := affiliateTestUser(t, 8101, 0)
	b := affiliateTestUser(t, 8102, a.Id)
	c := affiliateTestUser(t, 8103, b.Id)
	d := affiliateTestUser(t, 8104, 0)
	e := affiliateTestUser(t, 8105, d.Id)
	require.NoError(t, RecordPaidTopUpCommissions(DB, affiliateTestOrder(t, c.Id, "aff-two", 100)))
	require.NoError(t, RecordPaidTopUpCommissions(DB, &TopUp{UserId: c.Id, TradeNo: "aff-two", Money: 100, Status: common.TopUpStatusSuccess}))
	require.NoError(t, RecordPaidTopUpCommissions(DB, affiliateTestOrder(t, e.Id, "aff-one", 100)))
	var rows []AffRebate
	require.NoError(t, DB.Order("order_no, level").Find(&rows).Error)
	require.Len(t, rows, 3)
	assert.Equal(t, []int{1, 1, 2}, []int{rows[0].Level, rows[1].Level, rows[2].Level})
	assert.Equal(t, []int64{700, 700, 300}, []int64{rows[0].AmountCents, rows[1].AmountCents, rows[2].AmountCents})
	assert.Equal(t, int64(10000), rows[2].BaseCents)
	assert.Equal(t, a.Id, rows[2].InviterId)
}

func TestAffiliateRefundAndCoolingPeriod(t *testing.T) {
	truncateTables(t)
	a := affiliateTestUser(t, 8201, 0)
	b := affiliateTestUser(t, 8202, a.Id)
	o := affiliateTestOrder(t, b.Id, "aff-refund", 100)
	require.NoError(t, RecordPaidTopUpCommissions(DB, o))
	var row AffRebate
	require.NoError(t, DB.Where("order_no = ?", o.TradeNo).First(&row).Error)
	assert.Equal(t, AffPending, row.Status)
	require.NoError(t, MatureAffCommissions(DB, row.AvailableAt-1))
	require.NoError(t, DB.First(&row, row.Id).Error)
	assert.Equal(t, AffPending, row.Status)
	require.NoError(t, MatureAffCommissions(DB, row.AvailableAt))
	require.NoError(t, DB.First(&row, row.Id).Error)
	assert.Equal(t, AffAvailable, row.Status)
	require.NoError(t, ReverseTopUpCommissions(DB, o.TradeNo))
	require.NoError(t, ReverseTopUpCommissions(DB, o.TradeNo))
	require.NoError(t, DB.First(&row, row.Id).Error)
	assert.Equal(t, AffReversed, row.Status)
	available, err := AffAvailableCents(DB, a.Id)
	require.NoError(t, err)
	assert.Zero(t, available)
	converted := affiliateTestOrder(t, b.Id, "aff-refund-after-convert", 100)
	require.NoError(t, RecordPaidTopUpCommissions(DB, converted))
	require.NoError(t, MatureAffCommissions(DB, common.GetTimestamp()+int64(common.AffCoolingDays)*86400))
	_, err = CreateAffWithdrawal(a.Id, 700, "convert", nil, "")
	require.NoError(t, err)
	require.NoError(t, ReverseTopUpCommissions(DB, converted.TradeNo))
	available, err = AffAvailableCents(DB, a.Id)
	require.NoError(t, err)
	assert.Equal(t, int64(-700), available)
}

func TestAffiliateSelfAndCyclePayNothing(t *testing.T) {
	truncateTables(t)
	self := affiliateTestUser(t, 8301, 8301)
	require.NoError(t, RecordPaidTopUpCommissions(DB, affiliateTestOrder(t, self.Id, "aff-self", 100)))
	a := affiliateTestUser(t, 8302, 8303)
	b := affiliateTestUser(t, 8303, a.Id)
	require.NoError(t, RecordPaidTopUpCommissions(DB, affiliateTestOrder(t, b.Id, "aff-cycle", 100)))
	x := affiliateTestUser(t, 8304, 8306)
	y := affiliateTestUser(t, 8305, x.Id)
	z := affiliateTestUser(t, 8306, y.Id)
	require.NoError(t, RecordPaidTopUpCommissions(DB, affiliateTestOrder(t, z.Id, "aff-three-cycle", 100)))
	var count int64
	require.NoError(t, DB.Model(&AffRebate{}).Count(&count).Error)
	assert.Zero(t, count)
}

func TestAffiliateWithdrawalMinimumAndReview(t *testing.T) {
	truncateTables(t)
	oldMin := common.AffWithdrawMinimumCents
	common.AffWithdrawMinimumCents = 5000
	t.Cleanup(func() { common.AffWithdrawMinimumCents = oldMin })
	u := affiliateTestUser(t, 8401, 0)
	key := "manual-test:1"
	require.NoError(t, DB.Create(&AffRebate{InviterId: u.Id, InviteeId: 8402, OrderKey: &key, OrderNo: "manual-test", Level: 1, BaseCents: 100000, Rate: 7, AmountCents: 7000, Status: AffAvailable}).Error)
	account := &AffPayoutAccount{UserId: u.Id, Method: "alipay", Account: "person@example.com", RealName: "张三"}
	_, err := CreateAffWithdrawal(u.Id, 4999, "payout", account, "")
	require.Error(t, err)
	w, err := CreateAffWithdrawal(u.Id, 5000, "payout", account, "")
	require.NoError(t, err)
	assert.Equal(t, AffPending, w.Status)
	available, err := AffAvailableCents(DB, u.Id)
	require.NoError(t, err)
	assert.Equal(t, int64(2000), available)
	require.NoError(t, ReviewAffWithdrawal(w.Id, false, "资料不清晰"))
	available, err = AffAvailableCents(DB, u.Id)
	require.NoError(t, err)
	assert.Equal(t, int64(7000), available)
	w, err = CreateAffWithdrawal(u.Id, 5000, "payout", account, "")
	require.NoError(t, err)
	require.NoError(t, ReviewAffWithdrawal(w.Id, true, ""))
	require.Error(t, ReviewAffWithdrawal(w.Id, true, ""))
	assert.False(t, ValidAffPayoutAccount(&AffPayoutAccount{Method: "wechat", Account: "wechat-id", RealName: "张三", QrImage: "data:text/html;base64,PHNjcmlwdD4="}))
	assert.False(t, ValidAffPayoutAccount(&AffPayoutAccount{Method: "wechat", Account: "wechat-id", RealName: "张三", QrImage: "data:image/png;base64," + strings.Repeat("A", 1400000)}))
}

func TestAffiliateWithdrawalMinimumIsScopedToIP(t *testing.T) {
	truncateTables(t)
	oldOptions, oldMinimum := common.OptionMap, common.AffWithdrawMinimumCents
	common.OptionMap = map[string]string{"AffWithdrawNoMinimumIPs": "203.0.113.8"}
	common.AffWithdrawMinimumCents = 5000
	t.Cleanup(func() {
		common.OptionMap, common.AffWithdrawMinimumCents = oldOptions, oldMinimum
	})
	user := affiliateTestUser(t, 8411, 0)
	key := "withdraw-ip-test:1"
	require.NoError(t, DB.Create(&AffRebate{InviterId: user.Id, OrderKey: &key, AmountCents: 500, Status: AffAvailable}).Error)
	account := &AffPayoutAccount{Method: "alipay", Account: "person@example.com", RealName: "张三"}

	assert.Equal(t, 1, AffWithdrawalMinimumCents("203.0.113.8"))
	assert.Equal(t, 5000, AffWithdrawalMinimumCents("203.0.113.81"))
	assert.Equal(t, 5000, AffWithdrawalMinimumCents(""))
	_, err := CreateAffWithdrawal(user.Id, 1, "payout", account, "203.0.113.81")
	require.ErrorContains(t, err, "below withdrawal minimum")
	_, err = CreateAffWithdrawal(user.Id, 501, "payout", account, "203.0.113.8")
	require.ErrorContains(t, err, "commission balance insufficient")
	withdrawal, err := CreateAffWithdrawal(user.Id, 1, "payout", account, "203.0.113.8")
	require.NoError(t, err)
	assert.EqualValues(t, 1, withdrawal.AmountCents)
	assert.Equal(t, AffPending, withdrawal.Status)
}

func TestAffiliateWithdrawalNotificationRetriesAndDeduplicates(t *testing.T) {
	truncateTables(t)
	require.NoError(t, DB.AutoMigrate(&Option{}))
	const state = "AffWithdrawalFeishuNotifiedIDs"
	require.NoError(t, DB.Where(Option{Key: state}).Delete(&Option{}).Error)
	t.Cleanup(func() { require.NoError(t, DB.Where(Option{Key: state}).Delete(&Option{}).Error) })
	payout := &AffWithdrawal{Kind: "payout", Status: AffPending, AmountCents: 557}
	require.NoError(t, DB.Create(payout).Error)
	require.NoError(t, DB.Create(&AffWithdrawal{Kind: "convert", Status: AffPending, AmountCents: 100}).Error)
	require.NoError(t, DB.Create(&AffWithdrawal{Kind: "payout", Status: AffWithdrawn, AmountCents: 200}).Error)

	_, err := NotifyPendingAffWithdrawals(context.Background(), func(rows []AffWithdrawalNotice) error {
		require.Len(t, rows, 1)
		assert.Equal(t, payout.Id, rows[0].ID)
		assert.EqualValues(t, 557, rows[0].AmountCents)
		return errors.New("webhook temporarily unavailable")
	})
	require.ErrorContains(t, err, "webhook temporarily unavailable")

	calls := 0
	deliver := func(rows []AffWithdrawalNotice) error {
		calls++
		require.Len(t, rows, 1)
		assert.Equal(t, payout.Id, rows[0].ID)
		return nil
	}
	sent, err := NotifyPendingAffWithdrawals(context.Background(), deliver)
	require.NoError(t, err)
	assert.Equal(t, 1, sent)
	sent, err = NotifyPendingAffWithdrawals(context.Background(), deliver)
	require.NoError(t, err)
	assert.Zero(t, sent)
	assert.Equal(t, 1, calls)
}

func TestAffiliateDownloadAttributionWindow(t *testing.T) {
	truncateTables(t)
	now := common.GetTimestamp()
	old := common.AffDownloadWindowHours
	common.AffDownloadWindowHours = 72
	t.Cleanup(func() { common.AffDownloadWindowHours = old })
	require.NoError(t, DB.Create(&AffDownload{Code: "OLD", IP: "203.0.113.10", CreatedAt: now - 72*3600 - 1}).Error)
	require.NoError(t, DB.Create(&AffDownload{Code: "NEW", IP: "203.0.113.11", CreatedAt: now - 10}).Error)
	code, err := FindAffByDownload("203.0.113.11", now)
	require.NoError(t, err)
	assert.Equal(t, "NEW", code)
	code, err = FindAffByDownload("203.0.113.10", now)
	require.NoError(t, err)
	assert.Empty(t, code)
}

func TestAffiliateDownloadAttributionRequiresOneDistinctCode(t *testing.T) {
	truncateTables(t)
	now := common.GetTimestamp()
	old := common.AffDownloadWindowHours
	common.AffDownloadWindowHours = 72
	t.Cleanup(func() { common.AffDownloadWindowHours = old })
	const ip = "203.0.113.12"
	rows := []AffDownload{
		{Code: "FIRST", IP: ip, CreatedAt: now - 72*3600},
		{Code: "FIRST", IP: ip, CreatedAt: now - 60},
		{Code: "EXPIRED", IP: ip, CreatedAt: now - 72*3600 - 1},
		{Code: "FUTURE", IP: ip, CreatedAt: now + 1},
		{Code: "OTHER", IP: "203.0.113.13", CreatedAt: now - 60},
	}
	require.NoError(t, DB.Create(&rows).Error)
	code, err := FindAffByDownload(ip, now)
	require.NoError(t, err)
	assert.Equal(t, "FIRST", code)

	require.NoError(t, DB.Create(&AffDownload{Code: "SECOND", IP: ip, CreatedAt: now - 1}).Error)
	code, err = FindAffByDownload(ip, now)
	require.NoError(t, err)
	assert.Empty(t, code)
}

func TestAffiliateBackfillLocksAfterFirstUseAndPayment(t *testing.T) {
	truncateTables(t)
	a := affiliateTestUser(t, 8501, 0)
	b := affiliateTestUser(t, 8502, 0)
	_, err := AffBackfill(b.Id, a.AffCode)
	require.NoError(t, err)
	_, err = AffBackfill(b.Id, a.AffCode)
	require.Error(t, err)
	var got User
	require.NoError(t, DB.First(&got, b.Id).Error)
	assert.Equal(t, a.Id, got.InviterId)
	c := affiliateTestUser(t, 8503, 0)
	affiliateTestOrder(t, c.Id, "aff-paid-lock", 10)
	_, err = AffBackfill(c.Id, a.AffCode)
	require.Error(t, err)
	x := affiliateTestUser(t, 8504, 0)
	y := affiliateTestUser(t, 8505, x.Id)
	z := affiliateTestUser(t, 8506, y.Id)
	_, err = AffBackfill(x.Id, z.AffCode)
	require.Error(t, err)
}

func TestAffiliateRegistrationStopsFreeQuotaAfterIPOrDeviceLimit(t *testing.T) {
	truncateTables(t)
	oldBonus, oldLimit := common.QuotaForNewUser, common.AffFreeRegistrationLimit
	common.QuotaForNewUser, common.AffFreeRegistrationLimit = 1500000, 3
	t.Cleanup(func() { common.QuotaForNewUser, common.AffFreeRegistrationLimit = oldBonus, oldLimit })
	for i := range 4 {
		u := &User{Username: fmt.Sprintf("risk_ip_%d", i), Password: "password123", Status: common.UserStatusEnabled}
		abnormal, err := AffRegister(u, 0, "", "203.0.113.13", fmt.Sprintf("device-%d", i))
		require.NoError(t, err)
		assert.Equal(t, i >= 3, abnormal)
		if i < 3 {
			assert.Equal(t, 1500000, u.Quota)
		} else {
			assert.Zero(t, u.Quota)
		}
	}
	for i := range 4 {
		u := &User{Username: fmt.Sprintf("risk_device_%d", i), Password: "password123", Status: common.UserStatusEnabled}
		abnormal, err := AffRegister(u, 0, "", fmt.Sprintf("203.0.113.%d", 20+i), "shared-device")
		require.NoError(t, err)
		assert.Equal(t, i >= 3, abnormal)
		if i < 3 {
			assert.Equal(t, 1500000, u.Quota)
		} else {
			assert.Zero(t, u.Quota)
		}
	}
	var abnormal int64
	require.NoError(t, DB.Model(&AffRegistration{}).Where("abnormal = ?", true).Count(&abnormal).Error)
	assert.EqualValues(t, 2, abnormal)
}

func TestAffiliateGuangzhouSignupBonusOncePerIP(t *testing.T) {
	truncateTables(t)
	oldBonus, oldLimit := common.QuotaForNewUser, common.AffFreeRegistrationLimit
	common.QuotaForNewUser, common.AffFreeRegistrationLimit = 1000000, 3
	t.Cleanup(func() { common.QuotaForNewUser, common.AffFreeRegistrationLimit = oldBonus, oldLimit })
	for i, tc := range []struct {
		ip   string
		want int
	}{
		{"1.0.8.1", 10000000}, // Guangzhou in the bundled xdb.
		{"1.0.8.1", 1000000},  // The next signup keeps the ordinary bonus.
		{"8.8.8.8", 1000000},
		{"", 1000000},
	} {
		u := &User{Username: fmt.Sprintf("city_bonus_%d", i), Password: "password123", Status: common.UserStatusEnabled}
		abnormal, err := AffRegister(u, 0, "", tc.ip, fmt.Sprintf("city-device-%d", i))
		require.NoError(t, err)
		assert.False(t, abnormal)
		assert.Equal(t, tc.want, u.Quota)
	}
}

func TestAffiliateAbnormalRegistrationSkipsAllSignupRewards(t *testing.T) {
	truncateTables(t)
	oldNew, oldInvitee, oldInviter, oldLimit := common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter, common.AffFreeRegistrationLimit
	settings := operation_setting.GetPaymentSetting()
	oldConfirmed, oldVersion := settings.ComplianceConfirmed, settings.ComplianceTermsVersion
	common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter, common.AffFreeRegistrationLimit = 30000, 20000, 10000, 3
	settings.ComplianceConfirmed, settings.ComplianceTermsVersion = true, operation_setting.CurrentComplianceTermsVersion
	t.Cleanup(func() {
		common.QuotaForNewUser, common.QuotaForInvitee, common.QuotaForInviter, common.AffFreeRegistrationLimit = oldNew, oldInvitee, oldInviter, oldLimit
		settings.ComplianceConfirmed, settings.ComplianceTermsVersion = oldConfirmed, oldVersion
	})
	inviter := affiliateTestUser(t, 8601, 0)
	for i := range 4 {
		u := &User{Username: fmt.Sprintf("reward_risk_%d", i), Password: "password123", InviterId: inviter.Id, Status: common.UserStatusEnabled}
		abnormal, err := AffRegister(u, inviter.Id, "link", "203.0.113.77", fmt.Sprintf("unique-%d", i))
		require.NoError(t, err)
		if i == 3 {
			require.True(t, abnormal)
			u.FinishInsert(inviter.Id, abnormal)
			var stored User
			require.NoError(t, DB.First(&stored, u.Id).Error)
			assert.Zero(t, stored.Quota)
		}
	}
	var storedInviter User
	require.NoError(t, DB.First(&storedInviter, inviter.Id).Error)
	assert.Zero(t, storedInviter.AffQuota)
}

func TestAffiliateRegistrationRiskExemptionMatchesExactIP(t *testing.T) {
	truncateTables(t)
	oldOptions := common.OptionMap
	oldBonus, oldLimit := common.QuotaForNewUser, common.AffFreeRegistrationLimit
	common.OptionMap = map[string]string{"AffRegistrationExemptIPs": "203.0.113.8"}
	common.QuotaForNewUser, common.AffFreeRegistrationLimit = 1000000, 1
	t.Cleanup(func() {
		common.OptionMap = oldOptions
		common.QuotaForNewUser, common.AffFreeRegistrationLimit = oldBonus, oldLimit
	})

	inviter := affiliateTestUser(t, 8650, 0)
	register := func(name, ip string, wantAbnormal bool) {
		t.Helper()
		user := &User{Username: name, Password: "password123", Status: common.UserStatusEnabled}
		abnormal, err := AffRegister(user, inviter.Id, "download", ip, "shared-device")
		require.NoError(t, err)
		assert.Equal(t, wantAbnormal, abnormal)
		if wantAbnormal {
			assert.Zero(t, user.Quota)
		} else {
			assert.Equal(t, common.QuotaForNewUser, user.Quota)
		}
		var registration AffRegistration
		require.NoError(t, DB.Where("user_id = ?", user.Id).First(&registration).Error)
		assert.Equal(t, wantAbnormal, registration.Abnormal)
		assert.Equal(t, "download", registration.Source)
		assert.Equal(t, inviter.Id, registration.InviterId)
	}

	register("risk_ip_first", "203.0.113.8", false)
	register("risk_ip_repeat", "203.0.113.8", false)
	register("risk_nearby_ip", "203.0.113.81", true)
	register("risk_missing_ip", "", true)
}

func TestAffiliateInviteGiftAtRegistrationAndBackfill(t *testing.T) {
	truncateTables(t)
	oldNew, oldInvitee, oldLimit := common.QuotaForNewUser, common.QuotaForInvitee, common.AffFreeRegistrationLimit
	common.QuotaForNewUser, common.QuotaForInvitee, common.AffFreeRegistrationLimit = 1000000, 1500000, 3
	t.Cleanup(func() {
		common.QuotaForNewUser, common.QuotaForInvitee, common.AffFreeRegistrationLimit = oldNew, oldInvitee, oldLimit
	})
	payment := operation_setting.GetPaymentSetting()
	oldPayment := *payment
	payment.ComplianceConfirmed = true
	payment.ComplianceTermsVersion = operation_setting.CurrentComplianceTermsVersion
	t.Cleanup(func() { *payment = oldPayment })
	inviter := affiliateTestUser(t, 8601, 0)
	register := func(name string, inviterID int, ip string) (*User, bool) {
		u := &User{Username: name, Password: "password123", Status: common.UserStatusEnabled, InviterId: inviterID}
		abnormal, err := AffRegister(u, inviterID, "", ip, name)
		require.NoError(t, err)
		u.FinishInsert(inviterID, abnormal)
		return u, abnormal
	}
	quota := func(id int) int {
		var u User
		require.NoError(t, DB.Select("quota").First(&u, id).Error)
		return u.Quota
	}

	invited, _ := register("gift_with_code", inviter.Id, "203.0.113.21")
	assert.Equal(t, 2500000, quota(invited.Id))

	plain, _ := register("gift_no_code", 0, "203.0.113.22")
	assert.Equal(t, 1000000, quota(plain.Id))
	granted, err := AffBackfill(plain.Id, inviter.AffCode)
	require.NoError(t, err)
	assert.Equal(t, 1500000, granted)
	assert.Equal(t, 2500000, quota(plain.Id))
	_, err = AffBackfill(plain.Id, inviter.AffCode)
	require.Error(t, err)
	assert.Equal(t, 2500000, quota(plain.Id))

	expired, _ := register("gift_expired", 0, "203.0.113.23")
	require.NoError(t, DB.Model(&User{}).Where("id = ?", expired.Id).Update("created_at", common.GetTimestamp()-8*86400).Error)
	_, err = AffBackfill(expired.Id, inviter.AffCode)
	require.Error(t, err)
	assert.Equal(t, 1000000, quota(expired.Id))

	paid, _ := register("gift_paid", 0, "203.0.113.24")
	affiliateTestOrder(t, paid.Id, "gift-paid-first", 10)
	_, err = AffBackfill(paid.Id, inviter.AffCode)
	require.Error(t, err)
	assert.Equal(t, 1000000, quota(paid.Id))

	self, _ := register("gift_self", 0, "203.0.113.25")
	var selfRow User
	require.NoError(t, DB.First(&selfRow, self.Id).Error)
	_, err = AffBackfill(self.Id, selfRow.AffCode)
	require.Error(t, err)
	assert.Equal(t, 1000000, quota(self.Id))

	var flagged *User
	for i := range 4 {
		flagged, _ = register(fmt.Sprintf("gift_flood_%d", i), 0, "203.0.113.26")
	}
	granted, err = AffBackfill(flagged.Id, inviter.AffCode)
	require.NoError(t, err)
	assert.Zero(t, granted)
	assert.Zero(t, quota(flagged.Id))
}

func TestAffiliateDownloadRecordedOncePerMinute(t *testing.T) {
	truncateTables(t)
	require.NoError(t, RecordAffDownloadOnce("AB12", "203.0.113.31", "ua"))
	require.NoError(t, RecordAffDownloadOnce("AB12", "203.0.113.31", "ua"))
	require.NoError(t, RecordAffDownloadOnce("CD34", "203.0.113.31", "ua"))
	require.NoError(t, RecordAffDownloadOnce("AB12", "", "ua"))
	var count int64
	require.NoError(t, DB.Model(&AffDownload{}).Count(&count).Error)
	assert.Equal(t, int64(2), count)
}
