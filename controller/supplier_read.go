package controller

import (
	"bytes"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Build the standard channel shape from a whitelist. Never serialize the raw
// row, even on PUT: it may hold system prompts, credentials and internal URLs.
func supplierChannelView(ch *model.Channel, grant ...model.SupplierGrant) gin.H {
	return supplierChannelWithGuards(ch, nil, grant...)
}
func supplierChannelWithGuards(ch *model.Channel, guards map[int]int64, grant ...model.SupplierGrant) gin.H {
	view := summarizeWithGuards(ch, guards, grant...)
	clean := model.Channel{Type: ch.Type}
	if view.Cloud != nil {
		_ = setOwnedCloudOptions(&clean, view.Cloud)
	}
	if view.AdvancedCustom != nil {
		_ = setOwnedAdvancedCustom(&clean, view.AdvancedCustom)
	}
	info := ch.ChannelInfo
	info.MultiKeyDisabledReason = nil
	mapping, _ := supplierDeploymentAliases(ch, ch.GetModelMapping())
	var testModel *string
	if ch.TestModel != nil && slices.Contains(ch.GetModels(), *ch.TestModel) {
		testModel = ch.TestModel
	}
	result := gin.H{
		"id": ch.Id, "name": ch.Name, "type": ch.Type, "base_url": view.BaseURL,
		"models": ch.Models, "status": ch.Status, "remark": ch.Remark, "key": "",
		"tag": ch.GetTag(), "model_mapping": mapping, "test_model": testModel,
		"created_time": ch.CreatedTime, "response_time": ch.ResponseTime, "test_time": ch.TestTime,
		"can_reuse_key": view.CanReuseKey, "has_header_override": view.HasHeaderOverride, "has_param_override": view.HasParamOverride, "has_proxy": view.HasProxy,
		"proxy_display": view.ProxyDisplay, "header_override_names": view.HeaderOverrideNames,
		"auto_ban": view.AutoBan, "openai_organization": view.OpenAIOrganization, "status_code_mapping": view.StatusCodeMapping,
		"balance": ch.Balance, "balance_updated_time": ch.BalanceUpdatedTime,
		"other": clean.Other, "settings": clean.OtherSettings, "channel_info": info,
		"group": view.Group, "priority": view.Priority, "weight": view.Weight,
		"protected_until": view.ProtectedUntil, "multi_key": view.MultiKey, "automation_state": view.AutomationState, "automation_reason": view.AutomationReason,
		"cooldown_until": view.CooldownUntil, "share_alert_at": view.ShareAlertAt, "service_state": view.ServiceState, "platform_blocked": view.PlatformBlocked,
	}
	if view.ParamOverride != "" {
		result["param_override"] = view.ParamOverride
	}
	return result
}

func supplierRows(c *gin.Context) *gorm.DB {
	return model.DB.WithContext(c.Request.Context()).Model(&model.Channel{}).
		Where("owner_user_id = ? AND owner_user_id > 0", c.GetInt("id"))
}

func supplierByID(c *gin.Context, withCredentials bool) (*model.Channel, bool) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		writeOwnedChannelMutationError(c, gorm.ErrRecordNotFound)
		return nil, false
	}
	q := supplierRows(c)
	if !withCredentials {
		q = q.Omit("key")
	}
	var ch model.Channel
	if err = q.Where("id = ?", id).Take(&ch).Error; err != nil {
		writeOwnedChannelMutationError(c, err)
		return nil, false
	}
	return &ch, true
}

func SupplierChannel(c *gin.Context) {
	if ch, ok := supplierByID(c, false); ok {
		common.ApiSuccess(c, supplierChannelView(ch, supplierReadGrant(c)))
	}
}

func SupplierChannels(c *gin.Context) {
	page, ok := listOwnedChannels(c, true)
	if !ok {
		return
	}
	guards, err := model.SupplierGuardWindows(model.DB.WithContext(c.Request.Context()), page.rows)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	items := make([]gin.H, 0, len(page.rows))
	for i := range page.rows {
		items = append(items, supplierChannelWithGuards(&page.rows[i], guards, page.grant))
	}
	page.SetItems(items)
	common.ApiSuccess(c, page)
}

func SupplierModels(c *gin.Context) {
	var rows []model.Channel
	if err := supplierRows(c).Where("status = ? AND platform_blocked = ? AND owned_approved_at > 0 AND weight > 0", common.ChannelStatusEnabled, false).
		Select("models", "group").Find(&rows).Error; err != nil {
		common.ApiErrorT(c, "Failed to load channel")
		return
	}
	names := make([]string, 0)
	for _, row := range rows {
		if len(row.GetGroups()) > 0 {
			names = append(names, row.GetModels()...)
		}
	}
	slices.Sort(names)
	common.ApiSuccess(c, slices.Compact(names))
}

