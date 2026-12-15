package controller

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	skuRoutingGroup          = "SKU-5648"
	skuRoutingSampleFloor    = 35
	skuRoutingSampleDuration = 5 * time.Minute
	skuRoutingFastDuration   = 2 * time.Minute
)

var errSKURoutingConflict = errors.New("SKU-5648 routing adjustment precondition failed")

type skuRoutingExpected struct {
	Weight   *int     `json:"weight"`
	Priority *int64   `json:"priority"`
	Status   int      `json:"status"`
	Groups   []string `json:"groups"`
	Models   []string `json:"models"`
}

type skuRoutingEvidence struct {
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Requests int       `json:"requests"`
	Limited  int       `json:"limited"`
	Failed   int       `json:"failed"`
}

type skuRoutingAdjustment struct {
	Expected skuRoutingExpected   `json:"expected"`
	Weight   *int                 `json:"weight"`
	Disable  bool                 `json:"disable"`
	Evidence []skuRoutingEvidence `json:"evidence"`
}

func GetSKURoutingAdjustment(c *gin.Context) {
	common.ApiSuccess(c, gin.H{
		"group":       skuRoutingGroup,
		"version":     1,
		"can_disable": canDisableSKURoutingChannel(c),
	})
}

func canDisableSKURoutingChannel(c *gin.Context) bool {
	if !authz.Can(c.GetInt("id"), c.GetInt("role"), authz.ChannelOperate) {
		return false
	}
	if !c.GetBool("use_access_token") || c.GetBool("access_token_legacy") {
		return true
	}
	return service.AccessTokenScopeGranted(c.GetStringSlice("access_token_scopes"), service.AccessTokenScopeOf(authz.ChannelOperate))
}

