package controller

import (
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func SupplierChannelStatus(c *gin.Context) { manageSupplierChannels(c, false) }
func SupplierDeleteChannel(c *gin.Context) { manageSupplierChannels(c, true) }

func manageSupplierChannels(c *gin.Context, remove bool) {
	var req ChannelStatusBatchRequest
	single := c.Param("id") != ""
	if (!single || !remove) && common.DecodeJsonBody(c.Request.Body, &req) != nil {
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
	if len(req.Ids) == 0 || len(req.Ids) > 256 || !remove && !isManageableChannelStatus(req.Status) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	ctx, owner := c.Request.Context(), c.GetInt("id")
	// Resolve/validate outside the write transaction. Compare the URL to the
	// locked row before enabling, so a concurrent edit cannot swap the target.
	validated := map[int]string{}
	if !remove && req.Status == common.ChannelStatusEnabled {
		var targets []model.Channel
		if err := supplierRows(c).Select("id", "base_url", "platform_blocked").Where("id IN ?", req.Ids).Find(&targets).Error; err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
		if len(targets) != len(req.Ids) {
			writeOwnedChannelMutationError(c, gorm.ErrRecordNotFound)
			return
		}
		for _, target := range targets {
			if target.PlatformBlocked {
				writeOwnedChannelMutationError(c, errSupplierPlatformBlocked)
				return
			}
			if target.BaseURL == nil || service.ValidateOwnedChannelBaseURL(ctx, *target.BaseURL) != nil {
				common.ApiErrorT(c, "Invalid base URL")
				return
			}
			validated[target.Id] = *target.BaseURL
		}
	}

	var changed []*model.Channel
	err := model.OwnedChannelBatchTransaction(ctx, owner, req.Ids, func(tx *gorm.DB, rows []model.Channel) error {
		var launchSync string
		for i := range rows {
			ch := &rows[i]
			before := ownedAuditSnapshot(ch)
			if remove {
				if err := writeOwnedAudit(c, tx, ch, "channel.delete", "delete", before, nil); err != nil {
					return err
				}
			} else {
				if req.Status == common.ChannelStatusEnabled && ch.PlatformBlocked {
					return errSupplierPlatformBlocked
				}
				if req.Status == common.ChannelStatusEnabled && (ch.OwnedApprovedAt <= 0 || !ch.HasOwnedRouteAssignment() ||
					ch.BaseURL == nil || validated[ch.Id] != *ch.BaseURL ||
					ch.Models == "" || !supportsOwnedChannelAPIKeys(ch) || len(ch.GetKeys()) == 0 || !hasEnabledMultiKey(ch)) {
					return common.NewMessage("Production channel configuration requires platform approval")
				}
				info := ch.GetOtherInfo()
				original := *ch
				ch.Status = req.Status
				if !ch.PlatformBlocked {
					info["status_reason"], info["status_time"] = "manual operation", common.GetTimestamp()
				}
				ch.SetOtherInfo(info)
				if err := guardSupplierMutation(c, tx, &original, ch, &launchSync); err != nil {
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
				if err := writeOwnedAudit(c, tx, ch, "channel.status_update", "status", before, ownedAuditSnapshot(ch)); err != nil {
					return err
				}
			}
			changed = append(changed, ch)
		}
		if remove {
			result := tx.Where("owner_user_id = ? AND id IN ?", owner, req.Ids).Delete(&model.Channel{})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != int64(len(req.Ids)) {
				return gorm.ErrRecordNotFound
			}
			if err := tx.Where("channel_id IN ?", req.Ids).Delete(&model.Ability{}).Error; err != nil {
				return err
			}
		}
		if len(changed) != 0 && launchSync == "" {
			return model.BumpChannelSyncInTx(tx)
		}
		return nil
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if len(changed) != 0 {
		markAuditLogged(c)
		if remove {
			service.RevokeDeletedChannelCredentials(changed)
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
	if !single {
		common.ApiSuccess(c, len(changed))
		return
	}
	if remove {
		c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
		return
	}
	common.ApiSuccess(c, len(changed) > 0)
}
