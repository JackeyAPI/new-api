package controller

import (
	"errors"
	"net/http"
	"regexp"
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
	skuRecoveryGroup = "SKU-5648"
	skuRecoveryModel = "gpt-6.2-astra"
)

var errSKURecoveryConflict = errors.New("SKU-5648 channel recovery precondition failed")

var skuRecoveryLeasePattern = regexp.MustCompile("^[0-9a-f]{32}$")

type skuRecoveryExpected struct {
	Weight   *int     `json:"weight"`
	Priority *int64   `json:"priority"`
	Status   int      `json:"status"`
	Groups   []string `json:"groups"`
	Models   []string `json:"models"`
}

type skuRecoveryEvidence struct {
	Start             time.Time `json:"start"`
	End               time.Time `json:"end"`
	Requests          int       `json:"requests"`
	Limited           int       `json:"limited"`
	Failed            int       `json:"failed"`
	InvalidKey        int       `json:"invalid_key"`
	DeploymentMissing int       `json:"deployment_missing"`
}

type skuRecoveryRequest struct {
	Action   string                `json:"action"`
	Lease    string                `json:"lease"`
	Expected skuRecoveryExpected   `json:"expected"`
	Evidence []skuRecoveryEvidence `json:"evidence"`
}

func GetSKUChannelRecovery(c *gin.Context) {
	common.ApiSuccess(c, gin.H{"group": skuRecoveryGroup, "version": 1, "can_recover": canApplySKURecovery(c)})
}

func ApplySKUChannelRecovery(c *gin.Context) {
	if model.ChannelAutomationEnabled() {
		writeSKURecoveryError(c, errSKURecoveryConflict)
		return
	}
	if !canApplySKURecovery(c) {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	var req skuRecoveryRequest
	if err != nil || id <= 0 || c.ShouldBindJSON(&req) != nil || !skuRecoveryLeasePattern.MatchString(req.Lease) ||
		req.Expected.Weight == nil || *req.Expected.Weight < 1 || req.Expected.Priority == nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	req.Expected.Groups = recoveryRouteNames(req.Expected.Groups)
	req.Expected.Models = recoveryRouteNames(req.Expected.Models)
	if !slices.Equal(req.Expected.Groups, []string{skuRecoveryGroup}) || !slices.Contains(req.Expected.Models, skuRecoveryModel) ||
		!req.validEvidence(time.Now()) {
		writeSKURecoveryError(c, errSKURecoveryConflict)
		return
	}

	err = model.OwnedChannelTransaction(c.Request.Context(), 0, id, func(tx *gorm.DB, channel *model.Channel) error {
		if channel.OwnerUserID != 0 || channel.ChannelInfo.IsMultiKey || channel.PlatformBlocked ||
			channel.Status != req.Expected.Status || channel.GetWeight() != *req.Expected.Weight ||
			channel.GetPriority() != *req.Expected.Priority ||
			!slices.Equal(recoveryRouteNames(channel.GetGroups()), req.Expected.Groups) ||
			!slices.Equal(recoveryRouteNames(channel.GetModels()), req.Expected.Models) {
			return errSKURecoveryConflict
		}
		previous := *channel
		info := channel.GetOtherInfo()
		if !req.matchesLease(channel, info) {
			return errSKURecoveryConflict
		}
		if info == nil {
			info = make(map[string]any)
		}

		channel.Status = common.ChannelStatusManuallyDisabled
		info[model.SKU429RecoveryLeaseKey] = req.Lease
		info[model.SKU429RecoveryPhaseKey] = "isolated"
		info["status_time"] = common.GetTimestamp()
		info["status_reason"] = "SKU-5648 routing monitor: sustained channel rate limiting"
		switch req.Action {
		case "restore":
			channel.Status, channel.Weight = common.ChannelStatusEnabled, common.GetPointer(uint(1))
			info[model.SKU429RecoveryPhaseKey] = "trial"
			info["status_reason"] = "SKU-5648 routing monitor: limited channel recovery trial"
		case "quarantine":
			model.ClearSKU429Recovery(info)
			info["status_reason"] = "SKU-5648 routing monitor: upstream credential or deployment failure"
		default:
			if err := requireSKURecoveryAlternative(tx, channel); err != nil {
				return err
			}
		}
		channel.SetOtherInfo(info)
		if err := tx.Model(channel).Select("status", "weight", "other_info").Updates(channel).Error; err != nil {
			return err
		}
		if err := channel.UpdateAbilities(tx); err != nil {
			return err
		}
		if err := model.BumpChannelSyncInTx(tx); err != nil {
			return err
		}
		return model.WriteChannelAudit(tx, c, model.AuditLog{
			ChannelID: id, UserId: c.GetInt("id"), Username: c.GetString("username"), ActorRole: c.GetInt("role"),
			Category: model.AuditCategoryOperation, Action: "channel.status_update", Status: http.StatusOK,
			Success: true, Content: "SKU-5648 routing monitor: channel recovery",
			Other: model.AuditOther{Op: &model.AuditOperation{
				Action: "channel.status_update",
				Params: model.AuditFields{"id": id, "group": skuRecoveryGroup, "operation": req.Action, "evidence": req.Evidence,
					"old_status": previous.Status, "status": channel.Status, "old_weight": previous.GetWeight(), "weight": channel.GetWeight()},
			}, AdminInfo: auditOperatorInfo(c)},
		})
	})
	if err != nil {
		writeSKURecoveryError(c, err)
		return
	}
	model.InitChannelCache()
	if req.Action != "restore" {
		closeActiveChannelWebSockets([]int{id})
	}
	markAuditLogged(c)
	common.ApiSuccess(c, gin.H{"changed": true})
}

func (req skuRecoveryRequest) matchesLease(channel *model.Channel, info map[string]any) bool {
	phase, _ := info[model.SKU429RecoveryPhaseKey].(string)
	switch req.Action {
	case "isolate":
		return channel.Status == common.ChannelStatusEnabled && (phase == "" || phase == "trial")
	case "restore":
		return channel.Status == common.ChannelStatusManuallyDisabled && phase == "isolated" &&
			info[model.SKU429RecoveryLeaseKey] == req.Lease
	case "reisolate", "quarantine":
		if channel.Status != common.ChannelStatusEnabled || phase != "trial" ||
			info[model.SKU429RecoveryLeaseKey] != req.Lease || channel.GetWeight() != 1 {
			return false
		}
		stamp, _ := info["status_time"].(float64)
		return stamp > 0 && req.Evidence[0].End.After(time.Unix(int64(stamp), 0))
	default:
		return false
	}
}

func (req skuRecoveryRequest) validEvidence(now time.Time) bool {
	switch req.Action {
	case "restore":
		return len(req.Evidence) == 0
	case "isolate":
		if len(req.Evidence) != 2 {
			return false
		}
		windows := slices.Clone(req.Evidence)
		slices.SortFunc(windows, func(a, b skuRecoveryEvidence) int { return a.Start.Compare(b.Start) })
		for _, window := range windows {
			if window.Start.IsZero() || window.End.Sub(window.Start) != 5*time.Minute ||
				window.End.After(now) || window.Requests < 35 || window.Limited <= window.Requests/5 ||
				window.Failed < window.Limited || window.Failed > window.Requests ||
				window.InvalidKey != 0 || window.DeploymentMissing != 0 {
				return false
			}
		}
		return windows[0].End.Equal(windows[1].Start) && now.Sub(windows[1].End) <= 3*time.Minute
	case "reisolate", "quarantine":
		if len(req.Evidence) != 1 {
			return false
		}
		window := req.Evidence[0]
		if window.Start.IsZero() || !window.End.After(window.Start) || window.End.Sub(window.Start) > 5*time.Minute ||
			window.End.After(now) || now.Sub(window.End) > 3*time.Minute || window.Requests < 1 ||
			window.Limited < 0 || window.Failed < window.Limited || window.Failed > window.Requests ||
			window.InvalidKey < 0 || window.InvalidKey > window.Failed ||
			window.DeploymentMissing < 0 || window.DeploymentMissing > window.Failed {
			return false
		}
		if req.Action == "reisolate" {
			return window.Limited > 0 && window.InvalidKey == 0 && window.DeploymentMissing == 0
		}
		return window.InvalidKey > 0 || window.DeploymentMissing > 0
	default:
		return false
	}
}

func recoveryRouteNames(names []string) []string {
	normalized := make([]string, 0, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			normalized = append(normalized, name)
		}
	}
	slices.Sort(normalized)
	return slices.Compact(normalized)
}

