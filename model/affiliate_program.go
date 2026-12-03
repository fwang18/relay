package model

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service/geoip"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	AffPending   = "pending"
	AffAvailable = "available"
	AffWithdrawn = "withdrawn"
	AffReversed  = "reversed"
)

type AffWithdrawal struct {
	Id          int    `json:"id"`
	UserId      int    `json:"user_id" gorm:"index"`
	AmountCents int64  `json:"amount_cents"`
	Kind        string `json:"kind" gorm:"size:12"`         // payout or convert
	Status      string `json:"status" gorm:"index;size:12"` // pending, paid, rejected
	Method      string `json:"method" gorm:"size:12"`
	Account     string `json:"account" gorm:"size:128"`
	RealName    string `json:"real_name" gorm:"size:80"`
	QrImage     string `json:"qr_image" gorm:"type:text"`
	Reason      string `json:"reason" gorm:"size:300"`
	CreatedAt   int64  `json:"created_at"`
	ReviewedAt  int64  `json:"reviewed_at"`
}

type AffPayoutAccount struct {
	Id       int    `json:"id"`
	UserId   int    `json:"user_id" gorm:"uniqueIndex"`
	Method   string `json:"method" gorm:"size:12"`
	Account  string `json:"account" gorm:"size:128"`
	RealName string `json:"real_name" gorm:"size:80"`
	QrImage  string `json:"qr_image" gorm:"type:text"`
}

type AffWithdrawalAllocation struct {
	Id           int   `json:"id"`
	WithdrawalId int   `json:"withdrawal_id" gorm:"index"`
	RebateId     int   `json:"rebate_id" gorm:"index"`
	AmountCents  int64 `json:"amount_cents"`
}

type AffDownload struct {
	Id        int    `json:"id"`
	Code      string `json:"code" gorm:"size:32"`
	IP        string `json:"-" gorm:"index;size:64"`
	UserAgent string `json:"-" gorm:"size:512"`
	CreatedAt int64  `json:"created_at" gorm:"index"`
}

type AffRegistration struct {
	Id        int    `json:"id"`
	UserId    int    `json:"user_id" gorm:"uniqueIndex"`
	InviterId int    `json:"inviter_id" gorm:"index"`
	Source    string `json:"source" gorm:"size:16"`
	IP        string `json:"-" gorm:"index;size:64"`
	DeviceID  string `json:"-" gorm:"index;size:128"`
	Abnormal  bool   `json:"abnormal" gorm:"index"`
	CreatedAt int64  `json:"created_at" gorm:"index"`
}

type AffRegistrationGate struct {
	ID int `gorm:"primaryKey"`
}

// RecordPaidTopUpCommissions is the single commission entry point for every
// paid top-up provider. Call in the same transaction as the wallet credit.
// It uses paid money (CNY), not the quota credited to the buyer.
func RecordPaidTopUpCommissions(tx *gorm.DB, order *TopUp) error {
	if order == nil || order.TradeNo == "" || order.Status != common.TopUpStatusSuccess {
		return errors.New("paid top-up order required")
	}
	paid := order.PaidMoney
	if paid <= 0 {
		paid = order.Money
	} // Older orders predate PaidMoney.
	base := decimal.NewFromFloat(paid).Mul(decimal.NewFromInt(100)).Round(0).IntPart()
	if base <= 0 || base > 100000000 {
		return errors.New("invalid paid amount")
	}
	var buyer User
	if err := tx.Select("id", "inviter_id").First(&buyer, order.UserId).Error; err != nil {
		return err
	}
	if buyer.InviterId == 0 || buyer.InviterId == buyer.Id {
		return nil
	}
	cycle, err := affAncestorCycle(tx, buyer.InviterId, buyer.Id)
	if err != nil {
		return err
	}
	if cycle {
		return nil
	}
	var direct User
	if err := tx.Select("id", "inviter_id").First(&direct, buyer.InviterId).Error; err != nil {
		return err
	}
	beneficiaries := []struct{ id, level, rate int }{{direct.Id, 1, common.AffDirectRate}}
	if direct.InviterId != 0 && direct.InviterId != direct.Id && direct.InviterId != buyer.Id {
		beneficiaries = append(beneficiaries, struct{ id, level, rate int }{direct.InviterId, 2, common.AffParentRate})
	}
	if common.AffDirectRate < 0 || common.AffParentRate < 0 || common.AffDirectRate+common.AffParentRate > 100 {
		return errors.New("invalid commission rates")
	}
	now := common.GetTimestamp()
	for _, b := range beneficiaries {
		if b.rate == 0 {
			continue
		}
		amount := decimal.NewFromInt(base).Mul(decimal.NewFromInt(int64(b.rate))).Div(decimal.NewFromInt(100)).Round(0).IntPart()
		if amount <= 0 {
			continue
		}
		key := fmt.Sprintf("%s:%d", order.TradeNo, b.level)
		row := AffRebate{InviterId: b.id, InviteeId: buyer.Id, OrderKey: &key, OrderNo: order.TradeNo, Level: b.level, BaseCents: base, Rate: b.rate, AmountCents: amount, Status: AffPending, AvailableAt: now + int64(common.AffCoolingDays)*86400, CreatedAt: now}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "order_key"}}, DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
	}
	return nil
}