func AdjustSKURoutingChannel(c *gin.Context) {
	if model.ChannelAutomationEnabled() {
		writeSKURecoveryError(c, errSKURecoveryConflict)
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	var req skuRoutingAdjustment
	if err != nil || id <= 0 || c.ShouldBindJSON(&req) != nil ||
		req.Expected.Weight == nil || *req.Expected.Weight < 1 || req.Expected.Priority == nil ||
		req.Expected.Status != common.ChannelStatusEnabled || (req.Weight != nil) == req.Disable {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	if req.Disable && !canDisableSKURoutingChannel(c) {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}

	req.Expected.Groups = skuRoutingRouteNames(req.Expected.Groups)
	req.Expected.Models = skuRoutingRouteNames(req.Expected.Models)
	if !slices.Equal(req.Expected.Groups, []string{skuRoutingGroup}) || len(req.Expected.Models) == 0 ||
		req.Weight != nil && (*req.Weight < 1 || *req.Weight >= *req.Expected.Weight) ||
		!validSKURoutingEvidence(req.Evidence, req.Disable, time.Now()) {
		writeSKURoutingAdjustmentError(c, errSKURoutingConflict)
		return
	}

	if req.Disable {
		var changed []int
		changed, err = model.SetPlatformChannelStatuses([]int{id}, common.ChannelStatusManuallyDisabled,
			"SKU-5648 routing monitor: sustained channel rate limiting", func(tx *gorm.DB, before, after *model.Channel) error {
				// The helper has written the status under lock. Any failed condition
				// here rolls it back before the cache is published.
				tx = tx.WithContext(c.Request.Context())
				if !matchesSKURoutingExpected(before, req.Expected) {
					return errSKURoutingConflict
				}
				if err := requireSKURoutingAlternatives(tx, before, req.Expected.Models); err != nil {
					return err
				}
				return auditSKURoutingAdjustment(c, tx, before, after, req.Evidence, true)
			})
		if err == nil && len(changed) == 0 {
			err = errSKURoutingConflict
		}
		if err == nil {
			closeActiveChannelWebSockets(changed)
		}
	} else {
		err = model.OwnedChannelTransaction(c.Request.Context(), 0, id, func(tx *gorm.DB, stored *model.Channel) error {
			if !matchesSKURoutingExpected(stored, req.Expected) {
				return errSKURoutingConflict
			}
			updated := *stored
			weight := uint(*req.Weight)
			updated.Weight = &weight
			if err := tx.Model(&model.Channel{}).Where("id = ?", id).Update("weight", weight).Error; err != nil {
				return err
			}
			if err := updated.UpdateAbilities(tx); err != nil {
				return err
			}
			if err := model.BumpChannelSyncInTx(tx); err != nil {
				return err
			}
			return auditSKURoutingAdjustment(c, tx, stored, &updated, req.Evidence, false)
		})
		if err == nil {
			model.InitChannelCache()
		}
	}
	if err != nil {
		writeSKURoutingAdjustmentError(c, err)
		return
	}
	markAuditLogged(c)
	common.ApiSuccess(c, gin.H{"changed": true})
}

func skuRoutingRouteNames(names []string) []string {
	normalized := make([]string, 0, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			normalized = append(normalized, name)
		}
	}
	slices.Sort(normalized)
	return slices.Compact(normalized)
}

func matchesSKURoutingExpected(channel *model.Channel, expected skuRoutingExpected) bool {
	return channel.Status == expected.Status && !channel.PlatformBlocked &&
		(channel.OwnerUserID == 0 || channel.OwnedApprovedAt > 0) &&
		channel.GetWeight() == *expected.Weight && channel.GetPriority() == *expected.Priority &&
		slices.Equal(skuRoutingRouteNames(channel.GetGroups()), expected.Groups) &&
		slices.Equal(skuRoutingRouteNames(channel.GetModels()), expected.Models)
}

func validSKURoutingEvidence(windows []skuRoutingEvidence, disable bool, now time.Time) bool {
	if len(windows) < 1 || len(windows) > 2 || disable && len(windows) != 2 {
		return false
	}
	slices.SortFunc(windows, func(a, b skuRoutingEvidence) int { return a.Start.Compare(b.Start) })
	span := windows[0].End.Sub(windows[0].Start)
	if span != skuRoutingSampleDuration && (disable || span != skuRoutingFastDuration) {
		return false
	}
	for i, window := range windows {
		if window.Start.IsZero() || window.End.Sub(window.Start) != span || window.End.After(now) ||
			i > 0 && !windows[i-1].End.Equal(window.Start) ||
			window.Requests < skuRoutingSampleFloor || window.Limited < 0 ||
			window.Failed < window.Limited || window.Failed > window.Requests {
			return false
		}
		if disable && window.Limited <= window.Requests/5 {
			return false
		}
	}
	latest := windows[len(windows)-1]
	return disable || latest.Failed > latest.Requests/10
}

func requireSKURoutingAlternatives(tx *gorm.DB, target *model.Channel, models []string) error {
	var alternatives []model.Channel
	query := model.ApplyChannelGroupFilter(tx.Model(&model.Channel{}), skuRoutingGroup).
		Select("id", "group", "models", "owner_user_id", "owned_approved_at").
		Where("id <> ? AND status = ? AND platform_blocked = ? AND weight > 0 AND COALESCE(priority, 0) = ?",
			target.Id, common.ChannelStatusEnabled, false, target.GetPriority()).
		Order("id")
	// The locked alternatives cannot be concurrently removed by another
	// adjustment before this transaction commits.
	if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := query.Find(&alternatives).Error; err != nil {
		return err
	}
	configuredModels := make(map[int][]string, len(alternatives))
	ids := make([]int, 0, len(alternatives))
	for _, alt := range alternatives {
		if !slices.Contains(alt.GetGroups(), skuRoutingGroup) || alt.OwnerUserID != 0 && alt.OwnedApprovedAt <= 0 {
			continue
		}
		ids = append(ids, alt.Id)
		configuredModels[alt.Id] = alt.GetModels()
	}
	if len(ids) == 0 {
		return errSKURoutingConflict
	}
	var abilities []model.Ability
	if err := tx.Select("channel_id", "group", "model").
		Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: skuRoutingGroup}).
		Where("channel_id IN ? AND model IN ? AND enabled = ?", ids, models, true).
		Find(&abilities).Error; err != nil {
		return err
	}
	covers := make(map[string]bool, len(models))
	for _, ability := range abilities {
		if ability.Group == skuRoutingGroup && slices.Contains(configuredModels[ability.ChannelId], ability.Model) {
			covers[ability.Model] = true
		}
	}
	for _, name := range models {
		if !covers[name] {
			return errSKURoutingConflict
		}
	}
	return nil
}

func auditSKURoutingAdjustment(c *gin.Context, tx *gorm.DB, before, after *model.Channel, evidence []skuRoutingEvidence, disable bool) error {
	action := "channel.update"
	reason := "SKU-5648 routing monitor: channel error rate"
	if disable {
		action = "channel.status_update"
		reason = "SKU-5648 routing monitor: sustained channel rate limiting"
	}
	params := model.AuditFields{
		"id": after.Id, "group": skuRoutingGroup, "reason": reason, "evidence": evidence,
		"old_weight": before.GetWeight(), "weight": after.GetWeight(),
		"old_status": before.Status, "status": after.Status,
	}
	return model.WriteChannelAudit(tx, c, model.AuditLog{
		ChannelID: after.Id, UserId: c.GetInt("id"), Username: c.GetString("username"), ActorRole: c.GetInt("role"),
		Category: model.AuditCategoryOperation, Action: action, Status: http.StatusOK, Success: true, Content: reason,
		Other: model.AuditOther{
			Op: &model.AuditOperation{Action: action, Params: params}, AdminInfo: auditOperatorInfo(c),
		},
	})
}

func writeSKURoutingAdjustmentError(c *gin.Context, err error) {
	if errors.Is(err, errSKURoutingConflict) || errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Channel changed during verification. Reload and retry"),
			gin.H{"code": "ROUTING_ADJUSTMENT_CONFLICT"})
		return
	}
	common.SysError(common.LogText("SKU-5648 routing adjustment failed: %v", err))
	common.ApiErrorStatus(c, http.StatusInternalServerError, common.NewMessage("Database error, please contact the administrator"))
}
