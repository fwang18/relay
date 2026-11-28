package controller

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

type affReportPerson struct {
	ID                     int    `json:"id"`
	Account                string `json:"account"`
	ParentID               int    `json:"parent_id"`
	Parent                 string `json:"parent"`
	DirectCount            int    `json:"direct_count"`
	TopupCents             int64  `json:"topup_cents"`
	OwnPaidCents           int64  `json:"own_paid_cents"`
	ContributionCents      int64  `json:"contribution_cents"`
	PendingCents           int64  `json:"pending_cents"`
	AvailableCents         int64  `json:"available_cents"`
	WithdrawnCents         int64  `json:"withdrawn_cents"`
	ReversedCents          int64  `json:"reversed_cents"`
	PendingWithdrawalCents int64  `json:"pending_withdrawal_cents"`
}

type affReportDetail struct {
	ID           int    `json:"id"`
	PromoterID   int    `json:"promoter_id"`
	Promoter     string `json:"promoter"`
	SourceUserID int    `json:"source_user_id"`
	SourceUser   string `json:"source_user"`
	OrderNo      string `json:"order_no"`
	Level        int    `json:"level"`
	BaseCents    int64  `json:"base_cents"`
	Rate         int    `json:"rate"`
	AmountCents  int64  `json:"amount_cents"`
	UsedCents    int64  `json:"used_cents"`
	Status       string `json:"status"`
	CreatedAt    int64  `json:"created_at"`
}

type affReport struct {
	Start      int64             `json:"start"`
	End        int64             `json:"end"`
	PromoterID int               `json:"promoter_id"`
	Summary    []affReportPerson `json:"summary"`
	Details    []affReportDetail `json:"details"`
	Tree       []affReportPerson `json:"tree"`
}

func readAffReportRange(c *gin.Context) (int64, int64, int, bool) {
	start, err1 := strconv.ParseInt(c.Query("start"), 10, 64)
	end, err2 := strconv.ParseInt(c.Query("end"), 10, 64)
	promoterID := 0
	var err3 error
	if raw := c.Query("promoter_id"); raw != "" {
		promoterID, err3 = strconv.Atoi(raw)
	}
	if err1 != nil || err2 != nil || err3 != nil || start < 0 || end <= start || end > time.Now().AddDate(2, 0, 0).Unix() || promoterID < 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return 0, 0, 0, false
	}
	return start, end, promoterID, true
}

func loadAffReport(start, end int64, promoterID int) (*affReport, error) {
	var users []model.User
	if err := model.DB.Unscoped().Select("id", "username", "email", "inviter_id").Find(&users).Error; err != nil {
		return nil, err
	}
	people := make(map[int]*affReportPerson, len(users))
	for _, u := range users {
		name := u.Email
		if name == "" {
			name = u.Username
		}
		people[u.Id] = &affReportPerson{ID: u.Id, Account: name, ParentID: u.InviterId}
	}
	for _, p := range people {
		if parent := people[p.ParentID]; parent != nil {
			p.Parent = parent.Account
			parent.DirectCount++
		}
	}
	if promoterID != 0 && people[promoterID] == nil {
		return nil, fmt.Errorf("promoter not found")
	}

	var topups []model.TopUp
	if err := model.DB.Select("user_id", "money", "paid_money").Where("status = ? AND complete_time >= ? AND complete_time < ?", common.TopUpStatusSuccess, start, end).Find(&topups).Error; err != nil {
		return nil, err
	}
	for _, order := range topups {
		buyer := people[order.UserId]
		if buyer == nil {
			continue
		}
		amount := order.PaidMoney
		if amount <= 0 {
			amount = order.Money
		}
		cents := decimal.NewFromFloat(amount).Mul(decimal.NewFromInt(100)).Round(0).IntPart()
		buyer.OwnPaidCents += cents
		parent := people[buyer.ParentID]
		if parent == nil || parent.ID == buyer.ID {
			continue
		}
		parent.TopupCents += cents
		if grandparent := people[parent.ParentID]; grandparent != nil && grandparent.ID != buyer.ID && grandparent.ID != parent.ID {
			grandparent.TopupCents += cents
		}
	}

	var rebates []model.AffRebate
	if err := model.DB.Where("order_key IS NOT NULL AND created_at >= ? AND created_at < ?", start, end).Order("id DESC").Find(&rebates).Error; err != nil {
		return nil, err
	}
	result := &affReport{Start: start, End: end, PromoterID: promoterID, Summary: []affReportPerson{}, Details: []affReportDetail{}, Tree: []affReportPerson{}}
	for _, r := range rebates {
		p := people[r.InviterId]
		if p == nil {
			continue
		}
		source := people[r.InviteeId]
		sourceName := "已删除用户"
		if source != nil {
			sourceName = source.Account
		}
		switch r.Status {
		case model.AffPending:
			p.PendingCents += r.AmountCents
		case model.AffAvailable:
			p.AvailableCents += r.AmountCents - r.UsedCents
		case model.AffReversed:
			p.ReversedCents += r.AmountCents
			p.AvailableCents -= r.UsedCents
		}
		result.Details = append(result.Details, affReportDetail{r.Id, r.InviterId, p.Account, r.InviteeId, sourceName, r.OrderNo, r.Level, r.BaseCents, r.Rate, r.AmountCents, r.UsedCents, r.Status, r.CreatedAt})
	}
	var withdrawals []model.AffWithdrawal
	if err := model.DB.Select("user_id", "amount_cents", "status").Where("kind = ? AND created_at >= ? AND created_at < ?", "payout", start, end).Find(&withdrawals).Error; err != nil {
		return nil, err
	}
	for _, w := range withdrawals {
		if p := people[w.UserId]; p != nil {
			switch w.Status {
			case model.AffPending:
				p.PendingWithdrawalCents += w.AmountCents
			case model.AffWithdrawn:
				p.WithdrawnCents += w.AmountCents
			}
		}
	}
	ids := make([]int, 0, len(people))
	for id := range people {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		p := people[id]
		if p.DirectCount > 0 || p.TopupCents != 0 || p.PendingCents != 0 || p.AvailableCents != 0 || p.WithdrawnCents != 0 || p.ReversedCents != 0 || p.PendingWithdrawalCents != 0 {
			result.Summary = append(result.Summary, *p)
		}
		if promoterID != 0 && p.ParentID == promoterID {
			result.Tree = append(result.Tree, *p)
		}
	}
	if promoterID != 0 {
		contribution := make(map[int]int64)
		for _, d := range result.Details {
			if d.PromoterID == promoterID && d.Status != model.AffReversed {
				contribution[d.SourceUserID] += d.AmountCents
			}
		}
		for i := range result.Tree {
			result.Tree[i].ContributionCents = contribution[result.Tree[i].ID]
		}
		for _, id := range ids {
			p := people[id]
			if p.ParentID != promoterID && people[p.ParentID] != nil && people[p.ParentID].ParentID == promoterID {
				item := *p
				item.ContributionCents = contribution[item.ID]
				result.Tree = append(result.Tree, item)
			}
		}
	}
	return result, nil
}