// affAncestorCycle rejects any existing invitation loop, including one that
// reaches the person being registered or paying. The limit fails closed for
// corrupt or unreasonably deep chains.
func affAncestorCycle(tx *gorm.DB, firstID, targetID int) (bool, error) {
	seen := map[int]bool{}
	for id := firstID; id != 0; {
		if id == targetID || seen[id] || len(seen) >= 1000 {
			return true, nil
		}
		seen[id] = true
		var user User
		if err := tx.Select("id", "inviter_id").First(&user, id).Error; err != nil {
			return false, err
		}
		id = user.InviterId
	}
	return false, nil
}

func MatureAffCommissions(tx *gorm.DB, now int64) error {
	return tx.Model(&AffRebate{}).Where("status = ? AND available_at <= ?", AffPending, now).Update("status", AffAvailable).Error
}

// ReverseTopUpCommissions is idempotent. The caller must verify the refund or
// chargeback and invoke this in its own order transaction.
func ReverseTopUpCommissions(tx *gorm.DB, orderNo string) error {
	if orderNo == "" {
		return errors.New("order number required")
	}
	return tx.Model(&AffRebate{}).Where("order_no = ? AND status <> ?", orderNo, AffReversed).Update("status", AffReversed).Error
}

func AffAvailableCents(tx *gorm.DB, userID int) (int64, error) {
	var rows []AffRebate
	if err := tx.Select("amount_cents", "used_cents", "status").Where("inviter_id = ? AND order_key IS NOT NULL", userID).Find(&rows).Error; err != nil {
		return 0, err
	}
	var cents int64
	for _, row := range rows {
		switch row.Status {
		case AffAvailable:
			cents += row.AmountCents - row.UsedCents
		case AffReversed:
			cents -= row.UsedCents
		}
	}
	return cents, nil
}

func AffWithdrawalMinimumCents(ip string) int {
	if affiliateIPAllowed("AffWithdrawNoMinimumIPs", ip) {
		return 1
	}
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	return common.AffWithdrawMinimumCents
}

func CreateAffWithdrawal(userID int, amount int64, kind string, account *AffPayoutAccount, ip string) (*AffWithdrawal, error) {
	if amount <= 0 || (kind != "payout" && kind != "convert") {
		return nil, errors.New("invalid amount or kind")
	}
	if kind == "payout" && amount < int64(AffWithdrawalMinimumCents(ip)) {
		return nil, errors.New("below withdrawal minimum")
	}
	if kind == "payout" && account == nil {
		return nil, errors.New("payout account required")
	}
	var withdrawal AffWithdrawal
	err := DB.Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx).Select("id").First(&user, userID).Error; err != nil {
			return err
		}
		if err := MatureAffCommissions(tx, common.GetTimestamp()); err != nil {
			return err
		}
		available, err := AffAvailableCents(tx, userID)
		if err != nil {
			return err
		}
		if amount > available {
			return errors.New("commission balance insufficient")
		}
		withdrawal = AffWithdrawal{UserId: userID, AmountCents: amount, Kind: kind, Status: AffPending, CreatedAt: common.GetTimestamp()}
		if account != nil {
			withdrawal.Method = account.Method
			withdrawal.Account = account.Account
			withdrawal.RealName = account.RealName
			withdrawal.QrImage = account.QrImage
		}
		if kind == "convert" {
			withdrawal.Status = AffWithdrawn
		}
		if err := tx.Create(&withdrawal).Error; err != nil {
			return err
		}
		var rows []AffRebate
		if err := lockForUpdate(tx).Where("inviter_id = ? AND status = ? AND amount_cents > used_cents", userID, AffAvailable).Order("id").Find(&rows).Error; err != nil {
			return err
		}
		remaining := amount
		for _, row := range rows {
			use := min(remaining, row.AmountCents-row.UsedCents)
			if use == 0 {
				continue
			}
			if err := tx.Model(&AffRebate{}).Where("id = ? AND status = ? AND used_cents = ?", row.Id, AffAvailable, row.UsedCents).Update("used_cents", row.UsedCents+use).Error; err != nil {
				return err
			}
			if err := tx.Create(&AffWithdrawalAllocation{WithdrawalId: withdrawal.Id, RebateId: row.Id, AmountCents: use}).Error; err != nil {
				return err
			}
			if kind == "convert" && row.UsedCents+use == row.AmountCents {
				if err := tx.Model(&row).Update("status", AffWithdrawn).Error; err != nil {
					return err
				}
			}
			remaining -= use
			if remaining == 0 {
				break
			}
		}
		if remaining != 0 {
			return errors.New("commission allocation failed")
		}
		if kind == "convert" {
			quota, err := common.WalletQuotaFromDecimalStrict(decimal.NewFromInt(amount).Div(decimal.NewFromInt(100)).Mul(decimal.NewFromFloat(common.QuotaPerUnit)))
			if err != nil {
				return err
			}
			return creditWalletQuota(tx, userID, quota, nil)
		}
		return nil
	})
	return &withdrawal, err
}

