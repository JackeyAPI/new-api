package controller

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type automationRow struct {
	RegularAfter          int64  `json:"regular_after"`
	RegularEnd            int64  `json:"regular_end"`
	IneligibleReason      string `json:"ineligible_reason"`
	CanExecute            bool   `json:"can_execute"`
	ID                    int    `json:"id"`
	Owner                 int    `json:"owner"`
	Status                int    `json:"status"`
	Weight                int    `json:"weight"`
	Priority              int64  `json:"priority"`
	Approved              int64  `json:"approved"`
	GuardUntil            int64  `json:"guard_until"`
	Eligible              bool   `json:"eligible"`
	Probeable             bool   `json:"probeable"`
	ProbeIneligibleReason string `json:"probe_ineligible_reason"`
	CanStop               bool   `json:"can_stop"`
	SyncReady             bool   `json:"sync_ready"`
	Version               string `json:"version"`
	CredentialVersion     string `json:"credential_version"`
	QuotaPool             string `json:"quota_pool"`
	KeyPool               string `json:"key_pool"`
	Cap                   int    `json:"cap"`
	Phase                 string `json:"phase"`
	Reason                string `json:"reason"`
	Baseline              int    `json:"baseline"`
	PreviousWeight        int    `json:"previous_weight"`
	ChangedAt             int64  `json:"changed_at"`
	NextProbeAt           int64  `json:"next_probe_at"`
	Probes                int    `json:"probes"`
	lastProbeAt           int64
	CooldownStep          int    `json:"cooldown_step"`
	Retry                 bool   `json:"retry"`
	ExtendedTrial         bool   `json:"extended_trial"`
	OperationID           string `json:"operation_id"`
	ShareAlertAt          int64  `json:"share_alert_at"`
}

type automationRequest struct {
	Action          string         `json:"action"`
	Version         string         `json:"version"`
	OperationID     string         `json:"operation_id"`
	Weight          int            `json:"weight"`
	Target          int            `json:"target"`
	Baseline        int            `json:"baseline"`
	End             int64          `json:"end"`
	Minutes         int            `json:"minutes"`
	TrialDraws5m    int64          `json:"trial_draws_5m,omitempty"`
	Requests        int            `json:"requests"`
	Failed          int            `json:"failed"`
	Limited         int            `json:"limited"`
	Hard            bool           `json:"hard"`
	Emergency       bool           `json:"emergency"`
	HealthySeconds  int64          `json:"healthy_seconds"`
	HealthyIDs      []int          `json:"healthy_ids"`
	HealthyVersions map[int]string `json:"healthy_versions"`
}

