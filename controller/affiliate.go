package controller

import (
	"image/png"
	"net"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
	"github.com/gin-gonic/gin"
)

type affPreview struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

var sharedAddressSpace = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func publicClientIP(c *gin.Context) string {
	ip := net.ParseIP(c.ClientIP())
	if c.GetHeader("X-Banlv-Gateway-User-ID") != "" || c.GetHeader("X-Banlv-Client-IP-Signature") != "" {
		signed, ok := middleware.GatewayClientIP(c)
		if !ok {
			return ""
		}
		ip = net.ParseIP(signed)
	}
	// 100.64.0.0/10 是云平台入口代理常用的运营商级 NAT 网段，多人共用，不能当用户 IP 做归因或限赠。
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || sharedAddressSpace.Contains(ip) {
		return ""
	}
	return ip.String()
}

func affPreviewForCode(code string) (*affPreview, error) {
	var user model.User
	if err := model.DB.Select("display_name", "username").Where("aff_code = ?", code).First(&user).Error; err != nil {
		return nil, err
	}
	name := strings.TrimSpace(user.DisplayName)
	if name == "" {
		name = user.Username
	}
	return &affPreview{Code: code, Name: model.MaskAccount(name)}, nil
}

func GetAffPreview(c *gin.Context) {
	code := strings.TrimSpace(c.Param("code"))
	if len(code) > 32 || code == "" {
		common.ApiErrorT(c, "Invalid invitation code")
		return
	}
	preview, err := affPreviewForCode(code)
	if err != nil {
		common.ApiErrorT(c, "Invalid invitation code")
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": preview})
}

func GetAffQR(c *gin.Context) {
	code := strings.TrimSpace(c.Param("code"))
	if len(code) > 32 || code == "" {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	if _, err := affPreviewForCode(code); err != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	scheme := "https"
	if c.Request.TLS == nil && !strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "http"
	}
	image, err := qr.Encode(scheme+"://"+c.Request.Host+"/i/"+code, qr.M, qr.Auto)
	if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	scaled, err := barcode.Scale(image, 320, 320)
	if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	c.Header("Content-Disposition", "inline; filename=banlv-invite.png")
	c.Header("Cache-Control", "public, max-age=3600")
	c.Header("Content-Type", "image/png")
	if err := png.Encode(c.Writer, scaled); err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
	}
}

func GetAffDownloadGuess(c *gin.Context) {
	code, err := model.FindAffByDownload(publicClientIP(c), common.GetTimestamp())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if code == "" {
		c.JSON(http.StatusOK, gin.H{"success": true, "data": nil})
		return
	}
	preview, err := affPreviewForCode(code)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"success": true, "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": preview})
}