func ReviewAffWithdrawal(id int, paid bool, reason string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var row AffWithdrawal
		if err := lockForUpdate(tx).First(&row, id).Error; err != nil {
			return err
		}
		if row.Kind != "payout" || row.Status != AffPending {
			return errors.New("withdrawal is not pending")
		}
		if !paid && strings.TrimSpace(reason) == "" {
			return errors.New("rejection reason required")
		}
		status := AffWithdrawn
		if !paid {
			status = "rejected"
		}
		if err := tx.Model(&row).Updates(map[string]any{"status": status, "reason": reason, "reviewed_at": common.GetTimestamp()}).Error; err != nil {
			return err
		}
		var allocations []AffWithdrawalAllocation
		if err := tx.Where("withdrawal_id = ?", id).Find(&allocations).Error; err != nil {
			return err
		}
		for _, allocation := range allocations {
			var rebate AffRebate
			if err := lockForUpdate(tx).First(&rebate, allocation.RebateId).Error; err != nil {
				return err
			}
			if !paid {
				if err := tx.Model(&rebate).Update("used_cents", rebate.UsedCents-allocation.AmountCents).Error; err != nil {
					return err
				}
			} else if rebate.Status == AffAvailable && rebate.UsedCents == rebate.AmountCents {
				if err := tx.Model(&rebate).Update("status", AffWithdrawn).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func ValidAffPayoutAccount(a *AffPayoutAccount) bool {
	if a == nil || len(a.RealName) < 2 || len(a.RealName) > 80 || len(a.Account) > 128 || len(a.QrImage) > 1400000 {
		return false
	}
	if a.Method == "alipay" {
		return a.Account != "" && a.QrImage == ""
	}
	if a.Method == "wechat" {
		return (a.Account != "" || a.QrImage != "") && (a.QrImage == "" || strings.HasPrefix(a.QrImage, "data:image/png;base64,") || strings.HasPrefix(a.QrImage, "data:image/jpeg;base64,"))
	}
	return false
}

func SaveAffPayoutAccount(a *AffPayoutAccount) error {
	if !ValidAffPayoutAccount(a) {
		return errors.New("invalid payout account")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var old AffPayoutAccount
		err := tx.Where("user_id = ?", a.UserId).First(&old).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tx.Create(a).Error
		}
		if err != nil {
			return err
		}
		a.Id = old.Id
		return tx.Save(a).Error
	})
}

// AffBackfill binds an inviter after registration and tops the sign-up gift up
// to the invited amount. It returns the quota granted, which is zero for
// accounts flagged at registration. Binding only succeeds while the account has
// no inviter, so the gift is paid at most once.
func AffBackfill(userID int, code string) (int, error) {
	inviterID, err := GetUserIdByAffCode(strings.TrimSpace(code))
	if err != nil {
		return 0, errors.New("invalid invitation code")
	}
	granted := 0
	err = DB.Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx).Select("id", "inviter_id", "created_at").First(&user, userID).Error; err != nil {
			return err
		}
		if inviterID == userID || user.InviterId != 0 || user.CreatedAt < common.GetTimestamp()-7*86400 {
			return errors.New("invitation is locked")
		}
		var count int64
		if err := tx.Model(&TopUp{}).Where("user_id = ? AND status = ?", userID, common.TopUpStatusSuccess).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return errors.New("invitation is locked")
		}
		cycle, err := affAncestorCycle(tx, inviterID, userID)
		if err != nil {
			return err
		}
		if cycle {
			return errors.New("invitation cycle")
		}
		result := tx.Model(&User{}).Where("id = ? AND inviter_id = 0", userID).Update("inviter_id", inviterID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errors.New("invitation is locked")
		}
		// Only accounts that passed the registration abuse check get the gift.
		var registration AffRegistration
		found := tx.Where("user_id = ?", userID).Limit(1).Find(&registration)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected == 0 {
			return nil
		}
		if err := tx.Model(&registration).Updates(map[string]any{"inviter_id": inviterID, "source": "backfill"}).Error; err != nil {
			return err
		}
		bonus := common.QuotaForInvitee
		if registration.Abnormal || bonus <= 0 || !operation_setting.IsPaymentComplianceConfirmed() {
			return nil
		}
		if err := common.ValidateWalletQuota(bonus); err != nil {
			return err
		}
		credit := tx.Model(&User{}).Where("id = ? AND quota <= ?", userID, common.MaxWalletQuota-bonus).Update("quota", gorm.Expr("quota + ?", bonus))
		if credit.Error != nil {
			return credit.Error
		}
		if credit.RowsAffected == 1 {
			granted = bonus
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if granted > 0 {
		if err := cacheIncrUserQuota(userID, int64(granted)); err != nil {
			common.SysLog(common.LogText("failed to increase user quota: %s", err.Error()))
		}
		RecordLog(userID, LogTypeSystem, common.NewMessage("Invitation code bonus {{quota}}", map[string]any{"quota": logger.FormatQuota(granted)}))
	}
	return granted, nil
}

