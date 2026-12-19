package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/ollama"
	"github.com/QuantumNous/new-api/relay/channel/vertex"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type OpenAIModel struct {
	ID         string         `json:"id"`
	Object     string         `json:"object"`
	Created    int64          `json:"created"`
	OwnedBy    string         `json:"owned_by"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	Permission []struct {
		ID                 string `json:"id"`
		Object             string `json:"object"`
		Created            int64  `json:"created"`
		AllowCreateEngine  bool   `json:"allow_create_engine"`
		AllowSampling      bool   `json:"allow_sampling"`
		AllowLogprobs      bool   `json:"allow_logprobs"`
		AllowSearchIndices bool   `json:"allow_search_indices"`
		AllowView          bool   `json:"allow_view"`
		AllowFineTuning    bool   `json:"allow_fine_tuning"`
		Organization       string `json:"organization"`
		Group              string `json:"group"`
		IsBlocking         bool   `json:"is_blocking"`
	} `json:"permission"`
	Root   string `json:"root"`
	Parent string `json:"parent"`
}

type OpenAIModelsResponse struct {
	Data    []OpenAIModel `json:"data"`
	Success bool          `json:"success"`
}

func parseStatusFilter(statusParam string) int {
	switch strings.ToLower(statusParam) {
	case "enabled", "1":
		return common.ChannelStatusEnabled
	case "disabled", "0":
		return 0
	default:
		return -1
	}
}

func clearChannelInfo(channel *model.Channel) {
	channel.BalanceDetail = channel.GetBalanceDetail()
	if channel.ChannelInfo.IsMultiKey {
		channel.ChannelInfo.MultiKeyDisabledReason = nil
		channel.ChannelInfo.MultiKeyDisabledTime = nil
	}
}

func channelIDsFromChannels(channels []*model.Channel) []int {
	ids := make([]int, 0, len(channels))
	for _, channel := range channels {
		if channel != nil && channel.Id > 0 {
			ids = append(ids, channel.Id)
		}
	}
	return ids
}

func closeActiveChannelWebSockets(channelIDs []int) {
	service.CloseActiveWebSocketsForChannels(channelIDs, service.ChannelDisabledCloseReason)
}

func hasEnabledMultiKey(channel *model.Channel) bool {
	if channel == nil || !channel.ChannelInfo.IsMultiKey {
		return true
	}
	keys := channel.GetKeys()
	if len(keys) == 0 {
		return false
	}
	for i := range keys {
		if channel.ChannelInfo.MultiKeyStatusList == nil {
			return true
		}
		if status, ok := channel.ChannelInfo.MultiKeyStatusList[i]; !ok || status == common.ChannelStatusEnabled {
			return true
		}
	}
	return false
}

func disableMultiKeyChannelIfUnavailable(channel *model.Channel) bool {
	if channel == nil || !channel.ChannelInfo.IsMultiKey || hasEnabledMultiKey(channel) {
		return false
	}
	if channel.Status != common.ChannelStatusEnabled {
		return true
	}
	channel.Status = common.ChannelStatusManuallyDisabled
	info := channel.GetOtherInfo()
	info["status_reason"] = model.ChannelStatusReasonAllKeysDisabled
	info["status_time"] = common.GetTimestamp()
	channel.SetOtherInfo(info)
	return true
}

func restoreMultiKeyChannelIfAvailable(channel *model.Channel) {
	if channel.PlatformBlocked || (channel.OwnerUserID != 0 && (channel.OwnedApprovedAt <= 0 || !channel.HasOwnedRouteAssignment())) {
		return
	}
	// Manual key disables and request-driven key failures both record the
	// all-keys reason; any later manual channel disable replaces it.
	disabled := channel.Status == common.ChannelStatusManuallyDisabled || channel.Status == common.ChannelStatusAutoDisabled
	if !disabled || !hasEnabledMultiKey(channel) {
		return
	}
	info := channel.GetOtherInfo()
	if info["status_reason"] != model.ChannelStatusReasonAllKeysDisabled {
		return
	}
	channel.Status = common.ChannelStatusEnabled
	info["status_reason"] = ""
	info["status_time"] = common.GetTimestamp()
	channel.SetOtherInfo(info)
}

// saveManagedKeyStatus runs change on the stored multi-key channel and writes
// the key statuses, channel status and status reason it leaves. A change
// another writer, on any node, makes to other_info meanwhile, such as a
// balance query, is kept.
func saveManagedKeyStatus(channelID int, change func(stored *model.Channel) error) error {
	statusChanged, enabled := false, false
	written, err := model.UpdateChannelOtherInfo(channelID, func(stored *model.Channel) (map[string]any, error) {
		status := stored.Status
		if err := change(stored); err != nil {
			return nil, err
		}
		statusChanged = stored.OwnerUserID == 0 && stored.Status != status
		enabled = stored.Status == common.ChannelStatusEnabled
		return map[string]any{"status": stored.Status, "channel_info": stored.ChannelInfo}, nil
	})
	if err != nil || !written {
		return err
	}
	model.BumpSyncTopic(model.SyncTopicChannels)
	if statusChanged {
		return model.UpdateAbilityStatus(channelID, enabled)
	}
	return nil
}

func applyChannelStatusFilter(query *gorm.DB, statusFilter int) *gorm.DB {
	if statusFilter == common.ChannelStatusEnabled {
		return query.Where("status = ?", common.ChannelStatusEnabled)
	}
	if statusFilter == 0 {
		return query.Where("status != ?", common.ChannelStatusEnabled)
	}
	return query
}

func buildChannelListQuery(scope model.ChannelOwnerScope, group string, statusFilter int, typeFilter int) *gorm.DB {
	query := scope.Apply(model.DB.Model(&model.Channel{}))
	query = model.ApplyChannelGroupFilter(query, group)
	query = applyChannelStatusFilter(query, statusFilter)
	if typeFilter >= 0 {
		query = query.Where("type = ?", typeFilter)
	}
	return query
}

func GetChannelOps(c *gin.Context) {
	snapshot := model.CurrentRequestPolicy()
	automaticDisable, source := snapshot.AutoDisable, "global"
	if value, present := c.GetQuery("auto_ban"); present {
		autoBan, err := strconv.ParseBool(value)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		automaticDisable = snapshot.AutoDisable && autoBan
		if snapshot.AutoDisable {
			source = "global_and_channel"
			if !autoBan {
				source = "channel"
			}
		}
	}
	common.ApiSuccess(c, gin.H{
		"retry_times":    snapshot.RetryTimes,
		"request_policy": gin.H{"automatic_disable": automaticDisable, "source": source},
	})
}

func GetChannelDefaultBaseURLs(c *gin.Context) {
	baseURLs := make(map[int]string)
	for channelType, baseURL := range constant.ChannelBaseURLs {
		if baseURL != "" {
			baseURLs[channelType] = baseURL
		}
	}
	common.ApiSuccess(c, baseURLs)
}

func GetAllChannels(c *gin.Context) {
	owner, ok := rootChannelOwnerFilter(c)
	if !ok {
		return
	}
	scope := model.ChannelOwnerScope{OwnerID: owner}
	pageInfo := common.GetPageQuery(c)
	channelData := make([]*model.Channel, 0)
	idSort, _ := strconv.ParseBool(c.Query("id_sort"))
	sortOptions := model.NewChannelSortOptions(c.Query("sort_by"), c.Query("sort_order"), idSort)
	enableTagMode, _ := strconv.ParseBool(c.Query("tag_mode"))
	groupFilter := model.NormalizeChannelGroupFilter(c.Query("group"))
	statusParam := c.Query("status")
	// statusFilter: -1 all, 1 enabled, 0 disabled (include auto & manual)
	statusFilter := parseStatusFilter(statusParam)
	// type filter
	typeStr := c.Query("type")
	typeFilter := -1
	if typeStr != "" {
		if t, err := strconv.Atoi(typeStr); err == nil {
			typeFilter = t
		}
	}

	var total int64

	if enableTagMode {
		tags, err := model.GetPaginatedChannelTags(buildChannelListQuery(scope, groupFilter, statusFilter, typeFilter), pageInfo.GetStartIdx(), pageInfo.GetPageSize())
		if err != nil {
			common.SysError(common.LogText("failed to get paginated tags: %s", err.Error()))
			common.ApiErrorT(c, "Failed to fetch tags. Please try again later")
			return
		}
		total, err = model.CountChannelTags(buildChannelListQuery(scope, groupFilter, statusFilter, typeFilter))
		if err != nil {
			common.SysError(common.LogText("failed to count tags: %s", err.Error()))
			common.ApiErrorT(c, "Failed to count tags. Please try again later")
			return
		}
		for _, tag := range tags {
			if tag == nil || *tag == "" {
				continue
			}
			var tagChannels []*model.Channel
			err := sortOptions.Apply(buildChannelListQuery(scope, groupFilter, statusFilter, typeFilter).Where("tag = ?", *tag)).
				Omit("key").
				Find(&tagChannels).Error
			if err != nil {
				common.SysError(common.LogText("failed to get channels by tag: %s", err.Error()))
				common.ApiErrorT(c, "Failed to fetch channels with this tag. Please try again later")
				return
			}
			channelData = append(channelData, tagChannels...)
		}
	} else {
		if err := buildChannelListQuery(scope, groupFilter, statusFilter, typeFilter).Count(&total).Error; err != nil {
			common.SysError(common.LogText("failed to count channels: %s", err.Error()))
			common.ApiErrorT(c, "Failed to count channels. Please try again later")
			return
		}

		err := sortOptions.Apply(buildChannelListQuery(scope, groupFilter, statusFilter, typeFilter)).
			Limit(pageInfo.GetPageSize()).
			Offset(pageInfo.GetStartIdx()).
			Omit("key").
			Find(&channelData).Error
		if err != nil {
			common.SysError(common.LogText("failed to get channels: %s", err.Error()))
			common.ApiErrorT(c, "Failed to fetch channels. Please try again later")
			return
		}
	}

	items, err := channelListItems(c, channelData)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	countQuery := buildChannelListQuery(scope, groupFilter, statusFilter, -1)
	var results []struct {
		Type  int64
		Count int64
	}
	if err := countQuery.Select("type, count(*) as count").Group("type").Find(&results).Error; err != nil {
		common.SysError(common.LogText("failed to count channel types: %s", err.Error()))
		common.ApiErrorT(c, "Failed to count channel types. Please try again later")
		return
	}
	typeCounts := make(map[int64]int64)
	for _, r := range results {
		typeCounts[r.Type] = r.Count
	}
	common.ApiSuccess(c, gin.H{
		"items":       items,
		"total":       total,
		"page":        pageInfo.GetPage(),
		"page_size":   pageInfo.GetPageSize(),
		"type_counts": typeCounts,
	})
	return
}

func buildFetchModelsHeaders(channel *model.Channel, key string) (http.Header, error) {
	var headers http.Header
	switch channel.Type {
	case constant.ChannelTypeAnthropic:
		headers = GetClaudeAuthHeader(key)
	default:
		headers = GetAuthHeader(key)
	}

	if err := applyFetchModelsHeaderOverrides(channel, key, headers); err != nil {
		return nil, err
	}
	return headers, nil
}

func applyFetchModelsHeaderOverrides(channel *model.Channel, key string, headers http.Header) error {
	info := &relaycommon.RelayInfo{
		IsChannelTest: true,
		ChannelMeta: &relaycommon.ChannelMeta{
			ApiKey:          key,
			HeadersOverride: channel.GetHeaderOverride(),
		},
	}
	overrides, err := relaychannel.ResolveHeaderOverride(info, nil)
	if err != nil {
		return err
	}
	for name, value := range overrides {
		headers.Set(name, value)
	}

	return nil
}

func FetchUpstreamModels(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}

	channel, err := model.GetChannelById(id, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	ids, err := fetchChannelUpstreamModelIDs(channel)
	if err != nil {
		common.ApiErrorT(c, "Failed to fetch models: {{error}}", map[string]any{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    ids,
	})
}

func FixChannelsAbilities(c *gin.Context) {
	success, fails, err := model.FixAbility()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"success": success,
			"fails":   fails,
		},
	})
}

func SearchChannels(c *gin.Context) {
	owner, ok := rootChannelOwnerFilter(c)
	if !ok {
		return
	}
	scope := model.ChannelOwnerScope{OwnerID: owner, AllowKeyLookup: c.GetInt("role") == common.RoleRootUser,
		AllowPlatformKeyLookup: c.GetInt("role") == common.RoleAdminUser}
	keyword := c.Query("keyword")
	// Keep legacy GET clients working. The web editor sends search terms in
	// the body to keep exact keys out of browser history and proxy access logs.
	if c.Request.Method == http.MethodPost {
		var body struct {
			Keyword string `json:"keyword"`
		}
		if c.Request.URL.Query().Has("keyword") || c.ShouldBindJSON(&body) != nil || strings.TrimSpace(body.Keyword) == "" {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
		keyword = body.Keyword
	}
	group := c.Query("group")
	modelKeyword := c.Query("model")
	statusParam := c.Query("status")
	statusFilter := parseStatusFilter(statusParam)
	idSort, _ := strconv.ParseBool(c.Query("id_sort"))
	sortOptions := model.NewChannelSortOptions(c.Query("sort_by"), c.Query("sort_order"), idSort)
	enableTagMode, _ := strconv.ParseBool(c.Query("tag_mode"))
	channelData := make([]*model.Channel, 0)
	if enableTagMode {
		tags, err := scope.SearchTags(keyword, group, modelKeyword, idSort)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		for _, tag := range tags {
			if tag != nil && *tag != "" {
				var tagChannels []*model.Channel
				err := sortOptions.Apply(buildChannelListQuery(scope, group, -1, -1).Where("tag = ?", *tag)).
					Omit("key").
					Find(&tagChannels).Error
				if err != nil {
					common.ApiError(c, err)
					return
				}
				channelData = append(channelData, tagChannels...)
			}
		}
	} else {
		channels, err := scope.SearchChannels(keyword, group, modelKeyword, idSort, sortOptions)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		channelData = channels
	}

	if statusFilter == common.ChannelStatusEnabled || statusFilter == 0 {
		filtered := make([]*model.Channel, 0, len(channelData))
		for _, ch := range channelData {
			if statusFilter == common.ChannelStatusEnabled && ch.Status != common.ChannelStatusEnabled {
				continue
			}
			if statusFilter == 0 && ch.Status == common.ChannelStatusEnabled {
				continue
			}
			filtered = append(filtered, ch)
		}
		channelData = filtered
	}

	// calculate type counts for search results
	typeCounts := make(map[int64]int64)
	for _, channel := range channelData {
		typeCounts[int64(channel.Type)]++
	}

	typeParam := c.Query("type")
	typeFilter := -1
	if typeParam != "" {
		if tp, err := strconv.Atoi(typeParam); err == nil {
			typeFilter = tp
		}
	}

	if typeFilter >= 0 {
		filtered := make([]*model.Channel, 0, len(channelData))
		for _, ch := range channelData {
			if ch.Type == typeFilter {
				filtered = append(filtered, ch)
			}
		}
		channelData = filtered
	}

	page, _ := strconv.Atoi(c.DefaultQuery("p", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}

	total := len(channelData)
	startIdx := min((page-1)*pageSize, total)
	endIdx := min(startIdx+pageSize, total)

	pagedData := channelData[startIdx:endIdx]

	items, err := channelListItems(c, pagedData)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"items":       items,
			"total":       total,
			"type_counts": typeCounts,
		},
	})
	return
}

func GetChannel(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	channel, err := model.GetChannelById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if channel != nil {
		clearChannelInfo(channel)
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    channel,
	})
	return
}

// GetChannelKey 获取渠道密钥（需要通过安全验证中间件）
// 此函数依赖 SecureVerificationRequired 中间件，确保用户已通过安全验证
func GetChannelKey(c *gin.Context) {
	channelId, err := strconv.Atoi(c.Param("id"))
	if err != nil || channelId <= 0 {
		common.ApiErrorT(c, "Invalid channel ID")
		return
	}

	// 获取渠道信息（包含密钥）
	channel, err := model.GetChannelById(channelId, true)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Channel does not exist")
		return
	}
	if err != nil {
		writeSecurityOperationError(c, err)
		return
	}

	if channel.OwnerUserID != 0 {
		err = model.OwnedChannelTransaction(c.Request.Context(), 0, channelId, func(tx *gorm.DB, current *model.Channel) error {
			channel = current
			return writeOwnedAudit(c, tx, current, "channel.key_view", "view", nil, nil)
		})
		if err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
		markAuditLogged(c)
	} else {
		recordManageAudit(c, "channel.key_view", map[string]any{"id": channelId, "name": channel.Name})
	}

	// 返回渠道密钥
	// A plugin credential shows as its summary, never its secrets.
	common.ApiSuccessT(c, "Fetched successfully", map[string]any{
		"key": jsplugin.RedactCredentialLines(channel.Key),
	})
}

// maxTaskExtendPluginKeys bounds the plugins one New API channel can be
// extended with; it comfortably covers every built-in and installed plugin.
const maxTaskExtendPluginKeys = 32

// normalizePluginConfig validates the plugin config in the channel's settings
// and stores it as the schema reads it: declared properties only, defaults
// left to the read.
func normalizePluginConfig(channel *model.Channel, plugin *jsplugin.LoadedPlugin) error {
	otherSettings := channel.GetOtherSettings()
	config, err := plugin.ValidateChannelConfig(otherSettings.PluginConfig)
	if err != nil {
		return common.NewMessage("Invalid plugin config: {{error}}", map[string]any{"error": err.Error()})
	}
	if plugin.Meta.ChannelConfig == nil || string(config) == "{}" {
		config = nil
	}
	if !bytes.Equal(config, otherSettings.PluginConfig) {
		otherSettings.PluginConfig = config
		channel.SetOtherSettings(otherSettings)
	}
	return nil
}

func validateVertexRegions(raw string) error {
	if raw == "" {
		return common.NewMessage("Deployment region cannot be empty")
	}

	regionMap, err := common.StrToMap(raw)
	if err != nil {
		return common.NewMessage("Deployment region must be valid JSON, for example {{example}}", map[string]any{"example": `{"default": "us-central1", "region2": "us-east1"}`})
	}

	if regionMap["default"] == nil {
		return common.NewMessage("Deployment region must include a default field")
	}

	for _, value := range regionMap {
		region, ok := value.(string)
		if !ok || !vertex.ValidRegion(region) {
			return common.NewMessage("Invalid cloud upstream configuration or credential format")
		}
	}
	return nil
}

// validateChannel 通用的渠道校验函数
func validateChannel(channel *model.Channel, isAdd bool) error {
	if channel == nil {
		return fmt.Errorf("channel cannot be empty")
	}

	// 校验 channel settings
	if err := channel.ValidateSettings(); err != nil {
		return common.NewMessage("Invalid channel settings format: {{error}}", map[string]any{"error": err.Error()})
	}
	if channel.Type == constant.ChannelTypeTaskPlugin {
		pluginKey := strings.TrimSpace(channel.GetSetting().TaskPluginKey)
		if pluginKey == "" {
			return fmt.Errorf("task plugin key is required")
		}
		if len(pluginKey) > 30 {
			return fmt.Errorf("task plugin key must not exceed 30 characters")
		}
		plugin, ok := jsplugin.DefaultRegistry.Get(pluginKey)
		if !ok {
			return fmt.Errorf("task plugin %q is not registered", pluginKey)
		}
		if !plugin.Meta.HasTaskPart() && !plugin.Meta.HasProviderPart() {
			return common.NewMessage("Plugin {{plugin}} only processes requests and cannot be a channel type", map[string]any{"plugin": pluginKey})
		}
		if channel.BaseURL == nil || strings.TrimSpace(*channel.BaseURL) == "" {
			// The plugin default is persisted onto the channel instead of being
			// resolved per request, so the destination host stays an auditable
			// channel property that only an administrator edit can change.
			if plugin.Meta.BaseURL == "" {
				return fmt.Errorf("base URL is required for task plugin channels")
			}
			defaultBaseURL := plugin.Meta.BaseURL
			channel.BaseURL = &defaultBaseURL
		}
		if err := normalizePluginConfig(channel, plugin); err != nil {
			return err
		}
	}

	setting := channel.GetSetting()
	if len(setting.RequestPlugins) > 0 {
		saved := map[string]bool{}
		for _, instance := range request_plugin_setting.GetInstances() {
			saved[instance.ID] = true
		}
		bound := make(map[string]bool, len(setting.RequestPlugins))
		for _, id := range setting.RequestPlugins {
			if !saved[id] {
				return common.NewMessage("Request plugin instance {{id}} does not exist", map[string]any{"id": id})
			}
			if bound[id] {
				return common.NewMessage("Request plugin instance {{id}} is bound more than once", map[string]any{"id": id})
			}
			bound[id] = true
		}
	}
	if channel.Type != constant.ChannelTypeNewAPI && len(setting.TaskExtendPluginKeys) > 0 {
		return fmt.Errorf("task_extend_plugin_keys is only supported on New API channels")
	}
	if channel.Type == constant.ChannelTypeNewAPI {
		if len(setting.TaskExtendPluginKeys) > maxTaskExtendPluginKeys {
			return fmt.Errorf("task_extend_plugin_keys must not exceed %d plugins", maxTaskExtendPluginKeys)
		}
		// The single key stays valid on a New API channel, so both bindings are
		// checked as one set.
		keys := setting.TaskExtendPluginKeys
		if setting.TaskPluginKey != "" {
			keys = append([]string{setting.TaskPluginKey}, keys...)
		}
		bound := make(map[string]struct{}, len(keys))
		for _, key := range keys {
			if key == "" || key != strings.TrimSpace(key) {
				return fmt.Errorf("task plugin key %q is invalid", key)
			}
			if len(key) > 30 {
				return fmt.Errorf("task plugin key must not exceed 30 characters")
			}
			if _, duplicate := bound[key]; duplicate {
				return fmt.Errorf("task plugin %q is bound more than once", key)
			}
			plugin, ok := jsplugin.DefaultRegistry.Get(key)
			if !ok {
				return fmt.Errorf("task plugin %q is not registered", key)
			}
			if !plugin.Meta.SupportsUpstream(jsplugin.UpstreamKindNewAPI) {
				return fmt.Errorf("task plugin %q does not support a New API upstream and cannot be bound to a New API channel", key)
			}
			bound[key] = struct{}{}
		}
	}

	if channel.Type == constant.ChannelTypeNewAPI && strings.TrimSpace(channel.GetBaseURL()) == "" {
		return fmt.Errorf("New API channel base URL cannot be empty")
	}
	if channel.Type == constant.ChannelTypeVLLM && strings.TrimSpace(channel.GetBaseURL()) == "" {
		return fmt.Errorf("vLLM channel base URL cannot be empty")
	}
	if channel.Type == constant.ChannelTypeSGLang && strings.TrimSpace(channel.GetBaseURL()) == "" {
		return fmt.Errorf("SGLang channel base URL cannot be empty")
	}

	// 如果是添加操作，检查 channel 和 key 是否为空
	if isAdd {
		// A channel of a plugin that logs in may start without a key.
		if channel.Key == "" && !service.ChannelSupportsPluginLogin(channel) {
			return fmt.Errorf("channel cannot be empty")
		}
		if err := service.CheckSubmittedPluginCredentials(channel.Type, channel.GetSetting().TaskPluginKey, channel.Key, ""); err != nil {
			return err
		}

		// 检查模型名称长度是否超过 255
		for _, m := range channel.GetModels() {
			if len(m) > 255 {
				return common.NewMessage("Model name is too long: {{model}}", map[string]any{"model": m})
			}
		}
	}

	// VertexAI 特殊校验
	if channel.Type == constant.ChannelTypeVertexAi {
		if err := validateVertexRegions(channel.Other); err != nil {
			return err
		}

		switch channel.GetOtherSettings().VertexAPIVersion {
		case "", "v1", "v1beta1":
		default:
			return common.NewMessage("Vertex AI API version must be v1 or v1beta1")
		}
	}

	// Codex OAuth key validation (optional, only when JSON object is provided)
	if channel.Type == constant.ChannelTypeCodex {
		trimmedKey := strings.TrimSpace(channel.Key)
		if isAdd || trimmedKey != "" {
			if !strings.HasPrefix(trimmedKey, "{") {
				return fmt.Errorf("Codex key must be a valid JSON object")
			}
			var keyMap map[string]any
			if err := common.Unmarshal([]byte(trimmedKey), &keyMap); err != nil {
				return fmt.Errorf("Codex key must be a valid JSON object")
			}
			if v, ok := keyMap["access_token"]; !ok || v == nil || strings.TrimSpace(fmt.Sprintf("%v", v)) == "" {
				return fmt.Errorf("Codex key JSON must include access_token")
			}
			if v, ok := keyMap["account_id"]; !ok || v == nil || strings.TrimSpace(fmt.Sprintf("%v", v)) == "" {
				return fmt.Errorf("Codex key JSON must include account_id")
			}
		}
	}

	return nil
}

func RefreshCodexChannelCredential(c *gin.Context) {
	channelId, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, fmt.Errorf("invalid channel id: %w", err))
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()

	oauthKey, ch, err := service.RefreshCodexChannelCredential(ctx, channelId, service.CodexCredentialRefreshOptions{ResetCaches: true})
	if err != nil {
		common.SysError(common.LogText("failed to refresh codex channel credential: %s", err.Error()))
		common.ApiErrorT(c, "Failed to refresh credentials. Please try again later")
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "refreshed",
		"data": gin.H{
			"expires_at":   oauthKey.Expired,
			"last_refresh": oauthKey.LastRefresh,
			"account_id":   oauthKey.AccountID,
			"email":        oauthKey.Email,
			"channel_id":   ch.Id,
			"channel_type": ch.Type,
			"channel_name": ch.Name,
		},
	})
}

type AddChannelRequest struct {
	Mode                      string                `json:"mode"`
	MultiKeyMode              constant.MultiKeyMode `json:"multi_key_mode"`
	BatchAddSetKeyPrefix2Name bool                  `json:"batch_add_set_key_prefix_2_name"`
	Channel                   *model.Channel        `json:"channel"`
}

func getVertexArrayKeys(keys string) ([]string, []int, error) {
	if keys == "" {
		return nil, nil, nil
	}
	var keyArray []any
	err := common.Unmarshal([]byte(keys), &keyArray)
	if err != nil {
		return nil, nil, common.NewMessage("Batch-adding Vertex AI keys requires a JSON array, for example {{example}}. Check the input: {{error}}", map[string]any{"example": "[{key1}, {key2}...]", "error": err.Error()})
	}
	cleanKeys := make([]string, 0, len(keyArray))
	inputIndices := make([]int, 0, len(keyArray))
	for i, key := range keyArray {
		var keyStr string
		switch v := key.(type) {
		case string:
			keyStr = strings.TrimSpace(v)
		default:
			bytes, err := common.Marshal(v)
			if err != nil {
				return nil, nil, common.NewMessage("Failed to encode Vertex AI key JSON: {{error}}", map[string]any{"error": err.Error()})
			}
			keyStr = string(bytes)
		}
		if keyStr != "" {
			cleanKeys = append(cleanKeys, keyStr)
			inputIndices = append(inputIndices, i)
		}
	}
	if len(cleanKeys) == 0 {
		return nil, nil, common.NewMessage("Vertex AI keys for batch adding cannot be empty")
	}
	return cleanKeys, inputIndices, nil
}

func AddChannel(c *gin.Context) {
	addChannelRequest := AddChannelRequest{}
	err := c.ShouldBindJSON(&addChannelRequest)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if addChannelRequest.Channel != nil {
		addChannelRequest.Channel.OwnerUserID = 0
		addChannelRequest.Channel.OwnedApprovedAt = 0
		info := addChannelRequest.Channel.GetOtherInfo()
		if model.StripManagedChannelInfo(info) {
			addChannelRequest.Channel.SetOtherInfo(info)
		}
	}

	// Binding a plugin needs the same permission on a New API channel as the
	// type-61 channel dedicated to it.
	if addChannelRequest.Channel != nil &&
		(addChannelRequest.Channel.Type == constant.ChannelTypeTaskPlugin || len(addChannelRequest.Channel.GetSetting().TaskPluginBindings()) > 0) &&
		!authz.Can(c.GetInt("id"), c.GetInt("role"), authz.TaskPluginBind) {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "task plugin channels require the task_plugin.bind permission",
		})
		return
	}

	baseURLFromPluginDefault := addChannelRequest.Channel != nil &&
		addChannelRequest.Channel.Type == constant.ChannelTypeTaskPlugin &&
		(addChannelRequest.Channel.BaseURL == nil || strings.TrimSpace(*addChannelRequest.Channel.BaseURL) == "")
	// 使用统一的校验函数
	if err := validateChannel(addChannelRequest.Channel, true); err != nil {
		common.ApiError(c, err)
		return
	}
	if err := checkPluginChannelKeys(c, addChannelRequest.Channel, addChannelRequest.Channel.Key, ""); err != nil {
		common.ApiError(c, err)
		return
	}

	// A channel of a plugin that logs in may start without a key and wait for
	// a login; batch mode makes one channel per key, so it still needs keys.
	keyless := strings.TrimSpace(addChannelRequest.Channel.Key) == "" && service.ChannelSupportsPluginLogin(addChannelRequest.Channel)
	if keyless && addChannelRequest.Mode == "batch" {
		common.ApiError(c, fmt.Errorf("channel cannot be empty"))
		return
	}

	addChannelRequest.Channel.CreatedTime = common.GetTimestamp()
	keys := make([]string, 0)
	inputIndices := make([]int, 0)
	switch addChannelRequest.Mode {
	case "multi_to_single":
		addChannelRequest.Channel.ChannelInfo.IsMultiKey = true
		addChannelRequest.Channel.ChannelInfo.MultiKeyMode = addChannelRequest.MultiKeyMode
		if addChannelRequest.Channel.Type == constant.ChannelTypeVertexAi && addChannelRequest.Channel.GetOtherSettings().VertexKeyType != dto.VertexKeyTypeAPIKey {
			array, indices, err := getVertexArrayKeys(addChannelRequest.Channel.Key)
			if err != nil {
				common.ApiError(c, err)
				return
			}
			addChannelRequest.Channel.ChannelInfo.MultiKeySize = len(array)
			addChannelRequest.Channel.Key = strings.Join(array, "\n")
			inputIndices = indices
		} else {
			cleanKeys := make([]string, 0)
			for i, key := range strings.Split(addChannelRequest.Channel.Key, "\n") {
				if key == "" {
					continue
				}
				key = strings.TrimSpace(key)
				cleanKeys = append(cleanKeys, key)
				inputIndices = append(inputIndices, i)
			}
			addChannelRequest.Channel.ChannelInfo.MultiKeySize = len(cleanKeys)
			addChannelRequest.Channel.Key = strings.Join(cleanKeys, "\n")
		}
		keys = []string{addChannelRequest.Channel.Key}
	case "batch":
		if addChannelRequest.Channel.Type == constant.ChannelTypeVertexAi && addChannelRequest.Channel.GetOtherSettings().VertexKeyType != dto.VertexKeyTypeAPIKey {
			// multi json
			keys, inputIndices, err = getVertexArrayKeys(addChannelRequest.Channel.Key)
			if err != nil {
				common.ApiError(c, err)
				return
			}
		} else {
			keys = strings.Split(addChannelRequest.Channel.Key, "\n")
			for i := range keys {
				inputIndices = append(inputIndices, i)
			}
		}
	case "single":
		keys = []string{addChannelRequest.Channel.Key}
		inputIndices = []int{0}
	default:
		common.ApiErrorT(c, "Unsupported add mode")
		return
	}

	channels := make([]model.Channel, 0, len(keys))
	channelInputIndices := make([][]int, 0, len(keys))
	for i, key := range keys {
		if key == "" {
			continue
		}
		localChannel := addChannelRequest.Channel
		localChannel.Key = key
		if addChannelRequest.BatchAddSetKeyPrefix2Name && len(keys) > 1 {
			keyPrefix := localChannel.Key
			if len(localChannel.Key) > 8 {
				keyPrefix = localChannel.Key[:8]
			}
			localChannel.Name = fmt.Sprintf("%s %s", localChannel.Name, keyPrefix)
		}
		channels = append(channels, *localChannel)
		if addChannelRequest.Mode == "multi_to_single" {
			channelInputIndices = append(channelInputIndices, inputIndices)
		} else {
			channelInputIndices = append(channelInputIndices, []int{inputIndices[i]})
		}
	}
	if keyless && len(channels) == 0 {
		addChannelRequest.Channel.Key = ""
		service.PluginLoginNeededStatus(addChannelRequest.Channel)
		channels = append(channels, *addChannelRequest.Channel)
		channelInputIndices = append(channelInputIndices, nil)
	}
	err = model.BatchInsertChannels(channels)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	createAudit := map[string]any{
		"name":  addChannelRequest.Channel.Name,
		"type":  addChannelRequest.Channel.Type,
		"count": len(channels),
	}
	if baseURLFromPluginDefault {
		createAudit["base_url_source"] = "plugin_default"
	}
	recordManageAudit(c, "channel.create", createAudit)
	ids := make([]int, len(channels))
	results := make([]gin.H, 0, len(inputIndices))
	for i, channel := range channels {
		ids[i] = channel.Id
		for _, inputIndex := range channelInputIndices[i] {
			results = append(results, gin.H{"input_index": inputIndex, "channel_id": channel.Id})
		}
	}
	data := gin.H{"ids": ids, "results": results}
	if len(ids) == 1 {
		data["id"] = ids[0]
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    data,
	})
	return
}

// deleteManagedChannels captures the committed configuration for plugin cleanup
// and records a final canonical event for every supplier in either delete path.
func deleteManagedChannels(c *gin.Context, scope model.ChannelOwnerScope, ids []int, operation string) (int64, []*model.Channel, []int, error) {
	var cleanup []*model.Channel
	var removed []int
	count, err := scope.DeleteChannelRecords(c.Request.Context(), ids, func(tx *gorm.DB, current *model.Channel) error {
		removed = append(removed, current.Id)
		if len(ids) == 1 || (current.OwnerUserID == 0 && current.Type == constant.ChannelTypeTaskPlugin) {
			cleanup = append(cleanup, current)
		}
		if current.OwnerUserID != 0 {
			return writeOwnedAudit(c, tx, current, "channel.delete", operation, ownedAuditSnapshot(current), nil)
		}
		return nil
	})
	return count, cleanup, removed, err
}

func DeleteChannel(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	_, deleted, _, err := deleteManagedChannels(c, model.ChannelOwnerScope{}, []int{id}, "delete")
	if err != nil {
		common.ApiError(c, err)
		return
	}
	service.RevokeDeletedChannelCredentials(deleted)
	model.InitChannelCache()
	if len(deleted) == 0 {
		service.ResetProxyClientCache()
	} else {
		service.InvalidateProxyClient(deleted[0].GetSetting().Proxy)
	}
	if len(deleted) != 0 && deleted[0].OwnerUserID != 0 {
		markAuditLogged(c)
	} else {
		name := ""
		if len(deleted) != 0 {
			name = deleted[0].Name
		}
		recordManageAudit(c, "channel.delete", map[string]any{"id": id, "name": name})
	}
	closeActiveChannelWebSockets([]int{id})
	c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
}

func DeleteDisabledChannel(c *gin.Context) {
	owner, ok := rootChannelOwnerFilter(c)
	if !ok {
		return
	}
	if owner != nil && *owner != 0 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	deleted, err := model.DeleteDisabledChannelRecords()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	rows := len(deleted)
	ids := channelIDsFromChannels(deleted)
	service.RevokeDeletedChannelCredentials(deleted)
	if rows > 0 {
		model.InitChannelCache()
		service.ResetProxyClientCache()
	}
	recordManageAudit(c, "channel.delete_disabled", map[string]any{
		"count": rows,
	})
	closeActiveChannelWebSockets(ids)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    rows,
	})
	return
}

type ChannelTag struct {
	Tag            string  `json:"tag"`
	NewTag         *string `json:"new_tag"`
	Priority       *int64  `json:"priority"`
	Weight         *uint   `json:"weight"`
	ModelMapping   *string `json:"model_mapping"`
	Models         *string `json:"models"`
	Groups         *string `json:"groups"`
	ParamOverride  *string `json:"param_override"`
	HeaderOverride *string `json:"header_override"`
}

func recordOwnedPlatformChange(c *gin.Context, action, operation string) model.ChannelChangeHook {
	return func(tx *gorm.DB, before, after *model.Channel) error {
		if after.OwnerUserID == 0 {
			return nil
		}
		return writeOwnedAudit(c, tx, after, action, operation, ownedAuditSnapshot(before), ownedAuditSnapshot(after))
	}
}

// Resolve existing supplier destinations before taking channel locks. If a
// concurrent edit or tag reassignment changes the selection, require a retry.
func platformStatusHook(c *gin.Context, selection *gorm.DB, status int, action, operation string) (model.ChannelChangeHook, error) {
	audit := recordOwnedPlatformChange(c, action, operation)
	if status != common.ChannelStatusEnabled {
		return audit, nil
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	var destinations []model.Channel
	if err := selection.WithContext(ctx).Model(&model.Channel{}).Select("id", "base_url", "platform_blocked").Where("owner_user_id <> 0").Find(&destinations).Error; err != nil {
		return nil, err
	}
	validated := make(map[int]string, len(destinations))
	origins := make(map[string]bool)
	root := c.GetInt("role") == common.RoleRootUser
	for _, ch := range destinations {
		if ch.PlatformBlocked && !root {
			return nil, errSupplierPlatformBlocked
		}
		if ch.BaseURL == nil {
			return nil, common.NewMessage("Invalid base URL")
		}
		if !origins[*ch.BaseURL] && service.ValidateOwnedChannelBaseURL(ctx, *ch.BaseURL) != nil {
			return nil, common.NewMessage("Invalid base URL")
		}
		origins[*ch.BaseURL] = true
		validated[ch.Id] = *ch.BaseURL
	}
	return func(tx *gorm.DB, before, after *model.Channel) error {
		// Single, batch and tag actions all recheck the locked pre-image.
		if before.OwnerUserID != 0 && before.PlatformBlocked && !root {
			return errSupplierPlatformBlocked
		}
		if after.OwnerUserID != 0 && (after.BaseURL == nil || validated[after.Id] == "" || *after.BaseURL != validated[after.Id]) {
			return common.NewMessage("Invalid base URL")
		}
		return audit(tx, before, after)
	}, nil
}

func DisableTagChannels(c *gin.Context) {
	channelTag, scope, ok := readPlatformChannelTag(c)
	if !ok {
		return
	}
	var ids []int
	audit := recordOwnedPlatformChange(c, "channel.tag_disable", "platform_tag_disable")
	err := scope.DisableChannelByTag(channelTag.Tag, func(tx *gorm.DB, before, after *model.Channel) error {
		ids = append(ids, after.Id)
		return audit(tx, before, after)
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.InitChannelCache()
	recordChannelTagAudit(c, scope, "channel.tag_disable", map[string]any{
		"tag": channelTag.Tag,
	})
	closeActiveChannelWebSockets(ids)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func EnableTagChannels(c *gin.Context) {
	channelTag, scope, ok := readPlatformChannelTag(c)
	if !ok {
		return
	}
	hook, err := platformStatusHook(c, scope.Apply(model.DB.Where("tag = ?", channelTag.Tag)), common.ChannelStatusEnabled, "channel.tag_enable", "platform_tag_enable")
	if err == nil {
		err = scope.EnableChannelByTag(channelTag.Tag, hook)
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.InitChannelCache()
	recordChannelTagAudit(c, scope, "channel.tag_enable", map[string]any{
		"tag": channelTag.Tag,
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func EditTagChannels(c *gin.Context) {
	channelTag, scope, ok := readPlatformChannelTag(c)
	if !ok {
		return
	}
	// The original tag editor keeps its ChannelWrite route permission.
	// Only the dedicated /channel/weights API requires Root authorization.
	if (channelTag.ParamOverride != nil || channelTag.HeaderOverride != nil) &&
		!authz.Can(c.GetInt("id"), c.GetInt("role"), authz.ChannelSensitiveWrite) {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}
	if channelTag.ParamOverride != nil {
		trimmed := strings.TrimSpace(*channelTag.ParamOverride)
		if trimmed != "" && !json.Valid([]byte(trimmed)) {
			common.ApiErrorT(c, "Parameter override must be valid JSON format")
			return
		}
		channelTag.ParamOverride = common.GetPointer[string](trimmed)
	}
	if channelTag.HeaderOverride != nil {
		trimmed := strings.TrimSpace(*channelTag.HeaderOverride)
		if trimmed != "" && !json.Valid([]byte(trimmed)) {
			common.ApiErrorT(c, "Header override must be valid JSON format")
			return
		}
		channelTag.HeaderOverride = common.GetPointer[string](trimmed)
	}
	var notices []model.Channel
	audit := recordOwnedPlatformChange(c, "channel.tag_edit", "platform_tag_edit")
	err := scope.EditChannelByTag(channelTag.Tag, channelTag.NewTag, channelTag.ModelMapping, channelTag.Models, channelTag.Groups, channelTag.Priority, channelTag.Weight, channelTag.ParamOverride, channelTag.HeaderOverride, func(tx *gorm.DB, before, after *model.Channel) error {
		if err := checkPlatformCredentialBinding(tx, c, before, after, false, nil); err != nil {
			return err
		}
		if before.Group != after.Group || before.GetWeight() != after.GetWeight() || before.GetPriority() != after.GetPriority() || ownedTargetChanged(before, after) {
			info := before.GetOtherInfo()
			if model.HasActiveChannelAutomation(info) || info[model.SKU429RecoveryLeaseKey] != nil || info[model.SKU429RecoveryPhaseKey] != nil {
				return model.ErrChannelWeightConflict
			}
			if before.OwnerUserID > 0 && before.OwnedApprovedAt > 0 {
				notices = append(notices, model.Channel{Id: before.Id, Group: before.Group, Models: before.Models})
			}
		}
		if after.OwnerUserID != 0 && needsOwnedAdmission(before, after) {
			return common.NewMessage("Verify and save production changes in the individual channel editor")
		}
		return audit(tx, before, after)
	})
	if errors.Is(err, model.ErrChannelWeightConflict) {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Channel weights changed. Refresh and try again."))
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.InitChannelCache()
	for _, ch := range notices {
		service.NotifyOwnedRoutingChange(ch.Id, "platform_edit", ch.Group, ch.Models)
	}
	recordChannelTagAudit(c, scope, "channel.tag_edit", map[string]any{
		"tag": channelTag.Tag,
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

type ChannelBatch struct {
	Ids []int   `json:"ids"`
	Tag *string `json:"tag"`
}

func DeleteChannelBatch(c *gin.Context) {
	req, scope, ok := readPlatformIDBatch(c)
	if !ok {
		return
	}
	deletedCount, revoked, removed, err := deleteManagedChannels(c, scope, req.Ids, "batch_delete")
	if err != nil {
		common.ApiError(c, err)
		return
	}
	service.RevokeDeletedChannelCredentials(revoked)
	model.InitChannelCache()
	if deletedCount > 0 {
		service.ResetProxyClientCache()
	}
	recordChannelTagAudit(c, scope, "channel.delete_batch", map[string]any{
		"count": deletedCount,
	})
	closeActiveChannelWebSockets(removed)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    deletedCount,
	})
	return
}

type PatchChannel struct {
	model.Channel
	MultiKeyMode *string `json:"multi_key_mode"`
	KeyMode      *string `json:"key_mode"` // 多key模式下密钥覆盖或者追加
}

type ChannelStatusRequest struct {
	Status int `json:"status"`
}

type ChannelStatusBatchRequest struct {
	Ids    []int `json:"ids"`
	Status int   `json:"status"`
}

func UpdateChannel(c *gin.Context) {
	channel := PatchChannel{}
	rawBody, err := c.GetRawData()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if err := common.Unmarshal(rawBody, &channel); err != nil {
		common.ApiError(c, err)
		return
	}
	var requestData map[string]any
	if err := common.Unmarshal(rawBody, &requestData); err != nil {
		common.ApiError(c, err)
		return
	}
	if _, ok := requestData["status"]; ok {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	clearChannelReadOnlyFields(&channel, requestData)

	if channel.Type == constant.ChannelTypeTaskPlugin &&
		!authz.Can(c.GetInt("id"), c.GetInt("role"), authz.TaskPluginBind) {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "task plugin channels require the task_plugin.bind permission",
		})
		return
	}

	baseURLFromPluginDefault := channel.Type == constant.ChannelTypeTaskPlugin &&
		(channel.BaseURL == nil || strings.TrimSpace(*channel.BaseURL) == "")
	// 使用统一的校验函数
	if err := validateChannel(&channel.Channel, false); err != nil {
		common.ApiError(c, err)
		return
	}
	// Preserve existing ChannelInfo to ensure multi-key channels keep correct state even if the client does not send ChannelInfo in the request.
	originChannel, err := model.GetChannelById(channel.Id, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	originProxy := originChannel.GetSetting().Proxy
	isOwned := originChannel.OwnerUserID != 0
	proxyChanged := false
	_, settingProvided := requestData["setting"]
	if settingProvided {
		newProxy, _ := service.NormalizeProxyURL(channel.GetSetting().Proxy)
		normalizedOriginProxy, originProxyErr := service.NormalizeProxyURL(originProxy)
		proxyChanged = originProxyErr != nil || normalizedOriginProxy != newProxy
	}
	// Changing which plugins a channel binds needs the bind permission on any
	// channel type; resubmitting an unchanged New API binding list does not, so
	// administrators without it can still edit the rest of a gateway channel.
	if settingProvided &&
		!slices.Equal(channel.GetSetting().TaskPluginBindings(), originChannel.GetSetting().TaskPluginBindings()) &&
		!authz.Can(c.GetInt("id"), c.GetInt("role"), authz.TaskPluginBind) {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "task plugin channels require the task_plugin.bind permission",
		})
		return
	}

	// Always copy the original ChannelInfo so that fields like IsMultiKey and MultiKeySize are retained.
	channel.ChannelInfo = originChannel.ChannelInfo

	if channelHasSensitiveChanges(&channel, originChannel, requestData) &&
		!authz.Can(c.GetInt("id"), c.GetInt("role"), authz.ChannelSensitiveWrite) {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}

	if isOwned {
		if err := updatePlatformOwnedChannel(c, &channel, originChannel, requestData); err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
		model.InitChannelCache()
		if proxyChanged {
			service.InvalidateProxyClient(originProxy)
		}
		markAuditLogged(c)
		channel.Key = ""
		clearChannelInfo(&channel.Channel)
		common.ApiSuccess(c, channel)
		return
	}
	// Persist mode, credentials and routing together below, using the locked record.
	setMode := channel.MultiKeyMode != nil && *channel.MultiKeyMode != ""
	if setMode {
		channel.ChannelInfo.MultiKeyMode = constant.MultiKeyMode(*channel.MultiKeyMode)
	}

	// nextKey is the key the edit sets on a stored key: a submitted key replaces
	// it, and an empty one keeps it.
	nextKey := func(stored string, multiKey bool) (string, error) { return channel.Key, nil }
	if channel.KeyMode != nil && *channel.KeyMode == "append" {
		// 追加模式：将新密钥添加到现有密钥列表
		nextKey = func(stored string, multiKey bool) (string, error) {
			if stored == "" || !multiKey {
				return channel.Key, nil
			}
			var newKeys []string
			var existingKeys []string

			// 解析现有密钥
			if strings.HasPrefix(strings.TrimSpace(stored), "[") {
				// JSON数组格式
				var arr []json.RawMessage
				if err := json.Unmarshal([]byte(strings.TrimSpace(stored)), &arr); err == nil {
					existingKeys = make([]string, len(arr))
					for i, v := range arr {
						existingKeys[i] = string(v)
					}
				}
			} else {
				// 换行分隔格式
				existingKeys = strings.Split(strings.Trim(stored, "\n"), "\n")
			}

			// 处理 Vertex AI 的特殊情况
			if channel.Type == constant.ChannelTypeVertexAi && channel.GetOtherSettings().VertexKeyType != dto.VertexKeyTypeAPIKey {
				// 尝试解析新密钥为JSON数组
				if strings.HasPrefix(strings.TrimSpace(channel.Key), "[") {
					array, _, err := getVertexArrayKeys(channel.Key)
					if err != nil {
						return "", common.NewMessage("Failed to parse appended keys: {{error}}", map[string]any{"error": err.Error()})
					}
					newKeys = array
				} else {
					// 单个JSON密钥
					newKeys = []string{channel.Key}
				}
			} else {
				// 普通渠道的处理
				inputKeys := strings.SplitSeq(channel.Key, "\n")
				for key := range inputKeys {
					key = strings.TrimSpace(key)
					if key != "" {
						newKeys = append(newKeys, key)
					}
				}
			}

			seen := make(map[string]struct{}, len(existingKeys)+len(newKeys))
			for _, key := range existingKeys {
				normalized := strings.TrimSpace(key)
				if normalized == "" {
					continue
				}
				seen[normalized] = struct{}{}
			}
			dedupedNewKeys := make([]string, 0, len(newKeys))
			for _, key := range newKeys {
				normalized := strings.TrimSpace(key)
				if normalized == "" {
					continue
				}
				if _, ok := seen[normalized]; ok {
					continue
				}
				seen[normalized] = struct{}{}
				dedupedNewKeys = append(dedupedNewKeys, normalized)
			}

			allKeys := append(existingKeys, dedupedNewKeys...)
			return strings.Join(allKeys, "\n"), nil
		}
	}
	requestedKey, err := nextKey(originChannel.Key, channel.ChannelInfo.IsMultiKey)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	// An edit that leaves the key as it read it writes no key, so it cannot put
	// back a credential a refresh replaced meanwhile.
	keyChanged := requestedKey != "" && requestedKey != originChannel.Key
	// A type or setting left out keeps the stored one.
	keptKey, keptType, keptPluginKey := originChannel.Key, channel.Type, channel.GetSetting().TaskPluginKey
	if keyChanged {
		keptKey = requestedKey
	}
	if keptType == 0 {
		keptType = originChannel.Type
	}
	if !settingProvided {
		keptPluginKey = originChannel.GetSetting().TaskPluginKey
	}
	if err := service.CheckSubmittedPluginCredentials(keptType, keptPluginKey, keptKey, originChannel.Key); err != nil {
		common.ApiError(c, err)
		return
	}
	// validateChannel checks the plugin config of a request that names type
	// 61; settings sent without the type are checked against the kept plugin.
	if channel.Type == 0 && keptType == constant.ChannelTypeTaskPlugin && channel.OtherSettings != "" {
		if plugin, ok := jsplugin.DefaultRegistry.Get(strings.TrimSpace(keptPluginKey)); ok {
			if err := normalizePluginConfig(&channel.Channel, plugin); err != nil {
				common.ApiError(c, err)
				return
			}
		}
	}
	if keyChanged && keptType == constant.ChannelTypeTaskPlugin {
		checked := channel.Channel
		checked.Type = keptType
		checked.SetSetting(dto.ChannelSettings{TaskPluginKey: keptPluginKey})
		if checked.OtherSettings == "" {
			checked.OtherSettings = originChannel.OtherSettings
		}
		if checked.BaseURL == nil {
			checked.BaseURL = originChannel.BaseURL
		}
		if err := checkPluginChannelKeys(c, &checked, keptKey, originChannel.Key); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	// A new key is made from the key stored when the channel's key lock is
	// held, the lock a credential refresh also takes to write its result.
	var keyBefore, keyAfter string
	err = model.OwnedChannelTransaction(c.Request.Context(), 0, channel.Id, func(tx *gorm.DB, stored *model.Channel) error {
		if stored.OwnerUserID != 0 {
			return gorm.ErrRecordNotFound
		}
		if channelHasSensitiveChanges(&channel, stored, requestData) && !authz.Can(c.GetInt("id"), c.GetInt("role"), authz.ChannelSensitiveWrite) {
			return common.NewMessage("Unauthorized, insufficient privileges")
		}
		before := *stored
		if keyChanged {
			next, err := nextKey(stored.Key, stored.ChannelInfo.IsMultiKey)
			if err != nil {
				return err
			}
			if err := service.CheckSubmittedPluginCredentials(keptType, keptPluginKey, next, stored.Key); err != nil {
				return err
			}
			keyBefore, keyAfter = stored.Key, next
			stored.Key = next
			stored.Keys = nil
		}
		if setMode {
			stored.ChannelInfo.MultiKeyMode = constant.MultiKeyMode(*channel.MultiKeyMode)
		}
		if stored.ChannelInfo.IsMultiKey {
			stored.ChannelInfo.MultiKeySize = len(stored.GetKeys())
			for index := range stored.ChannelInfo.MultiKeyStatusList {
				if index >= stored.ChannelInfo.MultiKeySize {
					delete(stored.ChannelInfo.MultiKeyStatusList, index)
				}
			}
		}
		if _, ok := requestData["other_info"]; ok {
			info := channel.GetOtherInfo()
			storedInfo := stored.GetOtherInfo()
			hadProposedRecovery := model.StripManagedChannelInfo(info)
			for k, v := range storedInfo {
				if strings.HasPrefix(k, "automation_") || k == "cooldown_until" || model.IsSupplierRoutingMetadata(k) {
					if info == nil {
						info = make(map[string]any)
					}
					info[k] = v
					hadProposedRecovery = true
				}
			}
			for _, field := range []string{model.SKU429RecoveryLeaseKey, model.SKU429RecoveryPhaseKey} {
				if value, exists := storedInfo[field]; exists {
					if info == nil {
						info = make(map[string]any)
					}
					info[field] = value
					hadProposedRecovery = true
				}
			}
			if hadProposedRecovery {
				channel.SetOtherInfo(info)
			}
		}
		if err := tx.Model(stored).Omit("id", "key", "channel_info", "owner_user_id", "owned_approved_at", "status", "platform_blocked").Updates(&channel.Channel).Error; err != nil {
			return err
		}
		if err := tx.Model(stored).Select("key", "channel_info").Updates(stored).Error; err != nil {
			return err
		}
		var current model.Channel
		if err := tx.First(&current, stored.Id).Error; err != nil {
			return err
		}
		replace := strings.TrimSpace(channel.Key) != "" && (channel.KeyMode == nil || *channel.KeyMode != "append") && current.Key == channel.Key
		if err := checkPlatformCredentialBinding(tx, c, &before, &current, replace, requestData); err != nil {
			return err
		}
		if err := current.UpdateAbilities(tx); err != nil {
			return err
		}
		channel.Channel = current
		return nil
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.BumpSyncTopic(model.SyncTopicChannels)
	model.InitChannelCache()
	if proxyChanged {
		service.InvalidateProxyClient(originProxy)
	}
	if keyChanged {
		service.RevokeRemovedChannelCredentials(originChannel, keyBefore, keyAfter)
	}
	// 记录变更的字段名（语言无关的字段标识），密钥仅记录"已更换"绝不记录内容。
	changedFields := make([]string, 0)
	if channel.Models != originChannel.Models {
		changedFields = append(changedFields, "models")
	}
	if channel.Group != originChannel.Group {
		changedFields = append(changedFields, "group")
	}
	if channel.Type != originChannel.Type {
		changedFields = append(changedFields, "type")
	}
	if !equalStringPtr(channel.BaseURL, originChannel.BaseURL) {
		changedFields = append(changedFields, "base_url")
	}
	if proxyChanged {
		changedFields = append(changedFields, "proxy")
	}
	if keyChanged {
		changedFields = append(changedFields, "key")
	}
	updateAudit := map[string]any{
		"id":             channel.Id,
		"name":           channel.Name,
		"changed_fields": changedFields,
	}
	if baseURLFromPluginDefault {
		updateAudit["base_url_source"] = "plugin_default"
	}
	recordManageAudit(c, "channel.update", updateAudit)
	channel.Key = ""
	clearChannelInfo(&channel.Channel)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    channel,
	})
	return
}

func UpdateChannelStatus(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	req := ChannelStatusRequest{}
	if err := c.ShouldBindJSON(&req); err != nil || !isManageableChannelStatus(req.Status) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	hook, err := platformStatusHook(c, model.DB.Where("id = ?", id), req.Status, "channel.status_update", "platform_status")
	if err != nil {
		common.ApiError(c, err)
		return
	}
	ids, err := model.SetPlatformChannelStatuses([]int{id}, req.Status, "manual operation", hook)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	changed := len(ids) > 0
	if changed && req.Status != common.ChannelStatusEnabled {
		closeActiveChannelWebSockets(ids)
	}
	recordManageAudit(c, "channel.status_update", map[string]any{
		"id":      id,
		"status":  req.Status,
		"changed": changed,
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    changed,
	})
}

func BatchUpdateChannelStatus(c *gin.Context) {
	req, scope, ok := readPlatformIDBatch(c)
	if !ok {
		return
	}
	if !isManageableChannelStatus(req.Status) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	hook, err := platformStatusHook(c, scope.Apply(model.DB).Where("id IN ?", req.Ids), req.Status, "channel.status_update_batch", "platform_status_batch")
	if err != nil {
		common.ApiError(c, err)
		return
	}
	changed, err := scope.SetPlatformChannelStatuses(req.Ids, req.Status, "manual batch operation", hook)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	changedCount := len(changed)
	if changedCount > 0 && req.Status != common.ChannelStatusEnabled {
		closeActiveChannelWebSockets(changed)
	}
	recordChannelTagAudit(c, scope, "channel.status_update_batch", map[string]any{
		"count":  changedCount,
		"total":  len(req.Ids),
		"status": req.Status,
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    changedCount,
	})
}

func isManageableChannelStatus(status int) bool {
	return status == common.ChannelStatusEnabled || status == common.ChannelStatusManuallyDisabled
}

// equalStringPtr 比较两个 *string 是否相等（均为 nil 视为相等）。
func equalStringPtr(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

type fetchModelsRequest struct {
	ChannelID      int     `json:"channel_id"`
	BaseURL        *string `json:"base_url"`
	Type           int     `json:"type"`
	Key            string  `json:"key"`
	TaskPluginKey  string  `json:"task_plugin_key"`
	AdvancedCustom *string `json:"advanced_custom"`
	HeaderOverride *string `json:"header_override"`
	Proxy          *string `json:"proxy"`
}

var errSavedModelPreviewTarget = common.NewMessage("Changing upstream requires new credentials")

func buildAdvancedCustomModelPreviewChannel(req fetchModelsRequest) (*model.Channel, error) {
	var channel *model.Channel
	var settings dto.ChannelOtherSettings
	var transport dto.ChannelSettings
	key, _, _ := strings.Cut(strings.TrimSpace(req.Key), "\n")
	key = strings.TrimSpace(key)
	changed := false
	if req.ChannelID > 0 {
		savedChannel, err := model.GetChannelById(req.ChannelID, true)
		if err != nil {
			return nil, err
		}
		if savedChannel.Type != constant.ChannelTypeAdvancedCustom {
			return nil, fmt.Errorf("channel %d is not an advanced custom channel", req.ChannelID)
		}
		// Do not use the repairing settings getters on an unvalidated preview.
		if savedChannel.OtherSettings != "" && common.UnmarshalJsonStr(savedChannel.OtherSettings, &settings) != nil ||
			savedChannel.Setting != nil && *savedChannel.Setting != "" && common.UnmarshalJsonStr(*savedChannel.Setting, &transport) != nil {
			return nil, common.NewMessage("Invalid parameters")
		}
		channel = savedChannel
	} else {
		channel = &model.Channel{
			Type: req.Type,
			Key:  key,
		}
	}

	if channel.Type != constant.ChannelTypeAdvancedCustom {
		return nil, fmt.Errorf("channel type must be advanced custom")
	}
	if req.BaseURL != nil {
		baseURL := strings.TrimSpace(*req.BaseURL)
		changed = baseURL != channel.GetBaseURL()
		channel.BaseURL = &baseURL
	}

	if req.AdvancedCustom != nil {
		rawConfig := strings.TrimSpace(*req.AdvancedCustom)
		if rawConfig == "" {
			return nil, fmt.Errorf("advanced_custom is required")
		}
		var config dto.AdvancedCustomConfig
		if err := common.UnmarshalJsonStr(rawConfig, &config); err != nil {
			return nil, err
		}
		changed = changed || !reflect.DeepEqual(settings.AdvancedCustom, &config)
		settings.AdvancedCustom = &config
	} else if req.ChannelID <= 0 {
		return nil, fmt.Errorf("advanced_custom is required")
	}
	channel.SetOtherSettings(settings)

	if req.HeaderOverride != nil {
		rawHeaderOverride := strings.TrimSpace(*req.HeaderOverride)
		if rawHeaderOverride != "" {
			var headerOverride map[string]any
			if err := common.UnmarshalJsonStr(rawHeaderOverride, &headerOverride); err != nil {
				return nil, fmt.Errorf("header_override must be a JSON object: %w", err)
			}
		}
		saved := ""
		if channel.HeaderOverride != nil {
			saved = strings.TrimSpace(*channel.HeaderOverride)
		}
		changed = changed || saved != rawHeaderOverride
		channel.HeaderOverride = &rawHeaderOverride
	}
	if req.Proxy != nil {
		proxy := strings.TrimSpace(*req.Proxy)
		changed = changed || proxy != transport.Proxy
		transport.Proxy = proxy
		channel.SetSetting(transport)
	}
	if req.ChannelID > 0 && changed {
		// Treat every explicit credential alike. Comparing it with the
		// stored keys would reveal a match through the validation result.
		if channel.OwnerUserID != 0 || key == "" {
			return nil, errSavedModelPreviewTarget
		}
		// Never carry saved headers or a proxy into an edited target by
		// omission. Require an explicit choice when either was configured.
		if req.HeaderOverride == nil && nonemptyOverride(channel.HeaderOverride) || req.Proxy == nil && transport.Proxy != "" {
			return nil, common.NewMessage("Remove platform overrides before changing upstream")
		}
	}
	if req.ChannelID > 0 && channel.OwnerUserID == 0 && key != "" {
		// A typed replacement is a single, ephemeral credential. Do not
		// consult the saved multi-key rotation state for this preview.
		channel.Key, channel.Keys, channel.ChannelInfo = key, nil, model.ChannelInfo{}
	}

	if err := validateChannel(channel, false); err != nil {
		return nil, err
	}
	return channel, nil
}

// checkPluginChannelKeys runs the checkKey of a task plugin channel's plugin
// on the key lines an administrator typed in: those of key that storedKey
// does not hold.
func checkPluginChannelKeys(c *gin.Context, channel *model.Channel, key, storedKey string) error {
	if channel == nil || channel.OwnerUserID != 0 || channel.Type != constant.ChannelTypeTaskPlugin {
		return nil
	}
	plugin, ok := jsplugin.DefaultRegistry.Get(channel.GetSetting().TaskPluginKey)
	if !ok {
		return nil
	}
	config := plugin.ChannelConfigFor(channel.GetOtherSettings().PluginConfig)
	return service.CheckPluginKeys(c.Request.Context(), plugin, channel.GetBaseURL(), config, key, storedKey, i18n.StatedLang(c))
}

// applyTaskPluginModelPreview sets up an unsaved task plugin channel for a
// model list preview as the Advanced Custom preview does: the plugin's
// meta.baseUrl stands in for an empty base URL, and the form's header
// override and proxy apply.
func applyTaskPluginModelPreview(channel *model.Channel, req fetchModelsRequest) error {
	pluginKey := strings.TrimSpace(req.TaskPluginKey)
	settings := dto.ChannelSettings{TaskPluginKey: pluginKey}
	if req.Proxy != nil {
		settings.Proxy = strings.TrimSpace(*req.Proxy)
	}
	channel.SetSetting(settings)
	if channel.GetBaseURL() == "" {
		if plugin, ok := jsplugin.DefaultRegistry.Get(pluginKey); ok && plugin.Meta.BaseURL != "" {
			baseURL := plugin.Meta.BaseURL
			channel.BaseURL = &baseURL
		}
	}
	if req.HeaderOverride != nil {
		rawHeaderOverride := strings.TrimSpace(*req.HeaderOverride)
		if rawHeaderOverride != "" {
			var headerOverride map[string]any
			if err := common.UnmarshalJsonStr(rawHeaderOverride, &headerOverride); err != nil {
				return fmt.Errorf("header_override must be a JSON object: %w", err)
			}
		}
		channel.HeaderOverride = &rawHeaderOverride
	}
	return nil
}

func FetchModels(c *gin.Context) {
	var req fetchModelsRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid request",
		})
		return
	}

	var channel *model.Channel
	if req.Type == constant.ChannelTypeAdvancedCustom || req.ChannelID > 0 {
		var err error
		channel, err = buildAdvancedCustomModelPreviewChannel(req)
		if err != nil {
			if errors.Is(err, errSavedModelPreviewTarget) {
				common.ApiErrorStatus(c, http.StatusBadRequest, err)
				return
			}
			common.ApiError(c, err)
			return
		}
	} else {
		baseURL := ""
		if req.BaseURL != nil {
			baseURL = strings.TrimSpace(*req.BaseURL)
		}
		if baseURL == "" {
			baseURL = constant.GetChannelBaseURL(req.Type)
		}

		key := strings.TrimSpace(req.Key)
		if req.Type != constant.ChannelTypeCodex {
			key = strings.Split(key, "\n")[0]
		}
		channel = &model.Channel{
			Type:    req.Type,
			Key:     key,
			BaseURL: &baseURL,
		}
		if req.Type == constant.ChannelTypeTaskPlugin {
			if err := applyTaskPluginModelPreview(channel, req); err != nil {
				common.ApiError(c, err)
				return
			}
		}
	}

	models, err := fetchChannelUpstreamModelIDs(channel)
	if err != nil {
		common.ApiErrorT(c, "Failed to fetch models: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    models,
	})
}

func BatchSetChannelTag(c *gin.Context) {
	owner, ok := rootChannelOwnerFilter(c)
	if !ok {
		return
	}
	scope := model.ChannelOwnerScope{OwnerID: owner}
	var channelBatch struct {
		ChannelBatch
		BodyOwner json.RawMessage `json:"owner_user_id"`
	}
	err := c.ShouldBindJSON(&channelBatch)
	if err != nil || len(channelBatch.Ids) == 0 || channelBatch.BodyOwner != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	slices.Sort(channelBatch.Ids)
	channelBatch.Ids = slices.Compact(channelBatch.Ids)
	err = scope.BatchSetChannelTag(channelBatch.Ids, channelBatch.Tag, recordOwnedPlatformChange(c, "channel.tag_batch_set", "platform_tag_set"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.InitChannelCache()
	recordChannelTagAudit(c, scope, "channel.tag_batch_set", map[string]any{
		"count": len(channelBatch.Ids),
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    len(channelBatch.Ids),
	})
	return
}

func GetTagModels(c *gin.Context) {
	owner, ok := rootChannelOwnerFilter(c)
	if !ok {
		return
	}
	scope := model.ChannelOwnerScope{OwnerID: owner}
	tag := c.Query("tag")
	if tag == "" {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Tag cannot be empty"))
		return
	}

	channels, err := scope.GetChannelsByTag(tag, false, false) // idSort=false, selectAll=false
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": err.Error(),
		})
		return
	}

	var longestModels string
	maxLength := 0

	// Find the longest models string among all channels with the given tag
	for _, channel := range channels {
		if channel.Models != "" {
			currentModels := strings.Split(channel.Models, ",")
			if len(currentModels) > maxLength {
				maxLength = len(currentModels)
				longestModels = channel.Models
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    longestModels,
	})
	return
}

// CopyChannel retains credentials only for authorized Root callers.
// POST /api/channel/copy/:id
// Optional query params:
//
//	suffix         - string appended to the original name (default "_copy")
//	reset_balance  - bool, when true will reset balance & used_quota to 0 (default true)
func CopyChannel(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "invalid id"})
		return
	}

	suffix := c.DefaultQuery("suffix", "_copy")
	resetBalance := true
	if rbStr := c.DefaultQuery("reset_balance", "true"); rbStr != "" {
		if v, err := strconv.ParseBool(rbStr); err == nil {
			resetBalance = v
		}
	}

	// fetch original channel with key
	origin, err := model.GetChannelById(id, true)
	if err != nil {
		common.SysError(common.LogText("failed to get channel by id: %s", err.Error()))
		common.ApiErrorT(c, "Failed to fetch channel. Please try again later")
		return
	}
	if origin.OwnerUserID != 0 {
		common.ApiErrorT(c, "Cannot copy a supplier channel into a platform channel")
		return
	}
	if (origin.Type == constant.ChannelTypeTaskPlugin || len(origin.GetSetting().TaskPluginBindings()) > 0) &&
		!authz.Can(c.GetInt("id"), c.GetInt("role"), authz.TaskPluginBind) {
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "task plugin channels require the task_plugin.bind permission"})
		return
	}

	// clone channel
	clone := *origin // shallow copy is sufficient as we will overwrite primitives
	clone.Id = 0     // let DB auto-generate
	clone.OwnerUserID = 0
	clone.CreatedTime = common.GetTimestamp()
	clone.Name = origin.Name + suffix
	clone.TestTime = 0
	clone.ResponseTime = 0
	if info := clone.GetOtherInfo(); model.StripManagedChannelInfo(info) {
		clone.SetOtherInfo(info)
	}
	if resetBalance {
		clone.Balance = 0
		clone.UsedQuota = 0
	}
	service.DropPluginCredentials(&clone)

	if err := clone.ValidateSettings(); err != nil {
		common.SysError(common.LogText("failed to validate cloned channel: %s", err.Error()))
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "Failed to copy channel: invalid channel settings"})
		return
	}

	requiresCredentials := !model.RootChannelAccess(model.DB, c, service.AccessTokenScopeOf(authz.ChannelSecretView), false)
	if requiresCredentials {
		stripPlatformCopyCredentials(&clone)
		if err := clone.ValidateSettings(); err != nil {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
	}
	// insert
	if err := clone.Insert(); err != nil {
		common.SysError(common.LogText("failed to clone channel: %s", err.Error()))
		common.ApiErrorT(c, "Failed to copy channel. Please try again later")
		return
	}
	model.InitChannelCache()
	recordManageAudit(c, "channel.copy", map[string]any{
		"sourceId": id,
		"id":       clone.Id,
		"name":     clone.Name,
	})
	// success
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": gin.H{"id": clone.Id, "requires_credentials": requiresCredentials}})
}

// MultiKeyManageRequest represents the request for multi-key management operations
type MultiKeyManageRequest struct {
	ChannelId int    `json:"channel_id"`
	Action    string `json:"action"`              // "disable_key", "enable_key", "delete_key", "delete_disabled_keys", "get_key_status"
	KeyIndex  *int   `json:"key_index,omitempty"` // for disable_key, enable_key, and delete_key actions
	Page      int    `json:"page,omitempty"`      // for get_key_status pagination
	PageSize  int    `json:"page_size,omitempty"` // for get_key_status pagination
	Status    *int   `json:"status,omitempty"`    // for get_key_status filtering: 1=enabled, 2=manual_disabled, 3=auto_disabled, nil=all
}

// MultiKeyStatusResponse represents the response for key status query
type MultiKeyStatusResponse struct {
	Keys       []KeyStatus `json:"keys"`
	Total      int         `json:"total"`
	Page       int         `json:"page"`
	PageSize   int         `json:"page_size"`
	TotalPages int         `json:"total_pages"`
	// Statistics
	EnabledCount        int `json:"enabled_count"`
	ManualDisabledCount int `json:"manual_disabled_count"`
	AutoDisabledCount   int `json:"auto_disabled_count"`
}

type KeyStatus struct {
	Index        int    `json:"index"`
	Status       int    `json:"status"` // 1: enabled, 2: disabled
	DisabledTime int64  `json:"disabled_time,omitempty"`
	Reason       string `json:"reason,omitempty"`
	KeyPreview   string `json:"key_preview"` // first 10 chars of key for identification
}

// ManageMultiKeys handles multi-key management operations
func ManageMultiKeys(c *gin.Context) {
	request := MultiKeyManageRequest{}
	err := c.ShouldBindJSON(&request)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	if request.Action != "get_key_status" {
		var ownership model.Channel
		if err := model.DB.WithContext(c.Request.Context()).Select("id", "owner_user_id").Take(&ownership, request.ChannelId).Error; err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
		if ownership.OwnerUserID != 0 {
			managePlatformSupplierKeys(c, request)
			return
		}
	}

	// Key status shares channel_info with the polling cursor and
	// UpdateChannelStatus; read and write it under the same lock.
	lock := model.GetChannelPollingLock(request.ChannelId)
	lock.Lock()
	refresh := false
	defer func() {
		lock.Unlock()
		if refresh {
			model.InitChannelCache()
		}
	}()

	channel, err := model.GetChannelById(request.ChannelId, true)
	if err != nil {
		common.ApiErrorT(c, "Channel does not exist")
		return
	}

	if !channel.ChannelInfo.IsMultiKey {
		common.ApiErrorT(c, "This channel is not in multi-key mode")
		return
	}
	if multiKeyActionRequiresSensitiveWrite(request.Action) &&
		!authz.Can(c.GetInt("id"), c.GetInt("role"), authz.ChannelSensitiveWrite) {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}

	// get_key_status 为只读查询，不记录审计；其余为修改操作，记录审计并跳过中间件兜底。
	if request.Action == "get_key_status" {
		markAuditLogged(c)
	} else {
		recordManageAudit(c, "channel.multi_key_manage", map[string]any{
			"action": request.Action,
			"id":     channel.Id,
		})
	}

	switch request.Action {
	case "get_key_status":
		keys := channel.GetKeys()

		// Default pagination parameters
		page := request.Page
		pageSize := request.PageSize
		if page <= 0 {
			page = 1
		}
		if pageSize <= 0 {
			pageSize = 50 // Default page size
		}

		// Statistics for all keys (unchanged by filtering)
		var enabledCount, manualDisabledCount, autoDisabledCount int

		// Build all key status data first
		var allKeyStatusList []KeyStatus
		for i, key := range keys {
			status := 1 // default enabled
			var disabledTime int64
			var reason string

			if channel.ChannelInfo.MultiKeyStatusList != nil {
				if s, exists := channel.ChannelInfo.MultiKeyStatusList[i]; exists {
					status = s
				}
			}

			// Count for statistics (all keys)
			switch status {
			case 1:
				enabledCount++
			case 2:
				manualDisabledCount++
			case 3:
				autoDisabledCount++
			}

			if status != 1 {
				if channel.ChannelInfo.MultiKeyDisabledTime != nil {
					disabledTime = channel.ChannelInfo.MultiKeyDisabledTime[i]
				}
				if channel.ChannelInfo.MultiKeyDisabledReason != nil {
					reason = channel.ChannelInfo.MultiKeyDisabledReason[i]
				}
			}

			// Create key preview (first 10 chars); a plugin credential shows its label.
			keyPreview := key
			if channel.OwnerUserID != 0 {
				keyPreview = ownedKeyHint(key)
				reason = ""
			} else if preview, ok := service.PluginCredentialPreview(key); ok {
				keyPreview = preview
			} else if len(key) > 10 {
				keyPreview = key[:10] + "..."
			}

			allKeyStatusList = append(allKeyStatusList, KeyStatus{
				Index:        i,
				Status:       status,
				DisabledTime: disabledTime,
				Reason:       reason,
				KeyPreview:   keyPreview,
			})
		}

		// Apply status filter if specified
		var filteredKeyStatusList []KeyStatus
		if request.Status != nil {
			for _, keyStatus := range allKeyStatusList {
				if keyStatus.Status == *request.Status {
					filteredKeyStatusList = append(filteredKeyStatusList, keyStatus)
				}
			}
		} else {
			filteredKeyStatusList = allKeyStatusList
		}

		// Calculate pagination based on filtered results
		filteredTotal := len(filteredKeyStatusList)
		totalPages := (filteredTotal + pageSize - 1) / pageSize
		if totalPages == 0 {
			totalPages = 1
		}
		if page > totalPages {
			page = totalPages
		}

		// Calculate range for current page
		start := (page - 1) * pageSize
		end := min(start+pageSize, filteredTotal)

		// Get the page data
		var pageKeyStatusList []KeyStatus
		if start < filteredTotal {
			pageKeyStatusList = filteredKeyStatusList[start:end]
		}

		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
			"data": MultiKeyStatusResponse{
				Keys:                pageKeyStatusList,
				Total:               filteredTotal, // Total of filtered results
				Page:                page,
				PageSize:            pageSize,
				TotalPages:          totalPages,
				EnabledCount:        enabledCount,        // Overall statistics
				ManualDisabledCount: manualDisabledCount, // Overall statistics
				AutoDisabledCount:   autoDisabledCount,   // Overall statistics
			},
		})
		return

	case "disable_key":
		if request.KeyIndex == nil {
			common.ApiErrorT(c, "No key index specified to disable")
			return
		}

		keyIndex := *request.KeyIndex
		if keyIndex < 0 || keyIndex >= channel.ChannelInfo.MultiKeySize {
			common.ApiErrorT(c, "Key index out of range")
			return
		}

		shouldCloseWebSocket := false
		err = saveManagedKeyStatus(channel.Id, func(stored *model.Channel) error {
			if stored.ChannelInfo.MultiKeyStatusList == nil {
				stored.ChannelInfo.MultiKeyStatusList = make(map[int]int)
			}
			if stored.ChannelInfo.MultiKeyDisabledTime == nil {
				stored.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
			}
			if stored.ChannelInfo.MultiKeyDisabledReason == nil {
				stored.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
			}

			stored.ChannelInfo.MultiKeyStatusList[keyIndex] = 2 // disabled

			shouldCloseWebSocket = disableMultiKeyChannelIfUnavailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}
		refresh = true
		if shouldCloseWebSocket {
			closeActiveChannelWebSockets([]int{channel.Id})
		}
		common.ApiSuccessT(c, "Key disabled", nil)
		return

	case "enable_key":
		if request.KeyIndex == nil {
			common.ApiErrorT(c, "No key index specified to enable")
			return
		}

		keyIndex := *request.KeyIndex
		if keyIndex < 0 || keyIndex >= channel.ChannelInfo.MultiKeySize {
			common.ApiErrorT(c, "Key index out of range")
			return
		}

		err = saveManagedKeyStatus(channel.Id, func(stored *model.Channel) error {
			// 从状态列表中删除该密钥的记录，使其回到默认启用状态
			delete(stored.ChannelInfo.MultiKeyStatusList, keyIndex)
			delete(stored.ChannelInfo.MultiKeyDisabledTime, keyIndex)
			delete(stored.ChannelInfo.MultiKeyDisabledReason, keyIndex)
			restoreMultiKeyChannelIfAvailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}

		refresh = true
		common.ApiSuccessT(c, "Key enabled", nil)
		return

	case "enable_all_keys":
		// 清空所有禁用状态，使所有密钥回到默认启用状态
		var enabledCount int
		err = saveManagedKeyStatus(channel.Id, func(stored *model.Channel) error {
			enabledCount = len(stored.ChannelInfo.MultiKeyStatusList)
			stored.ChannelInfo.MultiKeyStatusList = make(map[int]int)
			stored.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
			stored.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
			restoreMultiKeyChannelIfAvailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}

		refresh = true
		common.ApiSuccessT(c, "Enabled {{count}} keys", nil, map[string]any{"count": enabledCount})
		return

	case "disable_all_keys":
		// 禁用所有启用的密钥
		var disabledCount int
		shouldCloseWebSocket := false
		err = saveManagedKeyStatus(channel.Id, func(stored *model.Channel) error {
			if stored.ChannelInfo.MultiKeyStatusList == nil {
				stored.ChannelInfo.MultiKeyStatusList = make(map[int]int)
			}
			if stored.ChannelInfo.MultiKeyDisabledTime == nil {
				stored.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
			}
			if stored.ChannelInfo.MultiKeyDisabledReason == nil {
				stored.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
			}

			disabledCount = 0
			for i := range stored.ChannelInfo.MultiKeySize {
				status := 1 // default enabled
				if s, exists := stored.ChannelInfo.MultiKeyStatusList[i]; exists {
					status = s
				}

				// 只禁用当前启用的密钥
				if status == 1 {
					stored.ChannelInfo.MultiKeyStatusList[i] = 2 // disabled
					disabledCount++
				}
			}

			if disabledCount == 0 {
				return common.NewMessage("No keys to disable")
			}
			shouldCloseWebSocket = disableMultiKeyChannelIfUnavailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}
		refresh = true
		if shouldCloseWebSocket {
			closeActiveChannelWebSockets([]int{channel.Id})
		}
		common.ApiSuccessT(c, "Disabled {{count}} keys", nil, map[string]any{"count": disabledCount})
		return

	case "delete_key":
		if request.KeyIndex == nil {
			common.ApiErrorT(c, "No key index specified to delete")
			return
		}

		keyIndex := *request.KeyIndex
		// The keys change under the channel's key lock, from the stored ones: a
		// refresh may have replaced a credential since channel was read.
		var keyBefore string
		shouldCloseWebSocket := false
		stored, err := model.UpdateChannelLocked(channel.Id, func(stored *model.Channel) error {
			if keyIndex < 0 || keyIndex >= stored.ChannelInfo.MultiKeySize {
				return common.NewMessage("Key index out of range")
			}

			keyBefore = stored.Key
			keys := stored.GetKeys()
			var remainingKeys []string
			var newStatusList = make(map[int]int)
			var newDisabledTime = make(map[int]int64)
			var newDisabledReason = make(map[int]string)

			newIndex := 0
			for i, key := range keys {
				// 跳过要删除的密钥
				if i == keyIndex {
					continue
				}

				remainingKeys = append(remainingKeys, key)

				// 保留其他密钥的状态信息，重新索引
				if stored.ChannelInfo.MultiKeyStatusList != nil {
					if status, exists := stored.ChannelInfo.MultiKeyStatusList[i]; exists && status != 1 {
						newStatusList[newIndex] = status
					}
				}
				if stored.ChannelInfo.MultiKeyDisabledTime != nil {
					if t, exists := stored.ChannelInfo.MultiKeyDisabledTime[i]; exists {
						newDisabledTime[newIndex] = t
					}
				}
				if stored.ChannelInfo.MultiKeyDisabledReason != nil {
					if r, exists := stored.ChannelInfo.MultiKeyDisabledReason[i]; exists {
						newDisabledReason[newIndex] = r
					}
				}
				newIndex++
			}

			if len(remainingKeys) == 0 {
				return common.NewMessage("Cannot delete the last key")
			}

			// Update channel with remaining keys
			stored.Key = strings.Join(remainingKeys, "\n")
			stored.ChannelInfo.MultiKeySize = len(remainingKeys)
			stored.ChannelInfo.MultiKeyStatusList = newStatusList
			stored.ChannelInfo.MultiKeyDisabledTime = newDisabledTime
			stored.ChannelInfo.MultiKeyDisabledReason = newDisabledReason

			shouldCloseWebSocket = disableMultiKeyChannelIfUnavailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}
		refresh = true
		service.RevokeRemovedChannelCredentials(stored, keyBefore, stored.Key)
		if shouldCloseWebSocket {
			closeActiveChannelWebSockets([]int{channel.Id})
		}
		common.ApiSuccessT(c, "Key deleted", nil)
		return

	case "delete_disabled_keys":
		// As delete_key, from the stored keys under the channel's key lock.
		var keyBefore string
		var deletedCount int
		shouldCloseWebSocket := false
		stored, err := model.UpdateChannelLocked(channel.Id, func(stored *model.Channel) error {
			keyBefore = stored.Key
			keys := stored.GetKeys()
			var remainingKeys []string
			var newStatusList = make(map[int]int)
			var newDisabledTime = make(map[int]int64)
			var newDisabledReason = make(map[int]string)

			newIndex := 0
			for i, key := range keys {
				status := 1 // default enabled
				if stored.ChannelInfo.MultiKeyStatusList != nil {
					if s, exists := stored.ChannelInfo.MultiKeyStatusList[i]; exists {
						status = s
					}
				}

				// 只删除自动禁用（status == 3）的密钥，保留启用（status == 1）和手动禁用（status == 2）的密钥
				if status == 3 {
					deletedCount++
				} else {
					remainingKeys = append(remainingKeys, key)
					// 保留非自动禁用密钥的状态信息，重新索引
					if status != 1 {
						newStatusList[newIndex] = status
						if stored.ChannelInfo.MultiKeyDisabledTime != nil {
							if t, exists := stored.ChannelInfo.MultiKeyDisabledTime[i]; exists {
								newDisabledTime[newIndex] = t
							}
						}
						if stored.ChannelInfo.MultiKeyDisabledReason != nil {
							if r, exists := stored.ChannelInfo.MultiKeyDisabledReason[i]; exists {
								newDisabledReason[newIndex] = r
							}
						}
					}
					newIndex++
				}
			}

			if deletedCount == 0 {
				return common.NewMessage("No auto-disabled keys to delete")
			}

			if len(remainingKeys) == 0 {
				return common.NewMessage("Cannot delete the last key")
			}

			// Update channel with remaining keys
			stored.Key = strings.Join(remainingKeys, "\n")
			stored.ChannelInfo.MultiKeySize = len(remainingKeys)
			stored.ChannelInfo.MultiKeyStatusList = newStatusList
			stored.ChannelInfo.MultiKeyDisabledTime = newDisabledTime
			stored.ChannelInfo.MultiKeyDisabledReason = newDisabledReason

			shouldCloseWebSocket = disableMultiKeyChannelIfUnavailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}
		refresh = true
		service.RevokeRemovedChannelCredentials(stored, keyBefore, stored.Key)
		if shouldCloseWebSocket {
			closeActiveChannelWebSockets([]int{channel.Id})
		}
		common.ApiSuccessT(c, "Deleted {{count}} auto-disabled keys", deletedCount, map[string]any{"count": deletedCount})
		return

	default:
		common.ApiErrorT(c, "Unsupported operation")
		return
	}
}

func multiKeyActionRequiresSensitiveWrite(action string) bool {
	return action == "delete_key" || action == "delete_disabled_keys"
}

// OllamaPullModel 拉取 Ollama 模型
func OllamaPullModel(c *gin.Context) {
	var req struct {
		ChannelID int    `json:"channel_id"`
		ModelName string `json:"model_name"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid request parameters",
		})
		return
	}

	if req.ChannelID == 0 || req.ModelName == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Channel ID and model name are required",
		})
		return
	}

	// 获取渠道信息
	channel, err := model.GetChannelById(req.ChannelID, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "Channel not found",
		})
		return
	}

	// 检查是否是 Ollama 渠道
	if channel.Type != constant.ChannelTypeOllama || channel.OwnerUserID != 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "This operation is only supported for Ollama channels",
		})
		return
	}

	baseURL := constant.GetChannelBaseURL(channel.Type)
	if channel.GetBaseURL() != "" {
		baseURL = channel.GetBaseURL()
	}

	key := strings.Split(channel.Key, "\n")[0]
	err = ollama.PullOllamaModel(baseURL, key, req.ModelName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": fmt.Sprintf("Failed to pull model: %s", err.Error()),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": fmt.Sprintf("Model %s pulled successfully", req.ModelName),
	})
}