func GetAdminAffReport(c *gin.Context) {
	start, end, promoterID, ok := readAffReportRange(c)
	if !ok {
		return
	}
	if err := model.MatureAffCommissions(model.DB, common.GetTimestamp()); err != nil {
		common.ApiError(c, err)
		return
	}
	report, err := loadAffReport(start, end, promoterID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": report})
}

func GetAdminAffReportCSV(c *gin.Context) {
	start, end, promoterID, ok := readAffReportRange(c)
	if !ok {
		return
	}
	if err := model.MatureAffCommissions(model.DB, common.GetTimestamp()); err != nil {
		common.ApiError(c, err)
		return
	}
	report, err := loadAffReport(start, end, promoterID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	name := fmt.Sprintf("佣金总表_%s_%s.csv", time.Unix(start, 0).UTC().Format("20060102"), time.Unix(end-1, 0).UTC().Format("20060102"))
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=affiliate-report.csv; filename*=UTF-8''%s", url.QueryEscape(name)))
	c.Writer.Write([]byte{0xef, 0xbb, 0xbf})
	w := csv.NewWriter(c.Writer)
	safe := func(s string) string {
		if strings.ContainsAny(s, "\r\n") {
			s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ")
		}
		trimmed := strings.TrimLeft(s, " \t")
		if trimmed != "" && strings.ContainsRune("=+-@", rune(trimmed[0])) {
			return "'" + s
		}
		return s
	}
	_ = w.Write([]string{"推广者ID", "推广者", "上级", "直推人数", "下级充值(分)", "待结算(分)", "可提现(分)", "已提现(分)", "已扣回(分)", "待审核提现(分)"})
	for _, p := range report.Summary {
		_ = w.Write([]string{strconv.Itoa(p.ID), safe(p.Account), safe(p.Parent), strconv.Itoa(p.DirectCount), strconv.FormatInt(p.TopupCents, 10), strconv.FormatInt(p.PendingCents, 10), strconv.FormatInt(p.AvailableCents, 10), strconv.FormatInt(p.WithdrawnCents, 10), strconv.FormatInt(p.ReversedCents, 10), strconv.FormatInt(p.PendingWithdrawalCents, 10)})
	}
	_ = w.Write(nil)
	_ = w.Write([]string{"佣金ID", "推广者ID", "推广者", "来源用户ID", "来源用户", "订单号", "层级", "实付基数(分)", "比例(%)", "佣金(分)", "已使用(分)", "状态", "产生时间"})
	for _, d := range report.Details {
		_ = w.Write([]string{strconv.Itoa(d.ID), strconv.Itoa(d.PromoterID), safe(d.Promoter), strconv.Itoa(d.SourceUserID), safe(d.SourceUser), safe(d.OrderNo), strconv.Itoa(d.Level), strconv.FormatInt(d.BaseCents, 10), strconv.Itoa(d.Rate), strconv.FormatInt(d.AmountCents, 10), strconv.FormatInt(d.UsedCents, 10), d.Status, time.Unix(d.CreatedAt, 0).UTC().Format(time.RFC3339)})
	}
	if promoterID != 0 {
		_ = w.Write(nil)
		_ = w.Write([]string{"总代理下级ID", "账号", "上级ID", "上级", "直推人数", "本人充值(分)", "给总代理带来佣金(分)"})
		for _, p := range report.Tree {
			_ = w.Write([]string{strconv.Itoa(p.ID), safe(p.Account), strconv.Itoa(p.ParentID), safe(p.Parent), strconv.Itoa(p.DirectCount), strconv.FormatInt(p.OwnPaidCents, 10), strconv.FormatInt(p.ContributionCents, 10)})
		}
	}
	w.Flush()
}
