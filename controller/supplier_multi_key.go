package controller

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

// The standard multi-key API uses array offsets. Resolve them only within
// this owner's snapshot, and recheck the entire key list under the row lock.
func SupplierMultiKey(c *gin.Context) {
	var req MultiKeyManageRequest
	if common.DecodeJsonBody(c.Request.Body, &req) != nil || req.ChannelId <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	var current model.Channel
	if err := supplierRows(c).Where("id = ?", req.ChannelId).Take(&current).Error; err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if !current.ChannelInfo.IsMultiKey || !current.SupportsOwnedChannelAPIKeys() {
		common.ApiErrorT(c, "This channel is not in multi-key mode")
		return
	}
	if req.Action == "get_key_status" {
		markAuditLogged(c)
		common.ApiSuccess(c, supplierKeyStatus(&current, req))
		return
	}
	keys := current.GetKeys()
	switch req.Action {
	case "enable_key", "disable_key", "delete_key":
		if req.KeyIndex == nil || *req.KeyIndex < 0 || *req.KeyIndex >= len(keys) {
			common.ApiErrorT(c, "Key index out of range")
			return
		}
	case "enable_all_keys", "disable_all_keys", "delete_disabled_keys":
	default:
		common.ApiErrorT(c, "Unsupported operation")
		return
	}
	// Never emit a test request while holding a database or polling lock.
	enable := req.Action == "enable_key" || req.Action == "enable_all_keys"
	count := 0
	result, err := mutateOwnedChannel(c, current.Id, "channel.multi_key_manage", req.Action, func(ch *model.Channel) error {
		if !ownedVerificationMatches(&current, ch) {
			return common.NewMessage("Channel destination changed; reload and retry")
		}
		for i := range keys {
			status := ch.ChannelInfo.MultiKeyStatusList[i]
			enabled := status == 0 || status == common.ChannelStatusEnabled
			if req.Action == "disable_all_keys" && enabled || req.Action == "enable_all_keys" && !enabled ||
				req.Action == "delete_disabled_keys" && status == common.ChannelStatusAutoDisabled {
				count++
			}
		}
		if req.Action == "disable_all_keys" && count == 0 {
			return common.NewMessage("No keys to disable")
		}
		// Shared key-index mutation only. Ownership, locking and grant policy
		// are enforced here, independently of the dashboard's privileged API.
		if err := applyPlatformSupplierKeyAction(ch, req); err != nil {
			return err
		}
		disableMultiKeyChannelIfUnavailable(ch)
		if enable && ch.OwnedApprovedAt > 0 && ch.HasOwnedRouteAssignment() {
			restoreMultiKeyChannelIfAvailable(ch)
		}
		return nil
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	notifyOwnedChannelMutation(c, result)
	switch req.Action {
	case "enable_key":
		common.ApiSuccessT(c, "Key enabled", nil)
	case "disable_key":
		common.ApiSuccessT(c, "Key disabled", nil)
	case "delete_key":
		common.ApiSuccessT(c, "Key deleted", nil)
	case "enable_all_keys":
		common.ApiSuccessT(c, "Enabled {{count}} keys", nil, map[string]any{"count": count})
	case "disable_all_keys":
		common.ApiSuccessT(c, "Disabled {{count}} keys", nil, map[string]any{"count": count})
	case "delete_disabled_keys":
		common.ApiSuccessT(c, "Deleted {{count}} auto-disabled keys", count, map[string]any{"count": count})
	}
}

func supplierKeyStatus(ch *model.Channel, req MultiKeyManageRequest) MultiKeyStatusResponse {
	r := MultiKeyStatusResponse{PageSize: req.PageSize}
	if r.PageSize <= 0 {
		r.PageSize = 50
	}
	r.PageSize = min(r.PageSize, maxOwnedChannelKeys)
	for i, key := range ch.GetKeys() {
		status := ch.ChannelInfo.MultiKeyStatusList[i]
		if status == 0 {
			status = common.ChannelStatusEnabled
		}
		switch status {
		case common.ChannelStatusEnabled:
			r.EnabledCount++
		case common.ChannelStatusManuallyDisabled:
			r.ManualDisabledCount++
		case common.ChannelStatusAutoDisabled:
			r.AutoDisabledCount++
		}
		if req.Status != nil && *req.Status != status {
			continue
		}
		entry := KeyStatus{Index: i, Status: status, KeyPreview: ownedCredentialHint(ch.Type, key)}
		if status != common.ChannelStatusEnabled {
			entry.DisabledTime = ch.ChannelInfo.MultiKeyDisabledTime[i]
			if status == common.ChannelStatusAutoDisabled {
				entry.Reason = safeOwnedDisableReason(ch.ChannelInfo.MultiKeyDisabledReason[i])
			}
		}
		r.Keys = append(r.Keys, entry)
	}
	r.Total = len(r.Keys)
	r.TotalPages = max(1, (r.Total+r.PageSize-1)/r.PageSize)
	r.Page = min(max(req.Page, 1), r.TotalPages)
	start := (r.Page - 1) * r.PageSize
	r.Keys = r.Keys[start:min(start+r.PageSize, r.Total)]
	return r
}