// Only a fixed, bounded, owner-authorized smoke request is allowed. No
// caller-controlled prompt, headers, destination or platform test account.
func SupplierTestChannel(c *gin.Context) {
	ch, ok := supplierByID(c, true)
	if !ok {
		return
	}
	strict, valid := parseChannelTestCompletion(c)
	if !valid {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	name := strings.TrimSpace(c.Query("model"))
	if name == "" && ch.TestModel != nil && slices.Contains(ch.GetModels(), *ch.TestModel) {
		name = *ch.TestModel
	}
	if name == "" && len(ch.GetModels()) > 0 {
		name = ch.GetModels()[0]
	}
	endpoint := constant.EndpointType(c.Query("endpoint_type"))
	stream, _ := strconv.ParseBool(c.Query("stream"))
	if name == "" || !slices.Contains(ch.GetModels(), name) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if !middleware.AllowOwnedChannelProbe(c) {
		return
	}
	probes, err := probeOwnedChannelEndpoints(c.Request.Context(), ch, nil, []string{name}, endpoint, stream, ownedProbeManual)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	result := probes[0]
	resp := gin.H{
		"success": result.Error == "", "message": result.Error, "time": result.Time,
		"total": result.Total, "succeeded": result.Succeeded, "failed": result.Failed, "skipped": result.Skipped,
	}
	if result.ErrorCode != "" {
		resp["error_code"] = result.ErrorCode
	}
	if result.SkippedReason != "" {
		resp["skipped_reason"] = result.SkippedReason
	}
	if strict && result.Error == "" {
		resp["completed"] = true
	}
	c.JSON(http.StatusOK, resp)
}

func validSupplierTestStream(body []byte, endpoint constant.EndpointType) bool {
	if endpoint == constant.EndpointTypeOpenAIResponse {
		return validateAstraTestCompletion(body) == nil
	}
	visible, finished, done := false, false, false
	for line := range bytes.SplitSeq(body, []byte{'\n'}) {
		payload, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
		if !ok {
			continue
		}
		payload = bytes.TrimSpace(payload)
		if done {
			return false
		}
		if bytes.Equal(payload, []byte("[DONE]")) {
			done = true
			continue
		}
		var event struct {
			Error   any `json:"error"`
			Choices []struct {
				Delta  struct{ Content string } `json:"delta"`
				Finish string                   `json:"finish_reason"`
			} `json:"choices"`
		}
		if common.Unmarshal(payload, &event) != nil || event.Error != nil {
			return false
		}
		for _, choice := range event.Choices {
			visible = visible || strings.TrimSpace(choice.Delta.Content) != ""
			if choice.Finish != "" && choice.Finish != "stop" && choice.Finish != "length" {
				return false
			}
			finished = finished || choice.Finish != ""
		}
	}
	return visible && finished && done
}

func SupplierFetchModels(c *gin.Context) {
	var preview ownedModelPreview
	if c.Request.Method == http.MethodGet {
		ch, ok := supplierByID(c, false)
		if !ok {
			return
		}
		preview.ChannelID, preview.Type, preview.BaseURL = ch.Id, ch.Type, ch.GetBaseURL()
	} else {
		var req struct {
			fetchModelsRequest
			Setting *string `json:"setting"`
		}
		if common.DecodeJsonBody(c.Request.Body, &req) != nil || req.ChannelID < 0 || req.TaskPluginKey != "" {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		preview.ChannelID, preview.Type, preview.Key = req.ChannelID, req.Type, req.Key
		preview.Proxy, preview.Setting, preview.HeaderOverride = req.Proxy, req.Setting, req.HeaderOverride
		if req.BaseURL != nil {
			preview.BaseURL = *req.BaseURL
		}
		if req.ChannelID > 0 && (req.Type == 0 || req.BaseURL == nil) {
			var stored model.Channel
			if err := supplierRows(c).Select("type", "base_url").Where("id = ?", req.ChannelID).Take(&stored).Error; err != nil {
				writeOwnedChannelMutationError(c, err)
				return
			}
			if req.Type == 0 {
				preview.Type = stored.Type
			}
			if req.BaseURL == nil {
				preview.BaseURL = stored.GetBaseURL()
			}
		}
		if preview.BaseURL == "" && preview.ChannelID == 0 {
			preview.BaseURL = constant.GetChannelBaseURL(req.Type)
		}
		if req.AdvancedCustom != nil && *req.AdvancedCustom != "" && common.UnmarshalJsonStr(*req.AdvancedCustom, &preview.AdvancedCustom) != nil {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
	}
	fetchOwnedModels(c, preview)
}
