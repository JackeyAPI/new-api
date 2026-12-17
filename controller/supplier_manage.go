package controller

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func SupplierChannelStatus(c *gin.Context) { manageSupplierChannels(c, false) }
func SupplierDeleteChannel(c *gin.Context) { manageSupplierChannels(c, true) }

func isOwnedDashboardBatch(c *gin.Context) bool {
	// Use Gin's registered route, not a client-provided Host, path or header.
	return strings.HasPrefix(c.FullPath(), "/api/owned-channel/") && c.Param("id") == ""
}

// Browser batch requests must name exactly the fields shown in the confirmation
// dialog. For instance, a status update sent to /batch must never delete IDs.
// Keep the supplier API's legacy handling of extra fields separate.
func decodeOwnedBatch(c *gin.Context, ids *[]int, fields map[string]any) bool {
	var raw common.RawMessage
	if common.DecodeJsonBody(c.Request.Body, &raw) != nil || !utf8.Valid(raw) {
		return false
	}
	obj := ojson.ParseBytes(raw)
	if !obj.IsObject() {
		return false
	}
	fields["ids"] = ids
	valid := true
	obj.ForEach(func(key, value ojson.Result) bool {
		dest, ok := fields[key.Str]
		delete(fields, key.Str)
		valid = ok && common.UnmarshalJsonStr(value.Raw, dest) == nil
		return valid
	})
	if !valid || len(fields) != 0 || len(*ids) == 0 {
		return false
	}
	seen := make(map[int]bool, len(*ids))
	for _, id := range *ids {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func manageSupplierChannels(c *gin.Context, remove bool) {
	var req ChannelStatusBatchRequest
	single := c.Param("id") != ""
	if isOwnedDashboardBatch(c) {
		fields := make(map[string]any, 2)
		if !remove {
			fields["status"] = &req.Status
		}
		if !decodeOwnedBatch(c, &req.Ids, fields) || !remove && !isManageableChannelStatus(req.Status) {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
	} else if (!single || !remove) && common.DecodeJsonBody(c.Request.Body, &req) != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if single {
		id, err := strconv.Atoi(c.Param("id"))
		if err != nil || id <= 0 {
			writeOwnedChannelMutationError(c, gorm.ErrRecordNotFound)
			return
		}
		req.Ids = []int{id}
	}
	if len(req.Ids) == 0 || !remove && !isManageableChannelStatus(req.Status) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	applySupplierChannels(c, req, remove, "")
}

func SupplierEnableTagChannels(c *gin.Context) {
	setSupplierTagStatus(c, common.ChannelStatusEnabled)
}

func SupplierDisableTagChannels(c *gin.Context) {
	setSupplierTagStatus(c, common.ChannelStatusManuallyDisabled)
}

func setSupplierTagStatus(c *gin.Context, status int) {
	var input struct {
		Tag string `json:"tag"`
	}
	if common.DecodeJsonBody(c.Request.Body, &input) != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if _, _, err := validateOwnedConfig(c, ownedChannelConfig{Tag: &input.Tag}, false); err != nil || input.Tag == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	// A tag may be shared with the platform or other suppliers.
	req := ChannelStatusBatchRequest{Status: status}
	if err := supplierRows(c).Where("tag = ?", input.Tag).Order("id").Pluck("id", &req.Ids).Error; err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	applySupplierChannels(c, req, false, input.Tag)
}

// Resolve outside the write transaction. Always compare the exact URL with
// the locked row, even when many channels share one upstream.
func supplierEnableDestinations(c *gin.Context, ids []int) (map[int]string, error) {
	validated := make(map[int]string)
	checked := make(map[string]bool)
	dashboard := isOwnedDashboardBatch(c)
	for batch := range slices.Chunk(ids, model.OwnedChannelIDChunk) {
		var targets []model.Channel
		if err := supplierRows(c).Select("id", "base_url", "platform_blocked").Where("id IN ?", batch).Find(&targets).Error; err != nil {
			return nil, err
		}
		if len(targets) != len(batch) {
			return nil, gorm.ErrRecordNotFound
		}
		for _, target := range targets {
			if target.PlatformBlocked {
				if dashboard {
					// Only report reasons after the entire selection and tag
					// snapshot have been checked under the owner lock.
					continue
				}
				return nil, errSupplierPlatformBlocked
			}
			if target.BaseURL != nil {
				url := *target.BaseURL
				if _, seen := checked[url]; !seen {
					checked[url] = service.ValidateOwnedChannelBaseURL(c.Request.Context(), url) == nil
				}
				if checked[url] {
					validated[target.Id] = url
					continue
				}
			}
			if !dashboard {
				return nil, common.NewMessage("Invalid base URL")
			}
		}
	}
	return validated, nil
}

func supplierEnableBlockReason(ch *model.Channel, validated map[int]string) string {
	if ch.PlatformBlocked {
		return supplierPlatformBlocked
	}
	url, ok := validated[ch.Id]
	if ch.OwnedApprovedAt <= 0 || !ch.HasOwnedRouteAssignment() || !ok || ch.BaseURL == nil || url != *ch.BaseURL {
		return "route_incomplete"
	}
	if ch.Models == "" || !supportsOwnedChannelAPIKeys(ch) || len(ch.GetKeys()) == 0 || !hasEnabledMultiKey(ch) {
		return "model_or_key_missing"
	}
	return ""
}

func applySupplierChannels(c *gin.Context, req ChannelStatusBatchRequest, remove bool, tag string) {
	ctx, owner := c.Request.Context(), c.GetInt("id")
	var validated map[int]string
	enabling := !remove && req.Status == common.ChannelStatusEnabled
	if enabling {
		var err error
		validated, err = supplierEnableDestinations(c, req.Ids)
		if err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
	}

	isDashboardBatch := isOwnedDashboardBatch(c)
	var changed []*model.Channel
	var blocked []gin.H
	var blockedTotal int
	err := model.OwnedChannelBatchTransaction(ctx, owner, req.Ids, func(tx *gorm.DB, rows []model.Channel) error {
		if err := validateSupplierMutation(c, tx, owner); err != nil {
			return err
		}
		if tag != "" {
			// Under the same owner lock, also reject channels newly added
			// to this tag while the browser confirmation was open.
			if isDashboardBatch {
				members, err := supplierTagMembers(tx.Select("id", "tag").Order("id"), owner, tag)
				if err != nil {
					return err
				}
				if len(rows) != len(members) {
					return model.ErrChannelWeightConflict
				}
				for i := range rows {
					if rows[i].Id != members[i].Id {
						return model.ErrChannelWeightConflict
					}
				}
			}
			// A stale tag selection must never affect a subsequently retagged row.
			for i := range rows {
				if rows[i].GetTag() != tag {
					return gorm.ErrRecordNotFound
				}
			}
		}
		if enabling && isDashboardBatch {
			// The owner, session, and every selected channel are already
			// locked. Their shared grant cannot change before commit.
			grant, err := model.ReadSupplierGrant(tx, owner)
			if err != nil {
				return err
			}
			for i := range rows {
				ch := &rows[i]
				reason := supplierEnableBlockReason(ch, validated)
				if reason == "" && supplierGrantRequired(grant, ch.GetOtherInfo()) && validateSupplierRoute(ctx, grant, ch) != nil {
					reason = "route_incomplete"
				}
				if reason == "" {
					continue
				}
				blockedTotal++
				if len(blocked) < 20 {
					blocked = append(blocked, gin.H{"id": rows[i].Id, "reason": reason})
				}
			}
			if blockedTotal != 0 {
				return common.NewMessage("Failed to enable channels")
			}
		}
		var launchSync string
		for i := range rows {
			ch := &rows[i]
			before := ownedAuditSnapshot(ch)
			if remove {
				if err := writeOwnedAudit(c, tx, ch, "channel.delete", "delete", before, nil); err != nil {
					return err
				}
			} else {
				if enabling && !isDashboardBatch {
					if reason := supplierEnableBlockReason(ch, validated); reason != "" {
						if reason == supplierPlatformBlocked {
							return errSupplierPlatformBlocked
						}
						return common.NewMessage("Production channel configuration requires platform approval")
					}
				}
				info := ch.GetOtherInfo()
				original := *ch
				ch.Status = req.Status
				if !ch.PlatformBlocked {
					info["status_reason"], info["status_time"] = "manual operation", common.GetTimestamp()
				}
				var err error
				if enabling && isDashboardBatch {
					err = recordSupplierMutation(tx, &original, ch, info, &launchSync)
				} else {
					ch.SetOtherInfo(info)
					err = guardSupplierMutation(c, tx, &original, ch, &launchSync)
				}
				if err != nil {
					return err
				}
				result := tx.Model(ch).Where("owner_user_id = ?", owner).Select("status", "other_info").Updates(ch)
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 {
					return gorm.ErrRecordNotFound
				}
				if err := ch.UpdateAbilities(tx); err != nil {
					return err
				}
				op := "status"
				if tag != "" {
					op = "tag_status"
				}
				if err := writeOwnedAudit(c, tx, ch, "channel.status_update", op, before, ownedAuditSnapshot(ch)); err != nil {
					return err
				}
			}
			changed = append(changed, ch)
		}
		if remove {
			for ids := range slices.Chunk(req.Ids, model.OwnedChannelIDChunk) {
				result := tx.Where("owner_user_id = ? AND id IN ?", owner, ids).Delete(&model.Channel{})
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != int64(len(ids)) {
					return gorm.ErrRecordNotFound
				}
				if err := tx.Where("channel_id IN ?", ids).Delete(&model.Ability{}).Error; err != nil {
					return err
				}
			}
		}
		if len(changed) != 0 && launchSync == "" {
			return model.BumpChannelSyncInTx(tx)
		}
		return nil
	})
	if blockedTotal != 0 {
		common.ApiErrorStatus(c, http.StatusOK, err, gin.H{
			"code": "batch_enable_blocked",
			"data": gin.H{"blocked": blocked, "total": blockedTotal},
		})
		return
	}
	if errors.Is(err, model.ErrChannelWeightConflict) {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Channel changed during verification. Reload and retry"))
		return
	}
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if len(changed) != 0 {
		markAuditLogged(c)
		if remove {
			service.RevokeDeletedChannelCredentials(changed)
			retired := make(map[string]bool)
			for _, ch := range changed {
				if proxy := supplierProxy(ch); proxy != "" && !retired[proxy] {
					retired[proxy] = true
					service.InvalidateProxyClient(proxy)
				}
			}
		} else {
			notice := "paused"
			if req.Status == common.ChannelStatusEnabled {
				notice = "resumed"
			}
			for _, row := range changed {
				if row.OwnedApprovedAt > 0 {
					service.NotifyOwnedRoutingChange(row.Id, notice, row.Group, row.Models)
				}
			}
		}
		model.InitChannelCache()
		if remove || req.Status != common.ChannelStatusEnabled {
			closeActiveChannelWebSockets(req.Ids)
		}
	}
	if tag != "" {
		c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
		return
	}
	if c.Param("id") == "" {
		common.ApiSuccess(c, len(changed))
		return
	}
	if remove {
		c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
		return
	}
	common.ApiSuccess(c, len(changed) > 0)
}

func SupplierBatchSetChannelTag(c *gin.Context) {
	var req ChannelBatch
	if isOwnedDashboardBatch(c) {
		if !decodeOwnedBatch(c, &req.Ids, map[string]any{"tag": &req.Tag}) || req.Tag != nil && strings.TrimSpace(*req.Tag) == "" {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
	} else if common.DecodeJsonBody(c.Request.Body, &req) != nil || len(req.Ids) == 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	// Preserve the standard interface's null tag for clearing a label.
	if _, _, err := validateOwnedConfig(c, ownedChannelConfig{Tag: req.Tag}, false); err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	owner := c.GetInt("id")
	identity, ok := middleware.GetStepUpIdentity(c)
	if !ok {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}
	changed := false
	err := model.OwnedChannelBatchTransaction(c.Request.Context(), owner, req.Ids, func(tx *gorm.DB, rows []model.Channel) error {
		if model.ValidateSupplierWriter(tx, owner, identity) != nil {
			return common.NewMessage("Unauthorized, insufficient privileges")
		}
		for i := range rows {
			ch := &rows[i]
			if (ch.Tag == nil && req.Tag == nil) || (ch.Tag != nil && req.Tag != nil && *ch.Tag == *req.Tag) {
				continue
			}
			before := ownedAuditSnapshot(ch)
			ch.Tag = req.Tag
			supplierManualChange(ch, ch.GetOtherInfo())
			result := tx.Model(ch).Where("owner_user_id = ?", owner).Select("tag", "other_info").Updates(ch)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return gorm.ErrRecordNotFound
			}
			if err := tx.Model(&model.Ability{}).Where("channel_id = ?", ch.Id).Update("tag", req.Tag).Error; err != nil {
				return err
			}
			if err := writeOwnedAudit(c, tx, ch, "channel.update", "tag_batch_set", before, ownedAuditSnapshot(ch)); err != nil {
				return err
			}
			changed = true
		}
		if changed {
			return model.BumpChannelSyncInTx(tx)
		}
		return nil
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if changed {
		markAuditLogged(c)
		model.InitChannelCache()
	}
	common.ApiSuccess(c, len(req.Ids))
}
