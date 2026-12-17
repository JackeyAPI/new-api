package controller

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Start from an allowlist: a duplicate must never inherit platform-defined
// prompts, plugin credentials, route admission, billing or automation history.
func supplierCopyDraft(src *model.Channel, suffix string) (*model.Channel, error) {
	if src.PlatformBlocked {
		return nil, errSupplierPlatformBlocked
	}
	name := strings.TrimSpace(src.Name + suffix)
	if !src.SupportsOwnedChannelAPIKeys() || name == "" || utf8.RuneCountInString(name) > 100 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return nil, common.NewMessage("Invalid parameters")
	}
	dst := &model.Channel{
		Name: name, OwnerUserID: src.OwnerUserID, Type: src.Type, BaseURL: src.BaseURL,
		Key: src.Key, Models: src.Models, Tag: src.Tag, Remark: src.Remark, ChannelInfo: src.ChannelInfo,
		Status: common.ChannelStatusManuallyDisabled, CreatedTime: common.GetTimestamp(),
		Weight: common.GetPointer(uint(0)), Priority: common.GetPointer(int64(1)),
	}
	dst.ChannelInfo.MultiKeyDisabledReason = nil
	dst.ChannelInfo.MultiKeyPollingIndex = 0
	if src.TestModel != nil && slices.Contains(src.GetModels(), *src.TestModel) {
		dst.TestModel = src.TestModel
	}
	if aliases, err := supplierDeploymentAliases(src, src.GetModelMapping()); err != nil {
		return nil, err
	} else if aliases != "" {
		dst.ModelMapping = &aliases
	}
	if cloud := ownedCloudConfig(src); cloud != nil {
		if err := setOwnedCloudOptions(dst, cloud); err != nil {
			return nil, err
		}
	}
	advanced, err := readOwnedAdvancedCustom(src)
	if err != nil {
		return nil, err
	}
	if advanced != nil {
		if err := setOwnedAdvancedCustom(dst, advanced); err != nil {
			return nil, err
		}
	}
	if err := validateOwnedCloudChannel(dst, dst.GetKeys(), false); err != nil {
		return nil, err
	}
	if proxy := supplierProxy(src); supplierProvided(src, supplierProxyProof, &proxy) {
		if err := applySupplierBindings(dst, nil, &proxy); err != nil {
			return nil, err
		}
	}
	dst.AutoBan = src.AutoBan
	if src.StatusCodeMapping != nil {
		if v, err := cleanSupplierOption(src.StatusCodeMapping, 1024, supplierErrorMapping); err == nil {
			dst.StatusCodeMapping = v
		}
	}
	copySupplierProofs(src, dst)
	return dst, nil
}

