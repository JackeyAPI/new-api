package controller

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Decode priority separately so an explicit zero survives both create and
// patch, and null, fractional and out-of-range values cannot become defaults.
type supplierPriority struct {
	value int64
	set   bool
}

func (p *supplierPriority) UnmarshalJSON(raw []byte) error {
	switch string(raw) {
	case "0", "1":
		p.value, p.set = int64(raw[0]-'0'), true
		return nil
	}
	return common.NewMessage("Invalid parameters")
}

type supplierRouteInput struct {
	Group    *string          `json:"group"`
	Weight   *int             `json:"weight"`
	Priority supplierPriority `json:"priority"`
	Status   *int             `json:"status"`
}

// Resolve defaults after deduplication. A status-only reimport must never
// replace a configured weight with the initial allocation.
func (in *supplierRouteInput) defaults(ch *model.Channel) {
	if in.Weight == nil && in.Status != nil {
		in.Weight = common.GetPointer(max(1, ch.GetWeight()))
	}
}

type supplierLaunch struct {
	ID     int    `json:"id"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

type supplierRoutePlan struct {
	original, candidate model.Channel
	grant               model.SupplierGrant
	admission           bool
	result              supplierLaunch
}

func (p *supplierRoutePlan) fail(reason string) {
	p.result.State, p.result.Reason = "failed", reason
}

const supplierPlatformBlocked = "platform_blocked"

var (
	errSupplierPlatformBlocked = common.NewMessage("Disabled by the platform. Contact an administrator to re-enable this channel.")
	errSupplierGrant           = errors.New("supplier routing grant not applicable")
	errSupplierPrice           = errors.New("missing active model price")
)

func supplierRouteAuthorized(g model.SupplierGrant, ch *model.Channel) bool {
	if !g.Enabled || g.OwnerUserID <= 0 || g.OwnerUserID != ch.OwnerUserID || g.MaxWeight < 1 || g.MaxWeight > 1000 ||
		ch.Group == "" || len(ch.Group) > 64 {
		return false
	}
	groups := ch.GetGroups()
	if len(groups) == 0 || strings.Join(groups, ",") != ch.Group {
		return false
	}
	available := ratio_setting.GetGroupRatioCopy()
	seen := make(map[string]bool, len(groups))
	for _, group := range groups {
		if _, ok := available[group]; !ok || seen[group] || group == "auto" || !slices.Contains(g.Groups, group) {
			return false
		}
		seen[group] = true
	}
	return supplierHostAuthorized(g, ch)
}

func supplierHostAuthorized(g model.SupplierGrant, ch *model.Channel) bool {
	origin := channelOrigin(ch.GetBaseURL())
	if origin == "" || g.Hosts == nil {
		return false
	}
	// An explicit [] removes the host allowlist, not the upstream safety checks.
	if len(g.Hosts) == 0 {
		return supplierAuthority(origin) == origin
	}
	return slices.ContainsFunc(g.Hosts, func(host string) bool { return supplierAuthority(host) == origin })
}

// No outbound work while holding row locks. Probes separately validate DNS,
// pin each dial to public addresses, and reject cross-origin forwarding.
func validateSupplierRoute(ctx context.Context, g model.SupplierGrant, ch *model.Channel) error {
	if ctx.Err() != nil || !supplierRouteAuthorized(g, ch) || len(ch.GetModels()) == 0 || ch.GetWeight() < 1 || ch.GetWeight() > g.MaxWeight || ch.GetPriority() < 0 || ch.GetPriority() > 1 {
		return errSupplierGrant
	}
	if !supplierBillingReady(ch) {
		return errSupplierPrice
	}
	return nil
}

func supplierBillingReady(ch *model.Channel) bool {
	for _, name := range ch.GetModels() {
		if !helper.HasPriceOrRatioEntry(name) || !helper.HasModelBillingConfig(name) {
			return false
		}
	}
	return true
}

func supplierReadGrant(c *gin.Context) model.SupplierGrant {
	grant, err := model.ReadSupplierGrant(model.DB.WithContext(c.Request.Context()), c.GetInt("id"))
	if err != nil {
		return model.SupplierGrant{}
	}
	return grant
}

func supplierRequestedGrant(c *gin.Context, in supplierRouteInput) (model.SupplierGrant, error) {
	if in.Status != nil && !isManageableChannelStatus(*in.Status) || in.Weight != nil && *in.Weight < 0 {
		return model.SupplierGrant{}, common.NewMessage("Invalid parameters")
	}
	if in.Weight != nil && *in.Weight == 0 && in.Status != nil && *in.Status == common.ChannelStatusEnabled {
		return model.SupplierGrant{}, common.NewMessage("Channel weight is outside the allowed range.")
	}
	if (in.Weight == nil && in.Status == nil) || (in.Weight != nil && *in.Weight == 0) {
		return model.SupplierGrant{}, nil
	}
	grant, err := model.ReadSupplierGrant(model.DB.WithContext(c.Request.Context()), c.GetInt("id"))
	if err != nil {
		return grant, err
	}
	if grant.Enabled && in.Weight != nil && (*in.Weight < 1 || *in.Weight > grant.MaxWeight) {
		return grant, common.NewMessage("Channel weight is outside the allowed range.")
	}
	return grant, nil
}

// New groups may start with a single channel. A manual launch never
// performs a billable model request. Recheck the grant under the owner lock.
func (p *supplierRoutePlan) check(tx *gorm.DB) bool {
	if err := validateSupplierRoute(tx.Statement.Context, p.grant, &p.candidate); err != nil {
		if errors.Is(err, errSupplierPrice) {
			p.fail("price_missing")
		} else {
			p.fail("invalid_grant")
		}
		return false
	}
	return true
}

func planSupplierRoute(ctx context.Context, original, candidate model.Channel, g model.SupplierGrant, in supplierRouteInput) *supplierRoutePlan {
	p := &supplierRoutePlan{original: original, candidate: candidate, grant: g, admission: original.OwnedApprovedAt == 0,
		result: supplierLaunch{ID: original.Id, State: "pending"}}
	if original.OwnerUserID != g.OwnerUserID || !g.Enabled || in.Weight == nil || *in.Weight < 1 || *in.Weight > g.MaxWeight ||
		in.Status != nil && !isManageableChannelStatus(*in.Status) {
		p.fail("invalid_grant")
		return p
	}
	if in.Group != nil {
		p.candidate.Group = *in.Group
	}
	if in.Priority.set {
		p.candidate.Priority = common.GetPointer(in.Priority.value)
	} else if p.candidate.Priority == nil {
		p.candidate.Priority = common.GetPointer(int64(1))
	}
	if in.Status != nil {
		p.candidate.Status = *in.Status
	} else if p.admission {
		p.candidate.Status = common.ChannelStatusEnabled
	}
	// A routing edit is never authority to lift a platform hold.
	p.candidate.PlatformBlocked = original.PlatformBlocked
	if original.PlatformBlocked && p.candidate.Status == common.ChannelStatusEnabled {
		p.fail(supplierPlatformBlocked)
		return p
	}
	p.candidate.Weight = common.GetPointer(uint(*in.Weight))
	if p.candidate.Status == common.ChannelStatusEnabled && (p.candidate.Key == "" || !hasEnabledMultiKey(&p.candidate)) {
		p.fail("invalid_grant")
		return p
	}
	p.check(model.DB.WithContext(ctx))
	return p
}

func supplierManualChange(ch *model.Channel, info map[string]any) {
	model.ClearSKU429Recovery(info)
	info["supplier_changed_at"] = strconv.FormatInt(common.GetTimestamp(), 10)
	info["supplier_config_version"] = strconv.FormatInt(automationNumber(info, "supplier_config_version")+1, 10)
	ch.SetOtherInfo(info)
}

func (p *supplierRoutePlan) commit(c *gin.Context) {
	if p.result.State != "pending" {
		return
	}
	identity, ok := middleware.GetStepUpIdentity(c)
	if !ok || identity.UserID != p.grant.OwnerUserID || identity.UserID != c.GetInt("id") {
		p.fail("invalid_grant")
		return
	}
	changed := false
	err := model.OwnedChannelTransaction(c.Request.Context(), identity.UserID, p.original.Id, func(tx *gorm.DB, current *model.Channel) error {
		// Check the locked row as well as the earlier preview.
		if current.PlatformBlocked && p.candidate.Status == common.ChannelStatusEnabled {
			p.fail(supplierPlatformBlocked)
			return errSupplierPlatformBlocked
		}
		if !ownedVerificationMatches(&p.original, current) {
			return model.ErrChannelWeightConflict
		}
		grant, err := model.ReadSupplierGrant(tx, identity.UserID)
		if err != nil {
			return err
		}
		if grant.Revision != p.grant.Revision || !grant.Enabled || p.candidate.GetWeight() > grant.MaxWeight {
			return errSupplierGrant
		}
		p.grant = grant
		if err := model.ValidateSupplierWriter(tx, identity.UserID, identity); err != nil {
			return errSupplierGrant
		}
		if !p.check(tx) {
			return errSupplierGrant
		}
		after := &p.candidate
		info := after.GetOtherInfo()
		held := model.ClearSKU429Recovery(info)
		if !held && ownedVerificationMatches(current, after) {
			p.result.State = "unchanged"
			return nil
		}
		now := common.GetTimestamp()
		op := "supplier_edit"
		if !current.PlatformBlocked && (current.Status != after.Status || p.admission || held) {
			info["status_reason"], info["status_time"] = "manual operation", now
		}
		firstActivation := after.Status == common.ChannelStatusEnabled && (p.admission || info["supplier_awaiting_start"] != nil)
		if p.admission {
			op = "supplier_launch"
			after.OwnedApprovedAt = now
			if !firstActivation {
				info["supplier_awaiting_start"] = true
			}
		}
		if firstActivation {
			delete(info, "supplier_awaiting_start")
			info["supplier_launch_at"] = strconv.FormatInt(now, 10)
		}
		alert, err := supplierShareAlert(tx, current, after)
		if err != nil {
			return err
		}
		if alert {
			info["share_alert_at"] = strconv.FormatInt(now, 10)
		}
		id, err := model.BumpSupplierSyncInTx(tx)
		if err != nil {
			return err
		}
		if firstActivation {
			info["supplier_sync_id"] = id
		}
		supplierManualChange(after, info)
		columns := []string{"weight", "priority", "group", "status", "owned_approved_at", "other_info", "name", "remark", "tag", "type", "base_url", "models", "key", "channel_info", "settings", "other", "model_mapping", "test_model", "auto_ban", "header_override", "param_override", "OpenAIOrganization", "status_code_mapping", "setting"}
		result := tx.Model(&model.Channel{}).Where("id = ? AND owner_user_id = ?", current.Id, identity.UserID).Select(columns).Updates(after)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return model.ErrChannelWeightConflict
		}
		if err := after.UpdateAbilities(tx); err != nil {
			return err
		}
		changed = true
		return writeOwnedAudit(c, tx, after, "channel.update", op, ownedAuditSnapshot(current), ownedAuditSnapshot(after))
	})
	if err != nil {
		if p.result.State == "pending" {
			if errors.Is(err, errSupplierGrant) {
				p.fail("invalid_grant")
			} else {
				p.fail("changed")
			}
		}
		return
	}
	if changed {
		if old := supplierProxy(&p.original); old != "" && old != supplierProxy(&p.candidate) {
			service.InvalidateProxyClient(old)
		}
		notice := ""
		if p.candidate.Status != common.ChannelStatusEnabled {
			notice = "paused"
		} else if p.admission {
			notice = "admitted"
		} else if p.original.Status != p.candidate.Status {
			notice = "resumed"
		} else if p.candidate.Key != p.original.Key {
			notice = "keys_replaced"
		}
		notifyOwnedChannelMutation(c, ownedMutationResult{notice: notice, oldGroups: p.original.Group, oldModels: p.original.Models, id: p.original.Id, changed: true, closeSockets: p.candidate.Status != common.ChannelStatusEnabled && p.original.Status == common.ChannelStatusEnabled})
		p.result.State = "active"
		if p.candidate.Status != common.ChannelStatusEnabled {
			p.result.State = "paused"
		}
	}
}

// Retried imports reuse the same owner-scoped row. Apply explicitly
// requested routing changes without resuming a paused row implicitly.
func launchSupplierImports(c *gin.Context, ids []int, in supplierRouteInput, g model.SupplierGrant, digests map[int][32]byte) []supplierLaunch {
	out := make([]supplierLaunch, len(ids))
	ctx := c.Request.Context()
	for i, id := range ids {
		out[i] = supplierLaunch{ID: id, State: "failed", Reason: "changed"}
		var ch model.Channel
		if ctx.Err() != nil || supplierRows(c).Where("id = ?", id).Take(&ch).Error != nil {
			continue
		}
		digest, err := supplierImportDigest(&ch)
		if expected, ok := digests[id]; err != nil || !ok || digest != expected {
			continue
		}
		if ch.PlatformBlocked && (in.Status == nil || *in.Status == common.ChannelStatusEnabled) {
			out[i].Reason = supplierPlatformBlocked
			continue
		}
		rowInput := in
		// Explicit pause without a group can also be used to save a draft.
		if ch.OwnedApprovedAt == 0 && in.Status != nil && *in.Status == common.ChannelStatusManuallyDisabled && in.Weight == nil && (in.Group == nil || *in.Group == "") {
			out[i] = supplierLaunch{ID: id, State: "paused"}
			continue
		}
		rowInput.defaults(&ch)
		p := planSupplierRoute(ctx, ch, ch, g, rowInput)
		p.commit(c)
		out[i] = p.result
	}
	return out
}

// A mixed batch still returns every import result, including the blocked IDs.
func respondSupplierImports(c *gin.Context, data gin.H) {
	launches, _ := data["launches"].([]supplierLaunch)
	if len(launches) > 0 && !slices.ContainsFunc(launches, func(l supplierLaunch) bool { return l.Reason != supplierPlatformBlocked }) {
		common.ApiErrorStatus(c, http.StatusOK, errSupplierPlatformBlocked, gin.H{"code": supplierPlatformBlocked, "data": data})
		return
	}
	common.ApiSuccess(c, data)
}

func executeSupplierRoute(c *gin.Context, stored, candidate model.Channel, g model.SupplierGrant, in supplierRouteInput, standard bool) {
	p := planSupplierRoute(c.Request.Context(), stored, candidate, g, in)
	p.commit(c)
	if p.result.Reason == supplierPlatformBlocked {
		writeOwnedChannelMutationError(c, errSupplierPlatformBlocked)
		return
	}
	data := gin.H{"id": stored.Id, "ids": []int{stored.Id}}
	if standard {
		if p.result.State == "failed" {
			common.ApiErrorT(c, "Production channel configuration requires platform approval")
			return
		}
		data = supplierChannelView(&p.candidate, g)
	}
	data["launches"] = []supplierLaunch{p.result}
	common.ApiSuccess(c, data)
}

func SetSupplierRoute(c *gin.Context) {
	ch, ok := supplierByID(c, true)
	if !ok {
		return
	}
	var in supplierRouteInput
	if common.DecodeJsonBody(c.Request.Body, &in) != nil || in.Weight == nil || *in.Weight <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if ch.PlatformBlocked && (in.Status == nil || *in.Status == common.ChannelStatusEnabled) {
		writeOwnedChannelMutationError(c, errSupplierPlatformBlocked)
		return
	}
	grant, err := supplierRequestedGrant(c, in)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if !grant.Enabled {
		common.ApiErrorT(c, "Production channel configuration requires platform approval")
		return
	}
	executeSupplierRoute(c, *ch, *ch, grant, in, false)
}

func supplierDirectLaunch(info map[string]any) bool {
	return info["supplier_launch_at"] != nil || info["supplier_awaiting_start"] != nil
}

// Only platform assignments predating any grant keep legacy status/key access.
func supplierGrantRequired(g model.SupplierGrant, info map[string]any) bool {
	return g.Revision != 0 || g.Enabled || supplierDirectLaunch(info)
}

func guardSupplierMutation(c *gin.Context, tx *gorm.DB, before, after *model.Channel, launchSync *string) error {
	if before.PlatformBlocked && (after.Status == common.ChannelStatusEnabled || !after.PlatformBlocked) {
		return errSupplierPlatformBlocked
	}
	if before.Key != after.Key && supplierProvided(before, supplierKeyProof, &before.Key) {
		markSupplierValue(after, supplierKeyProof, &after.Key)
	}
	if channelOrigin(before.GetBaseURL()) != channelOrigin(after.GetBaseURL()) {
		g, err := model.ReadSupplierGrant(tx, before.OwnerUserID)
		if err != nil {
			return err
		}
		if g.Revision != 0 && !supplierHostAuthorized(g, after) {
			return errSupplierGrant
		}
	}
	info := after.GetOtherInfo()
	paused := after.Status == common.ChannelStatusManuallyDisabled && before.Key == after.Key && after.ChannelInfo.IsMultiKey == before.ChannelInfo.IsMultiKey
	if !paused && (before.OwnedApprovedAt > 0 || before.HasOwnedRouteAssignment() || supplierDirectLaunch(info)) {
		g, err := model.ReadSupplierGrant(tx, before.OwnerUserID)
		if err != nil {
			return err
		}
		// Both mutation entry points lock and validate the writer once
		// per transaction, including draft edits, pauses and deletes.
		if supplierGrantRequired(g, info) && validateSupplierRoute(c.Request.Context(), g, after) != nil {
			return common.NewMessage("Production channel configuration requires platform approval")
		}
	}
	return recordSupplierMutation(tx, before, after, info, launchSync)
}

// Called only after validating the actor, platform hold and routing grant
// in the same transaction, either for one edit or the entire status batch.
func recordSupplierMutation(tx *gorm.DB, before, after *model.Channel, info map[string]any, launchSync *string) error {
	if after.Status == common.ChannelStatusEnabled && before.Status != after.Status && after.OwnedApprovedAt > 0 {
		alert, err := supplierShareAlert(tx, before, after)
		if err != nil {
			return err
		}
		if alert {
			info["share_alert_at"] = strconv.FormatInt(common.GetTimestamp(), 10)
		}
		if info["supplier_awaiting_start"] != nil {
			// All channels first started in one batch share its actual sync receipt.
			if *launchSync == "" {
				id, err := model.BumpSupplierSyncInTx(tx)
				if err != nil {
					return err
				}
				*launchSync = id
			}
			info["supplier_sync_id"] = *launchSync
			delete(info, "supplier_awaiting_start")
			info["supplier_launch_at"] = strconv.FormatInt(common.GetTimestamp(), 10)
		}
	}
	supplierManualChange(after, info)
	return nil
}