// RecordAffDownloadOnce stores a download for IP attribution. Repeated clicks
// from the same address within a minute are kept as one record.
func RecordAffDownloadOnce(code, ip, userAgent string) error {
	if ip == "" {
		return nil
	}
	if len(userAgent) > 512 {
		userAgent = userAgent[:512]
	}
	now := common.GetTimestamp()
	var recent int64
	if err := DB.Model(&AffDownload{}).Where("ip = ? AND code = ? AND created_at >= ?", ip, code, now-60).Count(&recent).Error; err != nil {
		return err
	}
	if recent > 0 {
		return nil
	}
	return DB.Create(&AffDownload{Code: code, IP: ip, UserAgent: userAgent, CreatedAt: now}).Error
}

func FindAffByDownload(ip string, now int64) (string, error) {
	if ip == "" {
		return "", nil
	}
	var codes []string
	err := DB.Model(&AffDownload{}).
		Where("ip = ? AND created_at BETWEEN ? AND ?", ip, now-int64(common.AffDownloadWindowHours)*3600, now).
		Distinct("code").Limit(2).Pluck("code", &codes).Error
	if err != nil || len(codes) != 1 {
		return "", err
	}
	return codes[0], nil
}

func affiliateIPAllowed(optionKey, ip string) bool {
	common.OptionMapRWMutex.RLock()
	exemptIPs := common.OptionMap[optionKey]
	common.OptionMapRWMutex.RUnlock()
	return ip != "" && slices.ContainsFunc(strings.Split(exemptIPs, ","), func(allowed string) bool {
		return strings.TrimSpace(allowed) == ip
	})
}

func AffRegister(user *User, inviterID int, source, ip, deviceID string) (bool, error) {
	now := common.GetTimestamp()
	riskExempt := affiliateIPAllowed("AffRegistrationExemptIPs", ip)
	deviceID = strings.TrimSpace(deviceID)
	if len(deviceID) > 128 {
		deviceID = ""
	}
	abnormal := false
	err := DB.Transaction(func(tx *gorm.DB) error {
		// Serialize the 24-hour count across all application instances.
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&AffRegistrationGate{ID: 1}).Error; err != nil {
			return err
		}
		var gate AffRegistrationGate
		if err := lockForUpdate(tx).First(&gate, 1).Error; err != nil {
			return err
		}
		return withNormalizedEmailLock(tx, user.Email, func(tx *gorm.DB) error {
			if err := user.prepareForInsert(tx); err != nil {
				return err
			}
			user.AffCode = common.GetRandomString(4)
			if user.Setting == "" {
				user.SetSetting(dto.UserSetting{})
			}
			limit := int64(common.AffFreeRegistrationLimit)
			var ipCount, deviceCount int64
			if ip != "" {
				if err := tx.Model(&AffRegistration{}).Where("ip = ? AND created_at >= ?", ip, now-86400).Count(&ipCount).Error; err != nil {
					return err
				}
			}
			if deviceID != "" {
				if err := tx.Model(&AffRegistration{}).Where("device_id = ? AND created_at >= ?", deviceID, now-86400).Count(&deviceCount).Error; err != nil {
					return err
				}
			}
			abnormal = !riskExempt && (ipCount >= limit || deviceCount >= limit)
			if !abnormal {
				user.Quota = common.QuotaForNewUser
				if ipCount == 0 && geoip.IsGuangzhou(ip) {
					user.Quota = int(20 * common.QuotaPerUnit)
				}
			}
			if err := tx.Create(user).Error; err != nil {
				return err
			}
			return tx.Create(&AffRegistration{UserId: user.Id, InviterId: inviterID, Source: source, IP: ip, DeviceID: deviceID, Abnormal: abnormal, CreatedAt: now}).Error
		})
	})
	return abnormal, err
}