func SupplierCopyChannel(c *gin.Context) {
	ch, ok := supplierByID(c, true)
	if !ok {
		return
	}
	identity, ok := middleware.GetStepUpIdentity(c)
	if !ok {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}
	ctx := c.Request.Context()
	draft, err := supplierCopyDraft(ch, c.DefaultQuery("suffix", "_copy"))
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if service.ValidateOwnedChannelBaseURL(ctx, draft.GetBaseURL()) != nil {
		common.ApiErrorT(c, "Invalid base URL")
		return
	}
	// Revalidate the original supplier's proxy before insertion, outside
	// transaction locks. Runtime transports independently recheck each dial.
	if proxy := supplierProxy(draft); proxy != "" && (proxy != supplierProxy(ch) || !supplierProvided(ch, supplierProxyProof, &proxy) || service.ValidateOwnedChannelProxy(ctx, proxy) != nil) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	var id int
	err = model.OwnedChannelTransaction(ctx, ch.OwnerUserID, ch.Id, func(tx *gorm.DB, current *model.Channel) error {
		if err := model.ValidateSupplierWriter(tx, ch.OwnerUserID, identity); err != nil {
			return err
		}
		if current.PlatformBlocked {
			return errSupplierPlatformBlocked
		}
		if !ownedVerificationMatches(ch, current) {
			return model.ErrChannelWeightConflict
		}
		// Avoid the embedded model's default group. As with supplier creation,
		// only the normal grant-checked launch path can ever add abilities.
		emptyGroup := ""
		row := struct {
			model.Channel `gorm:"embedded"`
			ExplicitGroup *string `gorm:"column:group"`
		}{Channel: *draft, ExplicitGroup: &emptyGroup}
		if err := tx.Table("channels").Create(&row).Error; err != nil {
			return err
		}
		id = row.Id
		if err := writeOwnedAudit(c, tx, &row.Channel, "channel.copy", "copy", model.AuditFields{"sourceId": ch.Id}, ownedAuditSnapshot(&row.Channel)); err != nil {
			return err
		}
		return model.BumpChannelSyncInTx(tx)
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	markAuditLogged(c)
	model.InitChannelCache()
	common.ApiSuccess(c, gin.H{"id": id})
}

func supplierBalanceClient(ctx context.Context, client *http.Client) *http.Client {
	if testing.Testing() {
		if rt, ok := ctx.Value(OwnedProbeTransportKey{}).(http.RoundTripper); ok {
			cp := *client
			cp.Transport = rt
			return &cp
		}
	}
	return client
}

var (
	errSupplierMultiKeyBalance    = common.NewMessage("Multi-key channels do not support balance queries")
	errSupplierUnsupportedBalance = common.NewMessage("Not implemented yet")
)

func querySupplierBalance(ctx context.Context, ch *model.Channel) (float64, error) {
	if ch.OwnerUserID <= 0 {
		return 0, gorm.ErrRecordNotFound
	}
	if ch.ChannelInfo.IsMultiKey {
		return 0, errSupplierMultiKeyBalance
	}
	cost := 1
	var fetch func(context.Context, *model.Channel) (float64, error)
	switch ch.Type {
	case constant.ChannelTypeOpenAI:
		cost = 2
		fetch = func(ctx context.Context, ch *model.Channel) (float64, error) {
			return queryChannelOpenAIBalance(ctx, ch, strings.TrimRight(ch.GetBaseURL(), "/"), true)
		}
	case constant.ChannelTypeNewAPI:
		cost, fetch = 2, queryChannelNewAPIBalance
	case constant.ChannelTypeDeepSeek:
		fetch = queryChannelDeepSeekBalance
	case constant.ChannelTypeSub2API:
		fetch = queryChannelSub2APIBalance
	default:
		return 0, errSupplierUnsupportedBalance
	}
	// GetSetting repairs malformed legacy settings as a side effect. Reject
	// them before any upstream request rather than modifying the live row.
	if ch.Setting != nil && *ch.Setting != "" && common.UnmarshalJsonStr(*ch.Setting, &dto.ChannelSettings{}) != nil {
		return 0, common.NewMessage("Invalid parameters")
	}
	if err := middleware.ReserveOwnedProbeRequests(ctx, ch.OwnerUserID, cost); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if service.ValidateOwnedChannelBaseURL(ctx, ch.GetBaseURL()) != nil {
		return 0, common.NewMessage("Invalid base URL")
	}
	amount, err := fetch(ctx, ch)
	if err != nil || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return 0, common.NewMessage("Balance update failed")
	}
	return amount, nil
}

// Never hold DB locks while dialing an upstream. Discard stale observations
// if the owner, credential, grant-bearing token, or configuration changed.
func storeSupplierObservation(ctx context.Context, identity model.AuthSessionIdentity, ch *model.Channel, elapsed int, balance *float64) error {
	return model.OwnedChannelTransaction(ctx, ch.OwnerUserID, ch.Id, func(tx *gorm.DB, current *model.Channel) error {
		if err := model.ValidateSupplierWriter(tx, ch.OwnerUserID, identity); err != nil {
			return err
		}
		if !ownedVerificationMatches(ch, current) {
			return model.ErrChannelWeightConflict
		}
		updates := map[string]any{"test_time": common.GetTimestamp(), "response_time": elapsed}
		if balance != nil {
			info := make(map[string]common.RawMessage)
			if current.OtherInfo != "" {
				if err := common.UnmarshalJsonStr(current.OtherInfo, &info); err != nil || info == nil {
					return common.NewMessage("Failed to update channel")
				}
			}
			detail, err := common.Marshal(supplierBalanceDetail(*balance))
			if err != nil {
				return err
			}
			info["balance_detail"] = detail
			raw, err := common.Marshal(info)
			if err != nil {
				return err
			}
			updates = map[string]any{"balance": *balance, "balance_updated_time": common.GetTimestamp(), "other_info": string(raw)}
		}
		return tx.Model(current).Where("owner_user_id = ?", ch.OwnerUserID).Updates(updates).Error
	})
}

func supplierBalanceDetail(amount float64) gin.H {
	return gin.H{"amount": amount, "currency": "USD", "unlimited": false, "windows": []any{}}
}

func supplierRefreshBalance(ctx context.Context, identity model.AuthSessionIdentity, ch *model.Channel) (float64, error) {
	amount, err := querySupplierBalance(ctx, ch)
	if err != nil {
		return 0, err
	}
	return amount, storeSupplierObservation(ctx, identity, ch, 0, &amount)
}

// Recheck the requesting user and credential before every outbound operation.
// The completion path checks them again before storing any measurement.
func supplierOperationChannel(ctx context.Context, identity model.AuthSessionIdentity, id int) (*model.Channel, error) {
	if identity.UserID <= 0 || id <= 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var ch *model.Channel
	err := model.OwnedChannelTransaction(ctx, identity.UserID, id, func(tx *gorm.DB, current *model.Channel) error {
		if err := model.ValidateSupplierWriter(tx, identity.UserID, identity); err != nil {
			return err
		}
		ch = current
		return nil
	})
	return ch, err
}

func SupplierUpdateChannelBalance(c *gin.Context) {
	identity, ok := middleware.GetStepUpIdentity(c)
	if !ok || identity.UserID != c.GetInt("id") {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		writeOwnedChannelMutationError(c, gorm.ErrRecordNotFound)
		return
	}
	ch, err := supplierOperationChannel(c.Request.Context(), identity, id)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if !middleware.AllowOwnedChannelProbe(c) {
		return
	}
	amount, err := supplierRefreshBalance(c.Request.Context(), identity, ch)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "balance": amount, "balance_detail": supplierBalanceDetail(amount)})
}

