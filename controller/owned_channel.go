package controller

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type ownedChannelSummary struct {
	Tag               string                    `json:"tag"`
	TestModel         *string                   `json:"test_model"`
	Group             string                    `json:"group,omitempty"`
	Weight            int                       `json:"weight,omitempty"`
	Priority          int64                     `json:"priority"`
	MultiKey          bool                      `json:"multi_key"`
	ProtectedUntil    int64                     `json:"protected_until,omitempty"`
	AutomationState   string                    `json:"automation_state,omitempty"`
	AutomationReason  string                    `json:"automation_reason,omitempty"`
	CooldownUntil     int64                     `json:"cooldown_until,omitempty"`
	ShareAlertAt      int64                     `json:"share_alert_at,omitempty"`
	OwnedApprovedAt   int64                     `json:"owned_approved_at"`
	ServiceState      string                    `json:"service_state"`
	DisableReason     string                    `json:"disable_reason,omitempty"`
	StatusAt          int64                     `json:"status_at,omitempty"`
	ModelMapping      map[string]string         `json:"model_mapping,omitempty"`
	LastCallAt        *int64                    `json:"last_call_at"`
	ActivityAvailable bool                      `json:"activity_available"`
	BaseURL           string                    `json:"base_url"`
	PlatformBlocked   bool                      `json:"platform_blocked"`
	Id                int                       `json:"id"`
	Name              string                    `json:"name"`
	Type              int                       `json:"type"`
	Status            int                       `json:"status"`
	Models            string                    `json:"models"`
	Remark            string                    `json:"remark"`
	AdvancedCustom    *dto.AdvancedCustomConfig `json:"advanced_custom,omitempty"`
	Cloud             *ownedCloudOptions        `json:"cloud,omitempty"`
}

// Only fixed categories cross the supplier boundary. Upstream error strings
// can contain credentials, customer data and private URLs.
func safeOwnedDisableReason(reason string) string {
	if reason == model.ChannelStatusReasonAllKeysDisabled {
		return "no_keys"
	}
	code, _, _ := strings.Cut(strings.TrimPrefix(reason, "status_code="), ",")
	switch strings.TrimSpace(code) {
	case "401", "403":
		return "authorization"
	case "429":
		return "rate_limit"
	case "402":
		return "billing"
	case "500", "502", "503", "504":
		return "upstream"
	}
	return "unknown"
}

func summarizeOwned(ch *model.Channel, grants ...model.SupplierGrant) ownedChannelSummary {
	row := ownedChannelSummary{Tag: ch.GetTag(), TestModel: ch.TestModel, Id: ch.Id, Name: ch.Name, Type: ch.Type, Status: ch.Status, Models: ch.Models,
		PlatformBlocked: ch.PlatformBlocked, OwnedApprovedAt: ch.OwnedApprovedAt, ServiceState: "pending"}
	row.AdvancedCustom, _ = readOwnedAdvancedCustom(ch)
	row.Cloud = ownedCloudConfig(ch)
	if ch.Remark != nil {
		row.Remark = *ch.Remark
	}
	if ch.BaseURL != nil {
		if _, err := service.OwnedChannelOrigin(*ch.BaseURL); err == nil {
			row.BaseURL = *ch.BaseURL
		}
	}
	info := ch.GetOtherInfo()
	row.MultiKey = ch.ChannelInfo.IsMultiKey
	if !ch.HasOwnedRouteAssignment() {
		row.Priority = ch.GetPriority()
	}
	if len(grants) == 1 && supplierRouteAuthorized(grants[0], ch) {
		row.Group, row.Weight, row.Priority = ch.Group, ch.GetWeight(), ch.GetPriority()
		row.ProtectedUntil = model.SupplierGuardUntil(model.DB, ch)
		row.AutomationState, _ = info["automation_state"].(string)
		row.AutomationReason, _ = info["automation_reason"].(string)
		row.CooldownUntil = automationNumber(info, "cooldown_until")
		row.ShareAlertAt = automationNumber(info, "share_alert_at")
	}
	reason, _ := info["status_reason"].(string)
	switch {
	case ch.PlatformBlocked:
		row.ServiceState = "blocked"
	case ch.Status == common.ChannelStatusAutoDisabled:
		row.ServiceState = "automatic"
		row.DisableReason = safeOwnedDisableReason(reason)
	case ch.Status == common.ChannelStatusManuallyDisabled && (reason == "manual operation" || ch.OwnedApprovedAt > 0):
		row.ServiceState = "paused"
	case ch.Status == common.ChannelStatusEnabled && ch.HasOwnedRouteAssignment() && ch.OwnedApprovedAt > 0 && len(ch.GetModels()) > 0:
		row.ServiceState = "ready"
	}
	if ts, ok := info["status_time"].(float64); ok {
		row.StatusAt = int64(ts)
	}
	if raw := ch.GetModelMapping(); raw != "" && raw != "{}" {
		mapping := map[string]string{}
		if common.UnmarshalJsonStr(raw, &mapping) != nil {
			return row
		}
		row.ModelMapping = map[string]string{}
		for _, name := range ch.GetModels() {
			target, _, err := helper.ResolveChannelModel(mapping, name)
			if err == nil && target != name {
				row.ModelMapping[name] = target
			}
		}
	}
	return row
}