func automationNumber(info map[string]any, key string) int64 {
	s, _ := info[key].(string)
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func automationSnapshot(ch *model.Channel, g model.SupplierGrant, synced, mayStop bool) automationRow {
	info := ch.GetOtherInfo()
	r := automationRow{ID: ch.Id, Owner: ch.OwnerUserID, Status: ch.Status, Weight: ch.GetWeight(), Priority: ch.GetPriority(),
		Approved: automationNumber(info, "supplier_launch_at"), Cap: 1000, SyncReady: synced}
	r.Phase, _ = info["automation_state"].(string)
	r.OperationID, _ = info["automation_operation"].(string)
	r.Reason, _ = info["automation_reason"].(string)
	r.Baseline = int(automationNumber(info, "automation_baseline"))
	r.PreviousWeight = int(automationNumber(info, "automation_previous"))
	r.ChangedAt = max(automationNumber(info, "automation_changed"), automationNumber(info, "supplier_changed_at"))
	r.NextProbeAt = automationNumber(info, "cooldown_until")
	r.Probes = int(automationNumber(info, "automation_probes"))
	r.lastProbeAt = automationNumber(info, "automation_probe_success_at")
	// A past successful probe cannot authorize a restart indefinitely. Leave
	// the original due time intact so expired evidence can be collected anew.
	r.expireProbes(time.Now().Unix())
	r.CooldownStep = int(automationNumber(info, "automation_step"))
	r.Retry = info["automation_retry"] == "1"
	r.ExtendedTrial = r.Phase == "trial" && !r.Retry && info["automation_extended_trial"] == "1"
	r.ShareAlertAt = automationNumber(info, "share_alert_at")
	if r.Approved == 0 {
		r.Approved = ch.OwnedApprovedAt
	}
	if r.Approved > 0 {
		r.GuardUntil = (r.Approved+59)/60*60 + 600
	}
	r.QuotaPool, r.KeyPool = service.AutomationPools(ch)
	if r.Owner != 0 {
		r.Cap = g.MaxWeight
	}
	// Track changes to credentials and every routing input. Deliberately omit
	// transient health timings, usage counters and polling cursors.
	payload, _ := common.Marshal([]any{ch.Id, ch.OwnerUserID, ch.Type, ch.Key, ch.Group, ch.Models, ch.GetPriority(), ch.BaseURL, ch.ModelMapping,
		ch.Setting, ch.OtherSettings, ch.Other, ch.HeaderOverride, ch.ParamOverride, ch.OpenAIOrganization, ch.StatusCodeMapping,
		ch.PlatformBlocked, ch.OwnedApprovedAt, ch.ChannelInfo.IsMultiKey, g.Revision})
	r.CredentialVersion = common.HmacSha256("v7/config/"+string(payload), common.CryptoSecret)
	state := []any{r.CredentialVersion, r.Weight, r.Status, r.OperationID, r.Phase, r.ChangedAt, r.Approved, info["status_time"]}
	if revision, exists := info["supplier_config_version"]; exists {
		state = append(state, revision)
	}
	version, _ := common.Marshal(state)
	r.Version = common.HmacSha256("v7/state/"+string(version), common.CryptoSecret)
	// Return only fixed reason codes. Credentials, upstream addresses and
	// other group names are never included in this diagnostic.
	switch {
	case ch.ChannelInfo.IsMultiKey:
		r.IneligibleReason = "multi_key"
	case !slices.Equal(ch.GetGroups(), []string{skuRecoveryGroup}):
		r.IneligibleReason = "multi_group"
	case !slices.Equal(ch.GetModels(), []string{skuRecoveryModel}):
		r.IneligibleReason = "multi_model"
	case r.Weight <= 0 || r.Weight > 1000:
		r.IneligibleReason = "weight"
	case ch.PlatformBlocked:
		r.IneligibleReason = "blocked"
	case info[model.SKU429RecoveryLeaseKey] != nil:
		r.IneligibleReason = "lease"
	case r.QuotaPool == "":
		r.IneligibleReason = "upstream"
	case r.Owner != 0 && (ch.OwnedApprovedAt <= 0 || !supplierRouteAuthorized(g, ch) || !supplierBillingReady(ch)):
		r.IneligibleReason = "unauthorized"
	case r.Status != common.ChannelStatusEnabled && !(r.Status == common.ChannelStatusManuallyDisabled && r.Phase == "isolated"):
		r.IneligibleReason = "disabled"
	}
	// A manual config change invalidates the old recovery authority even after
	// a laptop restart. A root operator can explicitly release that hold.
	if r.Phase != "" && (info["automation_binding"] != r.CredentialVersion || int(automationNumber(info, "automation_weight")) != r.Weight ||
		int(automationNumber(info, "automation_status")) != r.Status) {
		r.IneligibleReason = "changed"
	}
	r.Eligible = r.IneligibleReason == ""
	// A restriction on future probes does not invalidate a healthy peer's
	// current weight or make it impossible to withdraw traffic from the pool.
	r.ProbeIneligibleReason = supplierStreamProbeIssue(ch)
	r.Probeable = r.ProbeIneligibleReason == ""
	r.CanStop = r.Eligible && mayStop
	return r
}

func automationRows(tx *gorm.DB, channels []model.Channel) ([]automationRow, error) {
	synced, err := model.ChannelSyncReady(tx)
	if err != nil {
		return nil, err
	}
	mayStop := service.AutomationMayWithdraw(skuRecoveryModel)
	guards, err := model.SupplierGuardWindows(tx, channels)
	if err != nil {
		return nil, err
	}
	grants := make(map[int]model.SupplierGrant)
	var ownerIDs []int
	for i := range channels {
		owner := channels[i].OwnerUserID
		if _, exists := grants[owner]; owner > 0 && !exists {
			grants[owner] = model.SupplierGrant{}
			ownerIDs = append(ownerIDs, owner)
		}
	}
	if len(ownerIDs) > 0 {
		var active []model.SupplierGrant
		owners := tx.Model(&model.User{}).Select("id").Where("id IN ? AND status = ? AND role = ?", ownerIDs, common.UserStatusEnabled, common.RoleChannelAdminUser)
		if err := tx.Where("owner_user_id IN (?) AND enabled = ?", owners, true).Find(&active).Error; err != nil {
			return nil, err
		}
		for _, g := range active {
			grants[g.OwnerUserID] = g
		}
	}
	rows := make([]automationRow, 0, len(channels))
	for i := range channels {
		ch := &channels[i]
		if !slices.Contains(ch.GetGroups(), skuRecoveryGroup) || !slices.Contains(ch.GetModels(), skuRecoveryModel) {
			continue
		}
		owner := ch.OwnerUserID
		row := automationSnapshot(ch, grants[owner], synced, mayStop)
		row.GuardUntil = max(row.GuardUntil, guards[ch.Id])
		rows = append(rows, row)
	}
	return rows, nil
}

func GetChannelAutomation(c *gin.Context) {
	tx := model.DB.WithContext(c.Request.Context())
	channels, err := model.AutomationPool(tx, skuRecoveryGroup, false)
	if err != nil {
		writeSKURecoveryError(c, err)
		return
	}
	rows, err := automationRows(tx, channels)
	if err != nil {
		writeSKURecoveryError(c, err)
		return
	}
	// One indexed scan for all priorities. POST still rechecks both limits
	// against locked rows. Snapshot timing is advisory, never authority.
	var prior []model.AutomationTransfer
	if err := tx.Select("priority", "at", "window_end").Where("at > ? AND regular = ?", time.Now().Unix()-300, true).Find(&prior).Error; err != nil {
		writeSKURecoveryError(c, err)
		return
	}
	latest := make(map[int64]model.AutomationTransfer)
	for _, entry := range prior {
		prev := latest[entry.Priority]
		prev.At = max(prev.At, entry.At)
		prev.WindowEnd = max(prev.WindowEnd, entry.WindowEnd)
		latest[entry.Priority] = prev
	}
	allowed := canExecuteAutomation(c)
	for i := range rows {
		rows[i].CanExecute = allowed
		if prev, ok := latest[rows[i].Priority]; ok {
			rows[i].RegularAfter = prev.At + 60
			rows[i].RegularEnd = prev.WindowEnd
		}
	}
	c.Header("Cache-Control", "no-store")
	common.ApiSuccess(c, rows)
}

func canExecuteAutomation(c *gin.Context) bool {
	if !model.ChannelAutomationEnabled() || !c.GetBool("use_access_token") || c.GetBool("access_token_legacy") {
		return false
	}
	for _, p := range []authz.Permission{authz.ChannelRead, authz.ChannelWrite, authz.ChannelOperate} {
		if !authz.Can(c.GetInt("id"), c.GetInt("role"), p) || !service.AccessTokenScopeGranted(c.GetStringSlice("access_token_scopes"), service.AccessTokenScopeOf(p)) {
			return false
		}
	}
	return true
}

func (q automationRequest) valid(now int64) bool {
	return skuRecoveryLeasePattern.MatchString(q.OperationID) && len(q.Version) == 64 && q.Weight > 0 && q.Weight <= 1000 &&
		q.Target >= 0 && q.Target <= 1000 && q.Baseline >= 0 && q.Baseline <= 1000 && q.End%60 == 0 && q.End <= now && now-q.End <= 180 &&
		q.HealthySeconds >= 0 && q.Minutes >= 0 && q.Minutes <= 30 && q.Requests >= 0 && q.Requests <= 100000000 && q.Failed >= q.Limited &&
		(q.TrialDraws5m == 0 || q.Action == "trial" && q.TrialDraws5m > 0 && q.TrialDraws5m <= 500000000) &&
		q.Failed <= q.Requests && q.Limited >= 0 && len(q.HealthyIDs) <= 1000 && len(q.HealthyVersions) == len(q.HealthyIDs)
}

func loadAutomationTarget(c *gin.Context, id int, q automationRequest) (*model.Channel, error) {
	tx := model.DB.WithContext(c.Request.Context())
	var ch model.Channel
	if err := tx.Take(&ch, id).Error; err != nil {
		return nil, err
	}
	rows, err := automationRows(tx, []model.Channel{ch})
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 || !rows[0].Eligible || rows[0].Version != q.Version || (!rows[0].SyncReady && !q.urgent(rows[0])) || q.Weight != rows[0].Weight {
		return nil, errSKURecoveryConflict
	}
	if ch.OwnerUserID != 0 {
		grant, err := model.ReadSupplierGrant(tx, ch.OwnerUserID)
		if err != nil {
			return nil, err
		}
		if validateSupplierRoute(c.Request.Context(), grant, &ch) != nil {
			return nil, errSKURecoveryConflict
		}
	}
	if q.Action == "probe" && !rows[0].canProbe(time.Now().Unix()) {
		return nil, errSKURecoveryConflict
	}
	return &ch, nil
}

// A successful write is coupled to its audit entry, receipt, ability rows and
// channel sync task. Probing must run before taking any database lock.
func ApplyChannelAutomation(c *gin.Context) {
	if !canExecuteAutomation(c) {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	var q automationRequest
	if err != nil || id < 1 || c.ContentType() != gin.MIMEJSON || common.DecodeJsonBody(http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10), &q) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	if q.Baseline < 0 {
		writeSKURecoveryError(c, errSKURecoveryConflict)
		return
	}
	if !q.valid(time.Now().Unix()) {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	target, err := loadAutomationTarget(c, id, q)
	if err != nil {
		writeSKURecoveryError(c, err)
		return
	}
	var probeErr error
	if q.Action == "probe" {
		probeErr = probeSupplierStream(c.Request.Context(), target)
	}
	var result automationRow
	var disabled bool
	// Lock the actor and the owner's grant authority first, then the pool in
	// ID order. Locking different targets before the pool can deadlock two
	// emergency withdrawals running on different dashboard instances.
	err = model.OwnedChannelTransaction(c.Request.Context(), target.OwnerUserID, 0, func(tx *gorm.DB, _ *model.Channel) error {
		if err := validateAutomationWriter(tx, c); err != nil {
			return err
		}
		channels, err := model.AutomationPool(tx, skuRecoveryGroup, true)
		if err != nil {
			return err
		}
		pos := slices.IndexFunc(channels, func(ch model.Channel) bool { return ch.Id == id })
		if pos < 0 || channels[pos].OwnerUserID != target.OwnerUserID {
			return errSKURecoveryConflict
		}
		ch := &channels[pos]
		rows, err := automationRows(tx, channels)
		if err != nil {
			return err
		}
		idx := slices.IndexFunc(rows, func(r automationRow) bool { return r.ID == id })
		if idx < 0 {
			return errSKURecoveryConflict
		}
		row := rows[idx]
		now := time.Now().Unix()
		if !row.Eligible || (!row.SyncReady && !q.urgent(row)) || row.Version != q.Version || row.Weight != q.Weight || !q.valid(now) || q.End <= row.ChangedAt {
			return errSKURecoveryConflict
		}
		if err := verifyAutomationAbilities(tx, map[int]automationRow{id: row}); err != nil {
			return err
		}
		before := *ch
		if err := q.transition(tx, ch, row, rows, now, probeErr); err != nil {
			return err
		}
		disabled = before.Status == common.ChannelStatusEnabled && ch.Status != common.ChannelStatusEnabled
		if err := saveAutomation(c, tx, &before, ch, q.Action, q); err != nil {
			return err
		}
		rowAfter, err := automationRows(tx, []model.Channel{*ch})
		if err != nil {
			return err
		}
		if len(rowAfter) != 1 {
			return errSKURecoveryConflict
		}
		result = rowAfter[0]
		return nil
	})
	if err != nil {
		writeSKURecoveryError(c, err)
		return
	}
	if q.Action != "probe" && q.Action != "finish" {
		model.InitChannelCache()
	}
	if disabled {
		closeActiveChannelWebSockets([]int{id})
	}
	markAuditLogged(c)
	common.ApiSuccess(c, result)
}

func saveAutomation(c *gin.Context, tx *gorm.DB, before, ch *model.Channel, action string, q automationRequest) error {
	if err := tx.Model(ch).Select("status", "weight", "other_info").Updates(ch).Error; err != nil {
		return err
	}
	if before.Status != ch.Status || before.GetWeight() != ch.GetWeight() {
		if err := ch.UpdateAbilities(tx); err != nil {
			return err
		}
		if err := model.BumpChannelSyncInTx(tx); err != nil {
			return err
		}
	}
	return model.WriteChannelAudit(tx, c, model.AuditLog{
		ChannelID: ch.Id, UserId: c.GetInt("id"), Username: c.GetString("username"), ActorRole: c.GetInt("role"), Category: model.AuditCategoryOperation,
		Action: "channel.status_update", Status: 200, Success: true, Content: "SKU-5648 routing automation: " + action,
		Other: model.AuditOther{Op: &model.AuditOperation{Action: "channel.status_update", Params: model.AuditFields{
			"id": ch.Id, "operation": action, "operation_id": q.OperationID, "old_weight": before.GetWeight(), "weight": ch.GetWeight(),
			"old_status": before.Status, "status": ch.Status, "window_end": q.End, "requests": q.Requests, "failed": q.Failed, "limited": q.Limited,
			"hard": q.Hard, "minutes": q.Minutes, "state": ch.GetOtherInfo()["automation_state"], "reason": ch.GetOtherInfo()["automation_reason"],
		}}, AdminInfo: auditOperatorInfo(c)}})
}

func ClearChannelAutomation(c *gin.Context) {
	var req service.AutomationClearContext
	id, err := strconv.Atoi(c.Param("id"))
	if c.GetInt("role") != common.RoleRootUser || c.GetBool("access_token_legacy") {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	if err != nil || id <= 0 || c.ContentType() != gin.MIMEJSON || common.DecodeJsonBody(http.MaxBytesReader(c.Writer, c.Request.Body, 4096), &req) != nil ||
		(req.ChannelID != 0 && req.ChannelID != id) || !skuRecoveryLeasePattern.MatchString(req.OperationID) {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	req.ChannelID = id
	identity, ok := rootChannelMutationIdentity(c, service.VerificationScopeAutomationClear, req)
	if !ok {
		return
	}
	err = model.AuthorizedChannelTransaction(c.Request.Context(), 0, id, func(tx *gorm.DB) error {
		if c.GetBool("use_access_token") {
			if !model.RootChannelAccess(tx, c, "channel:sensitive_write", true) {
				return model.ErrChannelWeightForbidden
			}
		} else {
			var actor model.User
			if model.ValidateAuthSessionWithTx(tx, identity) != nil ||
				tx.Select("id", "role").Take(&actor, identity.UserID).Error != nil || actor.Role != common.RoleRootUser {
				return errSKURecoveryConflict
			}
		}
		return nil
	}, func(tx *gorm.DB, ch *model.Channel) error {
		before := *ch
		info := ch.GetOtherInfo()
		if info["automation_operation"] != req.OperationID || !model.HasActiveChannelAutomation(info) {
			return errSKURecoveryConflict
		}
		model.CancelChannelAutomation(info)
		ch.SetOtherInfo(info)
		return saveAutomation(c, tx, &before, ch, "clear", automationRequest{OperationID: req.OperationID})
	})
	if errors.Is(err, model.ErrChannelWeightForbidden) {
		writeChannelWeightError(c, err)
		return
	}
	if err != nil {
		writeSKURecoveryError(c, err)
		return
	}
	markAuditLogged(c)
	common.ApiSuccess(c, gin.H{"changed": true})
}

func (q automationRequest) urgent(r automationRow) bool {
	return (q.Action == "brake" || q.Action == "pause") && (q.Hard || q.End <= r.GuardUntil && r.Approved > 0)
}

// The upstream probe may have taken long enough for the operator or token
// to be revoked. Re-read both under the same locks as the write.
func validateAutomationWriter(tx *gorm.DB, c *gin.Context) error {
	identity, ok := middleware.GetStepUpIdentity(c)
	if !ok || identity.UserID != c.GetInt("id") {
		return errSKURecoveryConflict
	}
	id, ok := model.ParseAccessTokenSessionID(identity.SessionID)
	if !ok || model.ValidateAuthSessionWithTx(tx, identity) != nil {
		return errSKURecoveryConflict
	}
	var actor model.User
	var token model.UserAccessToken
	if tx.Select("id", "role").Take(&actor, identity.UserID).Error != nil || actor.Role != c.GetInt("role") ||
		tx.Where("user_id = ?", identity.UserID).Take(&token, id).Error != nil {
		return errSKURecoveryConflict
	}
	scopes := token.GetScopes()
	for _, p := range []authz.Permission{authz.ChannelRead, authz.ChannelWrite, authz.ChannelOperate} {
		if !service.AccessTokenScopeGranted(scopes, service.AccessTokenScopeOf(p)) || !authz.Can(actor.Id, actor.Role, p) {
			return errSKURecoveryConflict
		}
	}
	return nil
}
