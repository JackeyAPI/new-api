package controller

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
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
	ProxyDisplay        string                    `json:"proxy_display,omitempty"`
	HeaderOverrideNames []string                  `json:"header_override_names,omitempty"`
	ParamOverride       string                    `json:"param_override,omitempty"`
	CanReuseKey         bool                      `json:"can_reuse_key"`
	HasHeaderOverride   bool                      `json:"has_header_override"`
	HasParamOverride    bool                      `json:"has_param_override"`
	HasProxy            bool                      `json:"has_proxy"`
	AutoBan             int                       `json:"auto_ban"`
	StatusCodeMapping   string                    `json:"status_code_mapping"`
	OpenAIOrganization  string                    `json:"openai_organization"`
	Tag                 string                    `json:"tag"`
	TestModel           *string                   `json:"test_model"`
	Group               string                    `json:"group,omitempty"`
	Weight              int                       `json:"weight,omitempty"`
	Priority            int64                     `json:"priority"`
	Balance             float64                   `json:"balance"`
	BalanceUpdatedTime  int64                     `json:"balance_updated_time"`
	ResponseTime        int                       `json:"response_time"`
	TestTime            int64                     `json:"test_time"`
	MultiKey            bool                      `json:"multi_key"`
	ProtectedUntil      int64                     `json:"protected_until,omitempty"`
	AutomationState     string                    `json:"automation_state,omitempty"`
	AutomationReason    string                    `json:"automation_reason,omitempty"`
	CooldownUntil       int64                     `json:"cooldown_until,omitempty"`
	ShareAlertAt        int64                     `json:"share_alert_at,omitempty"`
	OwnedApprovedAt     int64                     `json:"owned_approved_at"`
	ServiceState        string                    `json:"service_state"`
	DisableReason       string                    `json:"disable_reason,omitempty"`
	StatusAt            int64                     `json:"status_at,omitempty"`
	ModelMapping        map[string]string         `json:"model_mapping,omitempty"`
	LastCallAt          *int64                    `json:"last_call_at"`
	ActivityAvailable   bool                      `json:"activity_available"`
	BaseURL             string                    `json:"base_url"`
	PlatformBlocked     bool                      `json:"platform_blocked"`
	Id                  int                       `json:"id"`
	Name                string                    `json:"name"`
	Type                int                       `json:"type"`
	Status              int                       `json:"status"`
	Models              string                    `json:"models"`
	Remark              string                    `json:"remark"`
	AdvancedCustom      *dto.AdvancedCustomConfig `json:"advanced_custom,omitempty"`
	Cloud               *ownedCloudOptions        `json:"cloud,omitempty"`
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

func visibleOwnedBaseURL(ch *model.Channel) string {
	if ch.BaseURL != nil {
		if _, err := service.OwnedChannelOrigin(*ch.BaseURL); err == nil {
			return *ch.BaseURL
		}
	}
	return ""
}

func visibleOwnedRoute(ch *model.Channel, grants ...model.SupplierGrant) (string, int, int64) {
	if len(grants) == 1 && supplierRouteAuthorized(grants[0], ch) {
		return ch.Group, ch.GetWeight(), ch.GetPriority()
	}
	if !ch.HasOwnedRouteAssignment() {
		return "", 0, ch.GetPriority()
	}
	return "", 0, 0
}

func summarizeOwned(ch *model.Channel, grants ...model.SupplierGrant) ownedChannelSummary {
	return summarizeWithGuards(ch, nil, grants...)
}
func summarizeWithGuards(ch *model.Channel, guards map[int]int64, grants ...model.SupplierGrant) ownedChannelSummary {
	row := ownedChannelSummary{Tag: ch.GetTag(), TestModel: ch.TestModel, Id: ch.Id, Name: ch.Name, Type: ch.Type, Status: ch.Status, Models: ch.Models,
		Balance: ch.Balance, BalanceUpdatedTime: ch.BalanceUpdatedTime, ResponseTime: ch.ResponseTime, TestTime: ch.TestTime,
		PlatformBlocked: ch.PlatformBlocked, OwnedApprovedAt: ch.OwnedApprovedAt, ServiceState: "pending"}
	row.AdvancedCustom, _ = readOwnedAdvancedCustom(ch)
	row.Cloud = ownedCloudConfig(ch)
	if ch.Remark != nil {
		row.Remark = *ch.Remark
	}
	row.BaseURL = visibleOwnedBaseURL(ch)
	info := ch.GetOtherInfo()
	// List queries deliberately omit key; this is a UI hint only. Verify the
	// actual material under lock for every redirect.
	row.CanReuseKey = info[supplierKeyProof] != nil && (ch.Key == "" || supplierProvided(ch, supplierKeyProof, &ch.Key)) && supplierRebindOverrides(ch) == nil
	row.HasHeaderOverride = supplierProvided(ch, supplierHeaderProof, ch.HeaderOverride)
	row.HasParamOverride = supplierProvided(ch, supplierParamProof, ch.ParamOverride)
	if supplierProvided(ch, supplierOrgProof, ch.OpenAIOrganization) {
		row.OpenAIOrganization = *ch.OpenAIOrganization
	}
	proxy := supplierProxy(ch)
	row.HasProxy = supplierProvided(ch, supplierProxyProof, &proxy)
	// Keep masked summaries separate from fields consumed by API round trips.
	if row.HasProxy {
		if parsed, _, err := parseSupplierProxy(nil, &proxy); err == nil && parsed != nil {
			row.ProxyDisplay = parsed.Scheme + "://" + parsed.Host
		}
	}
	if row.HasHeaderOverride {
		var fields map[string]any
		if common.UnmarshalJsonStr(*ch.HeaderOverride, &fields) == nil {
			for name, value := range fields {
				if supplierHeaderAllowed(name, value) {
					row.HeaderOverrideNames = append(row.HeaderOverrideNames, name)
				}
			}
			slices.Sort(row.HeaderOverrideNames)
		}
	}
	if row.HasParamOverride {
		if v, err := cleanSupplierOption(ch.ParamOverride, maxSupplierOverrideBytes, supplierParamAllowed); err == nil && v != nil {
			row.ParamOverride = *v
		}
	}
	if ch.GetAutoBan() {
		row.AutoBan = 1
	}
	if ch.StatusCodeMapping != nil {
		if value, err := cleanSupplierOption(ch.StatusCodeMapping, 1024, supplierErrorMapping); err == nil && value != nil {
			row.StatusCodeMapping = *value
		}
	}
	row.MultiKey = ch.ChannelInfo.IsMultiKey
	row.Group, row.Weight, row.Priority = visibleOwnedRoute(ch, grants...)
	if row.Group != "" {
		if guards != nil {
			row.ProtectedUntil = guards[ch.Id]
		} else {
			row.ProtectedUntil = model.SupplierGuardUntil(model.DB, ch)
		}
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
	page, ok := listOwnedChannels(c, false)
	if !ok {
		return
	}
	stored := page.rows
	guards, err := model.SupplierGuardWindows(model.DB.WithContext(c.Request.Context()), stored)
	if err != nil {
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
	for i := range stored {
		row := summarizeWithGuards(&stored[i], guards, page.grant)
		row.ActivityAvailable = activityErr == nil
		if ts, ok := times[row.Id]; ok {
			row.LastCallAt = &ts
		}
		channels = append(channels, row)
	}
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