func RecordAffDownload(c *gin.Context) {
	var input struct {
		Code string `json:"code"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	input.Code = strings.TrimSpace(input.Code)
	if len(input.Code) > 32 || input.Code == "" {
		common.ApiErrorT(c, "Invalid invitation code")
		return
	}
	if _, err := affPreviewForCode(input.Code); err != nil {
		common.ApiErrorT(c, "Invalid invitation code")
		return
	}
	ip := publicClientIP(c)
	if ip == "" {
		common.ApiSuccessT(c, "Success", nil)
		return
	}
	ua := c.Request.UserAgent()
	if len(ua) > 512 {
		ua = ua[:512]
	}
	if err := model.DB.Create(&model.AffDownload{Code: input.Code, IP: ip, UserAgent: ua, CreatedAt: common.GetTimestamp()}).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Success", nil)
}

type affDetail struct {
	ID          int    `json:"id"`
	Source      string `json:"source"`
	Level       int    `json:"level"`
	AmountCents int64  `json:"amount_cents"`
	UsedCents   int64  `json:"used_cents"`
	BaseCents   int64  `json:"base_cents"`
	Rate        int    `json:"rate"`
	Status      string `json:"status"`
	CreatedAt   int64  `json:"created_at"`
}

type affDownline struct {
	ID              int    `json:"id"`
	Account         string `json:"account"`
	ParentID        int    `json:"parent_id"`
	CreatedAt       int64  `json:"created_at"`
	CommissionCents int64  `json:"commission_cents"`
	Paid            bool   `json:"paid"`
	Source          string `json:"source"`
	Abnormal        bool   `json:"abnormal"`
}

func GetAffCenter(c *gin.Context) {
	id := c.GetInt("id")
	if err := model.MatureAffCommissions(model.DB, common.GetTimestamp()); err != nil {
		common.ApiError(c, err)
		return
	}
	available, err := model.AffAvailableCents(model.DB, id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	var rebates []model.AffRebate
	if err := model.DB.Where("inviter_id = ? AND order_key IS NOT NULL", id).Order("id DESC").Limit(500).Find(&rebates).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	var pending, paid int64
	var withdrawals []model.AffWithdrawal
	if err := model.DB.Where("user_id = ?", id).Order("id DESC").Limit(100).Find(&withdrawals).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	for _, w := range withdrawals {
		if w.Kind == "payout" && w.Status == model.AffWithdrawn {
			paid += w.AmountCents
		}
	}
	for _, r := range rebates {
		if r.Status == model.AffPending {
			pending += r.AmountCents
		}
	}
	var direct []model.User
	if err := model.DB.Select("id", "username", "email", "created_at").Where("inviter_id = ?", id).Order("id DESC").Limit(500).Find(&direct).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	ids := make([]int, 0, len(direct))
	for _, u := range direct {
		ids = append(ids, u.Id)
	}
	var second []model.User
	if len(ids) > 0 {
		if err := model.DB.Select("id", "username", "email", "inviter_id", "created_at").Where("inviter_id IN ?", ids).Order("id DESC").Limit(1000).Find(&second).Error; err != nil {
			common.ApiError(c, err)
			return
		}
	}
	all := append(direct, second...)
	names := make(map[int]string, len(all))
	commission := make(map[int]int64, len(all))
	registrations := make(map[int]model.AffRegistration, len(all))
	paidUsers := make(map[int]bool, len(all))
	allIDs := make([]int, 0, len(all))
	for _, u := range all {
		allIDs = append(allIDs, u.Id)
	}
	if len(allIDs) > 0 {
		var regRows []model.AffRegistration
		if err := model.DB.Where("user_id IN ?", allIDs).Find(&regRows).Error; err != nil {
			common.ApiError(c, err)
			return
		}
		for _, row := range regRows {
			registrations[row.UserId] = row
		}
		var payerIDs []int
		if err := model.DB.Model(&model.TopUp{}).Distinct("user_id").Where("user_id IN ? AND status = ?", allIDs, common.TopUpStatusSuccess).Pluck("user_id", &payerIDs).Error; err != nil {
			common.ApiError(c, err)
			return
		}
		for _, payerID := range payerIDs {
			paidUsers[payerID] = true
		}
	}
	for _, u := range all {
		name := u.Email
		if name == "" {
			name = u.Username
		}
		names[u.Id] = model.MaskAccount(name)
	}
	details := make([]affDetail, 0, len(rebates))
	for _, r := range rebates {
		commission[r.InviteeId] += r.AmountCents
		details = append(details, affDetail{r.Id, names[r.InviteeId], r.Level, r.AmountCents, r.UsedCents, r.BaseCents, r.Rate, r.Status, r.CreatedAt})
	}
	downlines := make([]affDownline, 0, len(all))
	for _, u := range direct {
		r := registrations[u.Id]
		downlines = append(downlines, affDownline{u.Id, names[u.Id], 0, u.CreatedAt, commission[u.Id], paidUsers[u.Id], r.Source, r.Abnormal})
	}
	for _, u := range second {
		r := registrations[u.Id]
		downlines = append(downlines, affDownline{u.Id, names[u.Id], u.InviterId, u.CreatedAt, commission[u.Id], paidUsers[u.Id], r.Source, r.Abnormal})
	}
	var account model.AffPayoutAccount
	_ = model.DB.Where("user_id = ?", id).First(&account).Error
	var self model.User
	if err := model.DB.Select("id", "inviter_id", "aff_quota", "created_at").First(&self, id).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	var paidTopups int64
	if err := model.DB.Model(&model.TopUp{}).Where("user_id = ? AND status = ?", id, common.TopUpStatusSuccess).Count(&paidTopups).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"pending_cents": pending, "available_cents": available, "paid_cents": paid, "rebates": details, "downlines": downlines, "withdrawals": withdrawals, "payout_account": account, "can_backfill": self.InviterId == 0 && paidTopups == 0 && self.CreatedAt >= common.GetTimestamp()-7*86400, "legacy_quota": self.AffQuota, "direct_rate": common.AffDirectRate, "parent_rate": common.AffParentRate, "minimum_cents": model.AffWithdrawalMinimumCents(publicClientIP(c))}})
}

func PostAffBackfill(c *gin.Context) {
	var req struct {
		Code string `json:"code"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	granted, err := model.AffBackfill(c.GetInt("id"), req.Code)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Success", gin.H{"bonus_quota": granted})
}

func requireAffPassword(c *gin.Context, password string) bool {
	var user model.User
	if err := model.DB.Select("password").First(&user, c.GetInt("id")).Error; err != nil || user.Password == "" || !common.ValidatePasswordAndHash(password, user.Password) {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Security verification failed"))
		return false
	}
	return true
}

func PutAffPayoutAccount(c *gin.Context) {
	var req struct {
		model.AffPayoutAccount
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if !requireAffPassword(c, req.Password) {
		return
	}
	req.AffPayoutAccount.Id = 0
	req.AffPayoutAccount.UserId = c.GetInt("id")
	if err := model.SaveAffPayoutAccount(&req.AffPayoutAccount); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Success", nil)
}

func PostAffWithdrawal(c *gin.Context) {
	var req struct {
		AmountCents int64  `json:"amount_cents"`
		Password    string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if !requireAffPassword(c, req.Password) {
		return
	}
	var account model.AffPayoutAccount
	if err := model.DB.Where("user_id = ?", c.GetInt("id")).First(&account).Error; err != nil {
		common.ApiErrorT(c, "Payout account required")
		return
	}
	row, err := model.CreateAffWithdrawal(c.GetInt("id"), req.AmountCents, "payout", &account, publicClientIP(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": row})
}

func PostAffConvert(c *gin.Context) {
	var req struct {
		AmountCents int64 `json:"amount_cents"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	row, err := model.CreateAffWithdrawal(c.GetInt("id"), req.AmountCents, "convert", nil, "")
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": row})
}

func GetAdminAffWithdrawals(c *gin.Context) {
	var rows []model.AffWithdrawal
	if err := model.DB.Where("kind = ? AND status = ?", "payout", model.AffPending).Order("id").Limit(500).Find(&rows).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": rows})
}

func ReviewAdminAffWithdrawal(c *gin.Context) {
	var req struct {
		ID       int    `json:"id"`
		Paid     bool   `json:"paid"`
		Reason   string `json:"reason"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if !requireAffPassword(c, req.Password) {
		return
	}
	if err := model.ReviewAffWithdrawal(req.ID, req.Paid, req.Reason); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Success", nil)
}

func GetAdminAffAbnormal(c *gin.Context) {
	var rows []model.AffRegistration
	if err := model.DB.Where("abnormal = ?", true).Order("id DESC").Limit(500).Find(&rows).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": rows})
}