// Supplier batches have their own handlers and per-owner deduplication keys.
// They cannot enqueue, observe or join the platform's all-channel jobs.
type supplierOperation string

const (
	supplierTests    supplierOperation = "supplier_channel_test"
	supplierBalances supplierOperation = "supplier_channel_balance"
)

func init() {
	service.RegisterSystemTaskHandler(supplierTests)
	service.RegisterSystemTaskHandler(supplierBalances)
}

func (op supplierOperation) Type() string { return string(op) }

// Bound a single owner's hold on the shared per-type task lease. The
// runner applies this deadline to the worker and its lease heartbeat.
func (supplierOperation) ExecutionTimeout() time.Duration { return 30 * time.Minute }

type supplierOpsPayload struct {
	OwnerID        int    `json:"owner_id"`
	TokenID        int    `json:"token_id,omitempty"`
	AuthVersion    int64  `json:"auth_version"`
	SessionVersion int64  `json:"session_version,omitempty"`
	SessionRef     string `json:"session_ref,omitempty"`
}

// Task payloads are visible to platform operators. Bind to one login without
// putting a session identifier, JWT or refresh secret in the task or logs.
func (p supplierOpsPayload) sessionRef(op supplierOperation, taskID, sid string) string {
	return common.GenerateHMAC(fmt.Sprintf("supplier-task/v1/%s/%s/%d/%d/%d/%s", op, taskID, p.OwnerID, p.AuthVersion, p.SessionVersion, sid))
}

func (p supplierOpsPayload) origin(ctx context.Context, op supplierOperation, taskID string) (model.AuthSessionIdentity, error) {
	identity := model.AuthSessionIdentity{UserID: p.OwnerID, UserAuthVersion: p.AuthVersion}
	if p.OwnerID <= 0 || p.AuthVersion <= 0 || taskID == "" {
		return identity, model.ErrUserSessionInactive
	}
	// Existing queued API jobs contain only the token's database ID.
	if p.TokenID > 0 && p.SessionRef == "" && p.SessionVersion == 0 {
		identity.SessionID = model.AccessTokenSessionID(p.TokenID)
		identity.SessionVersion = model.AccessTokenSessionVersion
		return identity, nil
	}
	if p.TokenID != 0 || p.SessionRef == "" || p.SessionVersion <= 0 || common.CryptoSecret == "" {
		return identity, model.ErrUserSessionInactive
	}
	var candidates []string
	err := model.DB.WithContext(ctx).Model(&model.UserSession{}).
		Where("user_id = ? AND status = ? AND revoked_at = 0 AND expires_at > ?", p.OwnerID, model.UserSessionStatusActive, common.GetTimestamp()).
		Where("user_auth_version = ? AND version = ?", p.AuthVersion, p.SessionVersion).
		Pluck("sid", &candidates).Error
	if err != nil {
		return identity, err
	}
	for _, sid := range candidates {
		if hmac.Equal([]byte(p.sessionRef(op, taskID, sid)), []byte(p.SessionRef)) {
			identity.SessionID = sid
			identity.SessionVersion = p.SessionVersion
			return identity, nil
		}
	}
	return identity, model.ErrUserSessionInactive
}