// The channel lock protects the peer's routing rows until the stop commits.
func requireSKURecoveryAlternative(tx *gorm.DB, channel *model.Channel) error {
	var peers []model.Channel
	q := model.ApplyChannelGroupFilter(tx.Model(&model.Channel{}), skuRecoveryGroup).
		Select("id", "group", "models").
		Where("id <> ? AND status = ? AND owner_user_id = 0 AND platform_blocked = ? AND weight > 0 AND COALESCE(priority, 0) = ?",
			channel.Id, common.ChannelStatusEnabled, false, channel.GetPriority()).
		Order("id")
	if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.Find(&peers).Error; err != nil {
		return err
	}
	ids := make([]int, 0, len(peers))
	for _, peer := range peers {
		if slices.Contains(peer.GetGroups(), skuRecoveryGroup) && slices.Contains(peer.GetModels(), skuRecoveryModel) {
			ids = append(ids, peer.Id)
		}
	}
	if len(ids) == 0 {
		return errSKURecoveryConflict
	}
	var available int64
	if err := tx.Model(&model.Ability{}).
		Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: skuRecoveryGroup}).
		Where("channel_id IN ? AND model = ? AND enabled = ?", ids, skuRecoveryModel, true).
		Count(&available).Error; err != nil {
		return err
	}
	if available == 0 {
		return errSKURecoveryConflict
	}
	return nil
}

func canApplySKURecovery(c *gin.Context) bool {
	if !authz.Can(c.GetInt("id"), c.GetInt("role"), authz.ChannelOperate) {
		return false
	}
	return !c.GetBool("use_access_token") || c.GetBool("access_token_legacy") ||
		service.AccessTokenScopeGranted(c.GetStringSlice("access_token_scopes"), service.AccessTokenScopeOf(authz.ChannelOperate))
}

func writeSKURecoveryError(c *gin.Context, err error) {
	if errors.Is(err, errSKURecoveryConflict) || errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Channel changed during verification. Reload and retry"),
			gin.H{"code": "ROUTING_ADJUSTMENT_CONFLICT"})
		return
	}
	common.SysError(common.LogText("SKU-5648 channel recovery failed: %v", err))
	common.ApiErrorStatus(c, http.StatusInternalServerError, common.NewMessage("Database error, please contact the administrator"))
}