func GetOwnedChannels(c *gin.Context) {
	page := ownedChannelPage(c)
	var stored []model.Channel
	query := model.DB.WithContext(c.Request.Context()).Model(&model.Channel{}).
		Where("owner_user_id = ?", c.GetInt("id"))
	escapeSearch := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	if name := strings.TrimSpace(c.Query("name")); name != "" {
		pattern := "%" + escapeSearch.Replace(name) + "%"
		if id, err := strconv.Atoi(name); err == nil && id > 0 {
			query = query.Where("(name LIKE ? ESCAPE '!' OR id = ?)", pattern, id)
		} else {
			query = query.Where("name LIKE ? ESCAPE '!'", pattern)
		}
	}
	if modelName := strings.TrimSpace(c.Query("model")); modelName != "" {
		query = query.Where("models LIKE ? ESCAPE '!'", "%"+escapeSearch.Replace(modelName)+"%")
	}
	if raw, present := c.GetQuery("type"); present {
		channelType, err := strconv.Atoi(raw)
		if err != nil || channelType <= 0 {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		query = query.Where("type = ?", channelType)
	}
	switch c.Query("status") {
	case "":
	case "enabled":
		query = query.Where("status = ?", common.ChannelStatusEnabled)
	case "disabled":
		query = query.Where("status <> ?", common.ChannelStatusEnabled)
	default:
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if err := query.Select("id", "name", "tag", "test_model", "type", "status", "models", "remark", "base_url", "platform_blocked", "owned_approved_at", "owner_user_id", "group", "weight", "priority", "channel_info", "model_mapping", "other_info", "settings", "other").
		Order("id desc").Offset(page.GetStartIdx()).Limit(page.GetPageSize()).Find(&stored).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	ids := make([]int, 0, len(stored))
	for _, ch := range stored {
		ids = append(ids, ch.Id)
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	times, activityErr := model.LatestOwnedChannelCalls(ctx, ids)
	channels := make([]ownedChannelSummary, 0, len(stored))
	grant := supplierReadGrant(c)
	for i := range stored {
		row := summarizeOwned(&stored[i], grant)
		row.ActivityAvailable = activityErr == nil
		if ts, ok := times[row.Id]; ok {
			row.LastCallAt = &ts
		}
		channels = append(channels, row)
	}
	page.SetTotal(int(total))
	page.SetItems(channels)
	common.ApiSuccess(c, page)
}

func ownedChannelPage(c *gin.Context) *common.PageInfo {
	page := common.GetPageQuery(c)
	page.PageSize = max(1, page.PageSize)
	page.Page = min(max(1, page.Page), math.MaxInt/page.PageSize)
	return page
}

func ownedChannelID(c *gin.Context) (int, bool) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
		return 0, false
	}
	err = model.DB.WithContext(c.Request.Context()).Model(&model.Channel{}).
		Select("id").Where("id = ? AND owner_user_id = ?", id, c.GetInt("id")).
		Take(&model.Channel{}).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
		return 0, false
	}
	if err != nil {
		common.ApiError(c, err)
		return 0, false
	}
	return id, true
}