func SupplierTestAllChannels(c *gin.Context)          { supplierTests.enqueue(c) }
func SupplierUpdateAllChannelsBalance(c *gin.Context) { supplierBalances.enqueue(c) }
func SupplierGetChannelBalanceTask(c *gin.Context)    { supplierBalances.progress(c) }
func SupplierGetChannelTestTask(c *gin.Context)       { supplierTests.progress(c) }

func (op supplierOperation) enqueue(c *gin.Context) {
	identity, ok := middleware.GetStepUpIdentity(c)
	tokenID, pat := model.ParseAccessTokenSessionID(identity.SessionID)
	owner := c.GetInt("id")
	if !ok || owner <= 0 || identity.UserID != owner || !pat && (c.Request.Method != http.MethodPost || common.CryptoSecret == "") {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}
	if !middleware.AllowOwnedChannelProbe(c) {
		return
	}
	key := op.Type() + ":" + strconv.Itoa(owner)
	var task model.SystemTask
	created := false
	err := model.OwnedChannelTransaction(c.Request.Context(), owner, 0, func(tx *gorm.DB, _ *model.Channel) error {
		if err := model.ValidateSupplierWriter(tx, owner, identity); err != nil {
			return err
		}
		if err := tx.Where("active_key = ? AND type = ?", key, op.Type()).Limit(1).Find(&task).Error; err != nil || task.ID != 0 {
			return err
		}
		id, err := model.GenerateSystemTaskID()
		if err != nil {
			return err
		}
		actor := supplierOpsPayload{OwnerID: owner, TokenID: tokenID, AuthVersion: identity.UserAuthVersion}
		if !pat {
			actor.SessionVersion = identity.SessionVersion
			actor.SessionRef = actor.sessionRef(op, id, identity.SessionID)
		}
		payload, err := common.Marshal(actor)
		if err != nil {
			return err
		}
		task = model.SystemTask{TaskID: id, Type: op.Type(), Status: model.SystemTaskStatusPending, ActiveKey: &key, Payload: string(payload)}
		created = true
		return tx.Create(&task).Error
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if created {
		// Other nodes still discover committed tasks via the idle poll.
		service.NotifySystemTaskRunner()
	}
	data := gin.H{"task_id": task.TaskID, "status": task.Status}
	if op == supplierBalances {
		data["started"] = created
		if created {
			common.ApiSuccessT(c, "Balance update started in the background", data)
		} else {
			common.ApiSuccessT(c, "A balance update is already running", data)
		}
		return
	}
	if !created {
		data["type"] = task.Type
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("A channel test task is already running or queued. Cannot start this manual task"), gin.H{"data": data})
		return
	}
	common.ApiSuccess(c, data)
}

func (op supplierOperation) progress(c *gin.Context) {
	task, err := model.GetSystemTaskByTaskID(c.Param("task_id"))
	var p supplierOpsPayload
	if err != nil || task == nil || task.Type != op.Type() || task.DecodePayload(&p) != nil || p.OwnerID <= 0 || p.OwnerID != c.GetInt("id") {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
		return
	}
	resp := task.ToResponse()
	common.ApiSuccess(c, gin.H{"task_id": resp.TaskID, "status": resp.Status, "state": resp.State, "error": resp.Error, "result": resp.Result})
}

// Channel counts are distinct from the key/endpoint checks inside a channel.
// A partially checked channel must never be persisted as healthy. Omit keys,
// upstream errors, and per-check payloads from the durable task state.
type supplierOperationSummary struct {
	Queried    int               `json:"queried"`
	Succeeded  int               `json:"succeeded"`
	Failed     int               `json:"failed"`
	Skipped    int               `json:"skipped"`
	FailedIDs  []int             `json:"failed_ids"`
	SkippedIDs []int             `json:"skipped_ids"`
	Truncated  bool              `json:"truncated"`
	Reasons    map[string]int    `json:"reasons"`
	Checks     *ownedProbeCounts `json:"checks,omitempty"`
}

func (s *supplierOperationSummary) recordProbe(id int, result ownedConnectivityResult) {
	s.Checks.Total += result.Total
	s.Checks.Succeeded += result.Succeeded
	s.Checks.Failed += result.Failed
	s.Checks.Skipped += result.Skipped
	if result.Succeeded+result.Failed > 0 {
		s.Queried++
	}
	switch {
	case result.Failed > 0:
		s.failure(id, result.ErrorCode)
	case result.Skipped > 0 || result.ErrorCode != "" || result.Succeeded == 0:
		s.skip(id, result.ErrorCode)
	default:
		s.Succeeded++
	}
}

func (s *supplierOperationSummary) recordBalance(id int, err error, browser bool) {
	// Legacy API jobs count every balance attempt. The browser distinguishes
	// channels for which the adapter or the local budget prevented a query.
	if browser {
		if errors.Is(err, errSupplierMultiKeyBalance) || errors.Is(err, errSupplierUnsupportedBalance) {
			s.skip(id, "unsupported")
			return
		}
		if reason := localProbeDeferral(err); reason != "" {
			s.skip(id, reason)
			return
		}
	}
	s.Queried++
	if err != nil {
		s.failure(id, "")
		return
	}
	s.Succeeded++
}

func (s *supplierOperationSummary) failure(id int, reason string) {
	s.Failed++
	if reason != "" {
		s.Reasons[reason]++
	}
	if len(s.FailedIDs) < 256 {
		s.FailedIDs = append(s.FailedIDs, id)
	} else {
		s.Truncated = true
	}
}

func (s *supplierOperationSummary) skip(id int, reason string) {
	s.Skipped++
	if reason != "" {
		s.Reasons[reason]++
	}
	if len(s.SkippedIDs) < 256 {
		s.SkippedIDs = append(s.SkippedIDs, id)
	} else {
		s.Truncated = true
	}
}

// A fast first wave can advance the first read. If a periodic read already
// started, the first follow-up waits for a fresh read at the next slot.
// All workers share the same one-read-per-second budget for the entire job.
type supplierJobCheckpoint struct{}

func watchSupplierJob(parent context.Context, active func(context.Context) bool) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	check := func() {
		readCtx, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		if !active(readCtx) {
			cancel()
		}
	}
	requested, checked := make(chan struct{}), make(chan struct{})
	request := sync.OnceFunc(func() { close(requested) })
	first := func() error {
		request()
		select {
		case <-ctx.Done():
		case <-checked:
		}
		// Cancellation reaches the job before all its descendants. Return
		// the job's decision directly, even if a worker context still looks live.
		return ctx.Err()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
			return
		case <-requested:
		case <-time.After(time.Second):
		}
		pending := requested
		for ctx.Err() == nil {
			// Inspect the checkpoint BEFORE starting the read. A credential
			// check from before the first wave finished cannot release it.
			select {
			case <-pending:
				check()
				close(checked)
				pending = nil
			default:
				check()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
	return context.WithValue(ctx, supplierJobCheckpoint{}, first), func() {
		cancel()
		<-done
	}
}

// A missing owner, a revoked credential and a missing channel can all yield
// ErrRecordNotFound. Only skip an ID which vanished from a still-valid owner.
func supplierSnapshotMemberGone(ctx context.Context, identity model.AuthSessionIdentity, id int) bool {
	var count int64
	err := model.OwnedChannelTransaction(ctx, identity.UserID, 0, func(tx *gorm.DB, _ *model.Channel) error {
		if err := model.ValidateSupplierWriter(tx, identity.UserID, identity); err != nil {
			return err
		}
		return tx.Model(&model.Channel{}).Where("owner_user_id = ? AND id = ?", identity.UserID, id).Count(&count).Error
	})
	return err == nil && count == 0
}

func (op supplierOperation) Run(ctx context.Context, task *model.SystemTask, runnerID string) {
	var p supplierOpsPayload
	var ids []int
	var result any
	failed := func() {
		finishSystemTaskHandler(task, runnerID, model.SystemTaskStatusFailed, result, common.NewMessage("Failed to update channel"))
	}
	if task.Type != op.Type() || task.DecodePayload(&p) != nil {
		failed()
		return
	}
	identity, err := p.origin(ctx, op, task.TaskID)
	if err != nil {
		failed()
		return
	}
	err = model.OwnedChannelTransaction(ctx, p.OwnerID, 0, func(tx *gorm.DB, _ *model.Channel) error {
		if err := model.ValidateSupplierWriter(tx, p.OwnerID, identity); err != nil {
			return err
		}
		rows := tx.Model(&model.Channel{}).Where("owner_user_id = ? AND platform_blocked = ?", p.OwnerID, false)
		if op == supplierBalances {
			rows = rows.Where("status = ?", common.ChannelStatusEnabled)
		} else {
			rows = rows.Where("status <> ?", common.ChannelStatusManuallyDisabled)
		}
		return rows.Order("id").Pluck("id", &ids).Error
	})
	if err != nil {
		failed()
		return
	}
	report := service.NewSystemTaskProgressReporter(task, runnerID)
	summary := supplierOperationSummary{FailedIDs: []int{}, SkippedIDs: []int{}, Reasons: make(map[string]int)}
	browser := p.SessionRef != ""
	if op == supplierTests {
		summary.Checks = &ownedProbeCounts{}
	}
	if op == supplierTests || browser {
		result = &summary
		var lastWrite time.Time
		report = func(processed, total int) {
			if processed < total && time.Since(lastWrite) < 2*time.Second {
				return
			}
			lastWrite = time.Now()
			progress := 100
			if total > 0 {
				progress = processed * 100 / total
			}
			// Keep the platform progress fields, adding the same bounded
			// partial outcome that is returned once the job finishes.
			state := struct {
				service.SystemTaskProgress
				supplierOperationSummary
			}{service.SystemTaskProgress{Processed: processed, Total: total, Progress: progress}, summary}
			_ = model.UpdateSystemTaskState(task.TaskID, runnerID, state)
		}
	}
	ctx, stop := watchSupplierJob(ctx, func(readCtx context.Context) bool {
		return model.SupplierTaskActorActive(readCtx, identity)
	})
	defer stop()
	report(0, len(ids))
	for i, id := range ids {
		ch, err := supplierOperationChannel(ctx, identity, id)
		var probe ownedConnectivityResult
		disabled := ch != nil && (ch.PlatformBlocked || ch.Status == common.ChannelStatusManuallyDisabled ||
			op == supplierBalances && ch.Status != common.ChannelStatusEnabled)
		if err == nil && !disabled {
			if op == supplierTests {
				probe, err = supplierSmoke(ctx, identity, ch)
			} else {
				_, err = supplierRefreshBalance(ctx, identity, ch)
			}
		}
		switch {
		case ctx.Err() != nil || errors.Is(err, model.ErrUserSessionInactive):
			failed()
			return
		case errors.Is(err, gorm.ErrRecordNotFound):
			if !supplierSnapshotMemberGone(ctx, identity, id) {
				failed()
				return
			}
			if op == supplierTests {
				probe.ErrorCode = "deleted"
				summary.recordProbe(id, probe)
			} else {
				if ch != nil {
					summary.Queried++
				}
				summary.skip(id, "deleted")
			}
		case ch == nil:
			failed()
			return
		case disabled:
			summary.skip(id, "disabled")
		case op == supplierTests:
			summary.recordProbe(id, probe)
		default:
			summary.recordBalance(id, err, browser)
		}
		report(i+1, len(ids))
	}
	if ctx.Err() != nil {
		failed()
		return
	}
	if op == supplierBalances && !browser {
		result = gin.H{"queried": summary.Queried, "failed": summary.Failed, "failed_ids": summary.FailedIDs, "truncated": summary.Truncated}
	}
	finishSystemTaskHandler(task, runnerID, model.SystemTaskStatusSucceeded, result, nil)
}

func supplierSmoke(ctx context.Context, identity model.AuthSessionIdentity, ch *model.Channel) (ownedConnectivityResult, error) {
	names := ch.GetModels()
	if len(names) == 0 {
		return ownedConnectivityResult{ErrorCode: "configuration"}, nil
	}
	name := names[0]
	if ch.TestModel != nil && slices.Contains(names, *ch.TestModel) {
		name = *ch.TestModel
	}
	probes, err := probeOwnedChannelEndpoints(ctx, ch, nil, []string{name}, "", false, ownedProbeBackground)
	if err != nil {
		return ownedConnectivityResult{ErrorCode: "configuration"}, err
	}
	result := probes[0]
	if result.Error == "" {
		err = storeSupplierObservation(ctx, identity, ch, int(result.Time*1000), nil)
		if err != nil {
			result.ErrorCode = "observation_not_saved"
		}
	}
	return result, err
}

// Some compatible endpoints send a JSON error object with HTTP 200.
// Missing and null amounts must not become a persisted zero balance.
func hasSupplierAmount(body []byte, field string) bool {
	var values map[string]common.RawMessage
	if common.Unmarshal(body, &values) != nil {
		return false
	}
	return common.GetJsonType(values[field]) == "number"
}
