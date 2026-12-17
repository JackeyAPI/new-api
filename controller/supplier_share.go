package controller

import (
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Expose only fractions for the caller's own saved channel and account. Pool
// totals, identities, URLs, credentials and other suppliers remain private.
type supplierShare struct {
	Group       string  `json:"group"`
	Model       string  `json:"model"`
	Before      float64 `json:"before_pct"`
	After       float64 `json:"after_pct"`
	OwnerBefore float64 `json:"owner_before_pct"`
	OwnerAfter  float64 `json:"owner_after_pct"`
	Alert       bool    `json:"alert"`
}

func sharePct(part, total int) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(part) / float64(total)
}

// The preview and the actual transaction use the same pool arithmetic. The
// threshold never decides admission. Only committed positive gains are stored.
func supplierShares(tx *gorm.DB, before, after *model.Channel, commit bool) ([]supplierShare, error) {
	var shares []supplierShare
	var events []model.SupplierShareGain
	var positions []int
	now := time.Now().Unix()
	for _, group := range after.GetGroups() {
		var peers []model.Channel
		err := model.AutomationGroup(tx, group).
			Select("id", "owner_user_id", "status", "weight", "group", "models", "platform_blocked", "owned_approved_at").
			Where("id <> ? AND status = ? AND platform_blocked = ? AND COALESCE(priority,0) = ? AND weight > 0",
				after.Id, common.ChannelStatusEnabled, false, after.GetPriority()).Find(&peers).Error
		if err != nil {
			return nil, err
		}
		for _, name := range after.GetModels() {
			total, owned, old, target := 0, 0, 0, 0
			for i := range peers {
				peer := &peers[i]
				if !peer.OwnedRouteMatches(group, name) {
					continue
				}
				total += peer.GetWeight()
				if peer.OwnerUserID == after.OwnerUserID {
					owned += peer.GetWeight()
				}
			}
			if before != nil && before.GetPriority() == after.GetPriority() && before.OwnedRouteMatches(group, name) {
				old = before.GetWeight()
			}
			if after.Status == common.ChannelStatusEnabled && !after.PlatformBlocked {
				target = after.GetWeight()
			}
			row := supplierShare{Group: group, Model: name, Before: sharePct(old, total+old), After: sharePct(target, total+target),
				OwnerBefore: sharePct(owned+old, total+old), OwnerAfter: sharePct(owned+target, total+target)}
			gain := (row.OwnerAfter - row.OwnerBefore) / 100
			if gain > 0 {
				pool := common.HmacSha256(group+"\x00"+name+"\x00"+strconv.FormatInt(after.GetPriority(), 10), common.CryptoSecret)
				events = append(events, model.SupplierShareGain{OwnerID: after.OwnerUserID, Pool: pool, At: now, Gain: gain})
				positions = append(positions, len(shares))
			}
			shares = append(shares, row)
		}
	}
	// Scope the aggregate by owner and pool. Keep the original order and
	// include earlier gains from this transaction for duplicate route names.
	totals := make(map[string]float64, len(events))
	for part := range slices.Chunk(events, model.OwnedChannelIDChunk) {
		pools := make([]string, len(part))
		for i, e := range part {
			pools[i] = e.Pool
		}
		var sums []struct {
			Pool  string
			Total float64
		}
		if err := tx.Model(&model.SupplierShareGain{}).Select("pool, SUM(gain) AS total").Where("owner_id = ? AND pool IN ? AND at > ?", after.OwnerUserID, pools, now-300).Group("pool").Scan(&sums).Error; err != nil {
			return nil, err
		}
		for _, sum := range sums {
			totals[sum.Pool] = sum.Total
		}
	}
	for i, ev := range events {
		shares[positions[i]].Alert = totals[ev.Pool]+ev.Gain >= 0.1-1e-12
		if commit {
			totals[ev.Pool] += ev.Gain
		}
	}
	if commit && len(events) > 0 {
		if err := tx.CreateInBatches(&events, 100).Error; err != nil {
			return nil, err
		}
	}
	if commit {
		return shares, tx.Where("at <= ?", now-300).Delete(&model.SupplierShareGain{}).Error
	}
	return shares, nil
}

func supplierShareAlert(tx *gorm.DB, before, after *model.Channel) (bool, error) {
	if after.OwnerUserID <= 0 || after.Status != common.ChannelStatusEnabled || after.GetWeight() <= 0 {
		return false, nil
	}
	shares, err := supplierShares(tx, before, after, true)
	if err != nil {
		return false, err
	}
	for _, s := range shares {
		if s.Alert {
			return true, nil
		}
	}
	return false, nil
}

func PreviewSupplierRoute(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ch, ok := supplierByID(c, true)
	if !ok {
		return
	}
	var input supplierRouteInput
	if c.ContentType() != gin.MIMEJSON || common.DecodeJsonBody(http.MaxBytesReader(c.Writer, c.Request.Body, 4096), &input) != nil || input.Weight == nil || *input.Weight <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	grant, err := supplierRequestedGrant(c, input)
	if err != nil || !grant.Enabled {
		common.ApiErrorT(c, "Production channel configuration requires platform approval")
		return
	}
	plan := planSupplierRoute(c.Request.Context(), *ch, *ch, grant, input)
	if plan.result.Reason == supplierPlatformBlocked {
		writeOwnedChannelMutationError(c, errSupplierPlatformBlocked)
		return
	}
	if plan.result.State != "pending" {
		common.ApiErrorT(c, "Production channel configuration requires platform approval")
		return
	}
	shares, err := supplierShares(model.DB.WithContext(c.Request.Context()), ch, &plan.candidate, false)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"shares": shares})
}