// OllamaPullModelStream 流式拉取 Ollama 模型
func OllamaPullModelStream(c *gin.Context) {
	var req struct {
		ChannelID int    `json:"channel_id"`
		ModelName string `json:"model_name"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid request parameters",
		})
		return
	}

	if req.ChannelID == 0 || req.ModelName == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Channel ID and model name are required",
		})
		return
	}

	// 获取渠道信息
	channel, err := model.GetChannelById(req.ChannelID, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "Channel not found",
		})
		return
	}

	// 检查是否是 Ollama 渠道
	if channel.Type != constant.ChannelTypeOllama || channel.OwnerUserID != 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "This operation is only supported for Ollama channels",
		})
		return
	}

	baseURL := constant.GetChannelBaseURL(channel.Type)
	if channel.GetBaseURL() != "" {
		baseURL = channel.GetBaseURL()
	}

	// 设置 SSE 头部
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Access-Control-Allow-Origin", "*")

	key := strings.Split(channel.Key, "\n")[0]

	// 创建进度回调函数
	progressCallback := func(progress ollama.OllamaPullResponse) {
		data, _ := json.Marshal(progress)
		fmt.Fprintf(c.Writer, "data: %s\n\n", string(data))
		c.Writer.Flush()
	}

	// 执行拉取
	err = ollama.PullOllamaModelStream(baseURL, key, req.ModelName, progressCallback)

	if err != nil {
		errorData, _ := json.Marshal(gin.H{
			"error": err.Error(),
		})
		fmt.Fprintf(c.Writer, "data: %s\n\n", string(errorData))
	} else {
		successData, _ := json.Marshal(gin.H{
			"message": fmt.Sprintf("Model %s pulled successfully", req.ModelName),
		})
		fmt.Fprintf(c.Writer, "data: %s\n\n", string(successData))
	}

	// 发送结束标志
	fmt.Fprintf(c.Writer, "data: [DONE]\n\n")
	c.Writer.Flush()
}

// OllamaDeleteModel 删除 Ollama 模型
func OllamaDeleteModel(c *gin.Context) {
	var req struct {
		ChannelID int    `json:"channel_id"`
		ModelName string `json:"model_name"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid request parameters",
		})
		return
	}

	if req.ChannelID == 0 || req.ModelName == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Channel ID and model name are required",
		})
		return
	}

	// 获取渠道信息
	channel, err := model.GetChannelById(req.ChannelID, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "Channel not found",
		})
		return
	}

	// 检查是否是 Ollama 渠道
	if channel.Type != constant.ChannelTypeOllama || channel.OwnerUserID != 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "This operation is only supported for Ollama channels",
		})
		return
	}

	baseURL := constant.GetChannelBaseURL(channel.Type)
	if channel.GetBaseURL() != "" {
		baseURL = channel.GetBaseURL()
	}

	key := strings.Split(channel.Key, "\n")[0]
	err = ollama.DeleteOllamaModel(baseURL, key, req.ModelName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": fmt.Sprintf("Failed to delete model: %s", err.Error()),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": fmt.Sprintf("Model %s deleted successfully", req.ModelName),
	})
}

// OllamaVersion 获取 Ollama 服务版本信息
func OllamaVersion(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid channel id",
		})
		return
	}

	channel, err := model.GetChannelById(id, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "Channel not found",
		})
		return
	}

	if channel.Type != constant.ChannelTypeOllama || channel.OwnerUserID != 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "This operation is only supported for Ollama channels",
		})
		return
	}

	baseURL := constant.GetChannelBaseURL(channel.Type)
	if channel.GetBaseURL() != "" {
		baseURL = channel.GetBaseURL()
	}

	key := strings.Split(channel.Key, "\n")[0]
	version, err := ollama.FetchOllamaVersion(baseURL, key)
	if err != nil {
		common.ApiErrorT(c, "Failed to fetch Ollama version: {{error}}", map[string]any{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"version": version,
		},
	})
}
