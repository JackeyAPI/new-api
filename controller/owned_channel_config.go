package controller

import (
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// The write DTO is the complete supplier-editable field list. Platform routing
// and security fields never enter a persisted struct through JSON binding.
type ownedChannelConfig struct {
	supplierRouteInput
	supplierOptions
	routeDigests    map[int][32]byte
	Name            *string                   `json:"name"`
	Remark          *string                   `json:"remark"`
	Type            *int                      `json:"type"`
	BaseURL         *string                   `json:"base_url"`
	Models          *string                   `json:"models"`
	Keys            *string                   `json:"keys"`
	Mode            string                    `json:"mode"`
	KeyMode         string                    `json:"key_mode"`
	KeyStrategy     constant.MultiKeyMode     `json:"key_strategy"`
	ExpectedBaseURL *string                   `json:"expected_base_url"`
	ExpectedType    *int                      `json:"expected_type"`
	AdvancedCustom  *dto.AdvancedCustomConfig `json:"advanced_custom"`
	Cloud           *ownedCloudOptions        `json:"cloud"`
	Tag             *string                   `json:"tag"`
	ModelMapping    *string                   `json:"model_mapping"`
	TestModel       *string                   `json:"test_model"`
}

func readOwnedConfig(c *gin.Context, create bool) (ownedChannelConfig, []string, error) {
	var req ownedChannelConfig
	if err := common.DecodeJsonBody(c.Request.Body, &req); err != nil {
		return req, nil, common.NewMessage("Invalid parameters")
	}
	return validateOwnedConfig(c, req, create)
}

func validateOwnedConfig(c *gin.Context, req ownedChannelConfig, create bool) (ownedChannelConfig, []string, error) {
	if err := validateSupplierProxy(c.Request.Context(), req.supplierOptions); err != nil {
		return req, nil, err
	}
	if create && (req.Name == nil || req.Keys == nil || req.BaseURL == nil) {
		return req, nil, common.NewMessage("Invalid parameters")
	}
	if !create && req.Keys != nil && (req.BaseURL == nil || req.Type == nil) {
		return req, nil, common.NewMessage("Changing upstream requires new credentials")
	}
	if (req.Mode != "" && (!create || (req.Mode != "single" && req.Mode != "batch" && req.Mode != "multi_to_single"))) ||
		(req.KeyMode != "" && (create || req.Keys == nil || (req.KeyMode != "append" && req.KeyMode != "replace"))) ||
		(req.KeyStrategy != "" && req.KeyStrategy != constant.MultiKeyModeRandom && req.KeyStrategy != constant.MultiKeyModePolling) {
		return req, nil, common.NewMessage("Invalid parameters")
	}
	if req.Tag != nil {
		*req.Tag = strings.TrimSpace(*req.Tag)
		if utf8.RuneCountInString(*req.Tag) > 255 || strings.ContainsAny(*req.Tag, "\x00\r\n") {
			return req, nil, common.NewMessage("Invalid parameters")
		}
	}
	if req.Name != nil {
		*req.Name = strings.TrimSpace(*req.Name)
		if *req.Name == "" || utf8.RuneCountInString(*req.Name) > 100 {
			return req, nil, common.NewMessage("Invalid parameters")
		}
	}
	if req.Remark != nil && utf8.RuneCountInString(*req.Remark) > 255 {
		return req, nil, common.NewMessage("Invalid parameters")
	}
	if req.Type != nil && !supportsOwnedChannelAPIKeys(&model.Channel{Type: *req.Type}) {
		return req, nil, common.NewMessage("This channel type does not support self-service key management")
	}
	if req.AdvancedCustom != nil {
		if err := validateOwnedAdvancedCustom(req.AdvancedCustom); err != nil {
			return req, nil, err
		}
	}
	channelType := constant.ChannelTypeOpenAI
	if req.Type != nil {
		channelType = *req.Type
	}
	if req.BaseURL != nil {
		*req.BaseURL = strings.TrimSpace(*req.BaseURL)
		derived := *req.BaseURL == "" && (channelType == constant.ChannelTypeAws || channelType == constant.ChannelTypeVertexAi)
		if !derived && (len(*req.BaseURL) > 2048 || service.ValidateOwnedChannelBaseURL(c.Request.Context(), *req.BaseURL) != nil) {
			return req, nil, common.NewMessage("Invalid base URL")
		}
	}
	if req.Models != nil {
		models, err := model.NormalizeOwnedChannelModels(*req.Models)
		if err != nil {
			return req, nil, err
		}
		req.Models = &models
	}
	var keys []string
	var err error
	if req.Keys != nil {
		keys, err = parseOwnedCredentials(channelType, *req.Keys)
	}
	if err == nil && req.Mode == "single" && len(keys) > 1 {
		return req, nil, common.NewMessage("Select a batch add mode to submit more than one API key")
	}
	return req, keys, err
}

func channelOrigin(raw string) string {
	origin, _ := service.OwnedChannelOrigin(raw)
	return origin
}

func sameOwnedChannelAddress(before, after string) bool {
	origin := channelOrigin(before)
	if origin == "" || origin != channelOrigin(after) {
		return false
	}
	previous, err1 := url.Parse(before)
	next, err2 := url.Parse(after)
	return err1 == nil && err2 == nil &&
		strings.TrimRight(previous.EscapedPath(), "/") == strings.TrimRight(next.EscapedPath(), "/")
}

func nonemptyOverride(value *string) bool {
	return value != nil && strings.TrimSpace(*value) != "" && strings.TrimSpace(*value) != "{}"
}

func checkOwnedRebind(stored *model.Channel, keys []string) error {
	if len(keys) == 0 {
		return common.NewMessage("Changing upstream requires new credentials")
	}
	oldKeys := stored.GetKeys()
	for _, key := range keys {
		if slices.Contains(oldKeys, key) {
			return common.NewMessage("Changing upstream requires new credentials")
		}
	}
	return checkRebindOverrides(stored)
}

func checkRebindOverrides(stored *model.Channel) error {
	// These settings belong to the platform and may contain authorization headers,
	// plugin secrets or provider-specific request data. Only the platform can
	// explicitly remove them before a supplier redirects the channel.
	var settings dto.ChannelSettings
	if stored.Setting != nil && *stored.Setting != "" && common.UnmarshalJsonStr(*stored.Setting, &settings) != nil {
		return common.NewMessage("Remove platform overrides before changing upstream")
	}
	if nonemptyOverride(stored.HeaderOverride) || nonemptyOverride(stored.ParamOverride) || nonemptyOverride(stored.OpenAIOrganization) ||
		len(settings.TaskPluginBindings()) != 0 || len(settings.RequestPlugins) != 0 || settings.SystemPrompt != "" || (stored.Other != "" && !isOwnedCloudChannel(stored.Type)) ||
		hasOwnedPlatformOtherSettings(stored) {
		return common.NewMessage("Remove platform overrides before changing upstream")
	}
	return nil
}

func (req ownedChannelConfig) apply(channel *model.Channel, keys []string) error {
	if (req.ExpectedType != nil && *req.ExpectedType != channel.Type) ||
		(req.ExpectedBaseURL != nil && *req.ExpectedBaseURL != channel.GetBaseURL()) {
		return common.NewMessage("Channel destination changed; reload and retry")
	}
	if channel.Id != 0 && req.Type != nil && *req.Type != channel.Type && req.BaseURL == nil {
		return common.NewMessage("Invalid base URL")
	}
	before := *channel
	if req.Name != nil {
		channel.Name = *req.Name
	}
	wasAdvanced := channel.Type == constant.ChannelTypeAdvancedCustom
	if req.Type != nil {
		channel.Type = *req.Type
	}
	if !supportsOwnedChannelAPIKeys(channel) {
		return common.NewMessage("This channel type does not support self-service key management")
	}
	if req.Remark != nil {
		channel.Remark = req.Remark
	}
	if req.BaseURL != nil {
		channel.BaseURL = req.BaseURL
	}
	if req.Models != nil {
		channel.Models = *req.Models
	}
	if req.Tag != nil {
		channel.SetTag(*req.Tag)
	}
	if req.Priority.set {
		channel.Priority = common.GetPointer(req.Priority.value)
	} else if channel.Id == 0 {
		channel.Priority = common.GetPointer(int64(1))
	}
	if req.TestModel != nil {
		name := strings.TrimSpace(*req.TestModel)
		if name != "" && !slices.Contains(channel.GetModels(), name) {
			return common.NewMessage("Invalid parameters")
		}
		channel.TestModel = &name
	} else if req.Models != nil && channel.TestModel != nil && !slices.Contains(channel.GetModels(), *channel.TestModel) {
		channel.TestModel = nil
	}
	if req.ModelMapping != nil || (req.Models != nil || req.Type != nil) && channel.GetModelMapping() != "" {
		raw := channel.GetModelMapping()
		if req.ModelMapping != nil {
			raw = *req.ModelMapping
		} else if req.Models != nil && raw != "" {
			// Model removal must not leave a dormant deployment alias.
			var aliases map[string]string
			if common.UnmarshalJsonStr(raw, &aliases) != nil {
				return common.NewMessage("Invalid parameters")
			}
			names := channel.GetModels()
			for name := range aliases {
				if !slices.Contains(names, name) {
					delete(aliases, name)
				}
			}
			b, err := common.Marshal(aliases)
			if err != nil {
				return err
			}
			raw = string(b)
		}
		value, err := supplierDeploymentAliases(channel, raw)
		if err != nil {
			return err
		}
		if value != "" || channel.GetModelMapping() != "" {
			channel.ModelMapping = &value
		}
	}
	if req.Cloud != nil || (isOwnedCloudChannel(before.Type) && before.Type != channel.Type) {
		if err := setOwnedCloudOptions(channel, req.Cloud); err != nil {
			return err
		}
	}
	if req.AdvancedCustom != nil && channel.Type != constant.ChannelTypeAdvancedCustom {
		return common.NewMessage("Invalid parameters")
	}
	if req.AdvancedCustom != nil || (wasAdvanced && channel.Type != constant.ChannelTypeAdvancedCustom) {
		if err := setOwnedAdvancedCustom(channel, req.AdvancedCustom); err != nil {
			return err
		}
	}
	if _, err := readOwnedAdvancedCustom(channel); err != nil {
		return err
	}
	if err := req.applyOptions(channel); err != nil {
		return err
	}
	if req.Keys != nil {
		keyMode := req.KeyMode
		if keyMode == "" {
			keyMode = "replace"
		}
		if err := updateOwnedChannelKeys(channel, ownedChannelKeyRequest{Action: keyMode}, keys); err != nil {
			return err
		}
	}
	if req.Keys != nil && req.KeyMode != "append" || before.Key != channel.Key && supplierProvided(&before, supplierKeyProof, &before.Key) {
		markSupplierValue(channel, supplierKeyProof, &channel.Key)
	}
	if err := validateOwnedCloudChannel(channel, channel.GetKeys(), true); err != nil {
		return err
	}
	if before.Id > 0 {
		bindingChanged := ownedCredentialBindingChanged(&before, channel)
		if req.KeyMode == "append" && (bindingChanged || !sameOwnedChannelAddress(before.GetBaseURL(), channel.GetBaseURL())) {
			return common.NewMessage("Changing upstream requires new credentials")
		}
		if bindingChanged {
			if err := checkSupplierRebind(&before, channel, keys); err != nil {
				return err
			}
		}
	}
	if req.Mode == "multi_to_single" {
		channel.ChannelInfo.IsMultiKey = true
		channel.ChannelInfo.MultiKeySize = len(keys)
		if channel.ChannelInfo.MultiKeyMode == "" {
			channel.ChannelInfo.MultiKeyMode = constant.MultiKeyModeRandom
		}
	}
	if req.KeyStrategy != "" {
		if err := updateOwnedChannelKeys(channel, ownedChannelKeyRequest{Action: "strategy", Strategy: req.KeyStrategy}, nil); err != nil {
			return err
		}
	}
	if channel.Id != 0 && req.Keys != nil {
		disableMultiKeyChannelIfUnavailable(channel)
		restoreMultiKeyChannelIfAvailable(channel)
	}
	if channel.Status == common.ChannelStatusEnabled && (channel.Models == "" || channel.BaseURL == nil || *channel.BaseURL == "") {
		return common.NewMessage("Invalid parameters")
	}
	return nil
}

func CreateOwnedChannel(c *gin.Context) {
	req, keys, err := readOwnedConfig(c, true)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	g, err := supplierRequestedGrant(c, req.supplierRouteInput)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if g.Enabled {
		req.routeDigests = map[int][32]byte{}
	}
	ids, err := createOwnedChannels(c, req, keys, g.Enabled)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	data := gin.H{"id": ids[0], "ids": ids}
	if g.Enabled {
		data["launches"] = launchSupplierImports(c, ids, req.supplierRouteInput, g, req.routeDigests)
	}
	respondSupplierImports(c, data)
}

// Only supplier-initiated writes carry a supplier identity. Platform edits
// and recovery use the same storage helpers with different authorization.
func validateSupplierMutation(c *gin.Context, tx *gorm.DB, owner int) error {
	identity, ok := middleware.GetStepUpIdentity(c)
	if !ok || model.ValidateSupplierWriter(tx, owner, identity) != nil {
		return common.NewMessage("Unauthorized, insufficient privileges")
	}
	return nil
}

// createOwnedChannels accepts only validated supplier fields. The programmatic
// importer checks duplicates under the same owner lock as account suspension.
func createOwnedChannels(c *gin.Context, req ownedChannelConfig, keys []string, reuseExisting bool) ([]int, error) {
	owner := c.GetInt("id")
	if owner <= 0 || len(keys) == 0 {
		return nil, common.NewMessage("Invalid parameters")
	}
	keySets := [][]string{keys}
	if req.Mode == "batch" {
		keySets = make([][]string, 0, len(keys))
		for _, key := range keys {
			keySets = append(keySets, []string{key})
		}
	}
	channels := make([]model.Channel, 0, len(keySets))
	validatedOrigins := make(map[string]bool)
	for i, channelKeys := range keySets {
		channel := model.Channel{
			OwnerUserID: owner, Type: constant.ChannelTypeOpenAI, Weight: common.GetPointer(uint(0)),
			Status: common.ChannelStatusManuallyDisabled, CreatedTime: common.GetTimestamp(),
		}
		if err := req.apply(&channel, channelKeys); err != nil {
			return nil, err
		}
		if req.BaseURL != nil && *req.BaseURL == "" && !validatedOrigins[channel.GetBaseURL()] {
			if service.ValidateOwnedChannelBaseURL(c.Request.Context(), channel.GetBaseURL()) != nil {
				return nil, common.NewMessage("Invalid base URL")
			}
			validatedOrigins[channel.GetBaseURL()] = true
		}
		if len(keySets) > 1 {
			suffix := fmt.Sprintf(" (%d)", i+1)
			name := []rune(channel.Name)
			channel.Name = string(name[:min(len(name), 100-len(suffix))]) + suffix
		}
		channels = append(channels, channel)
	}
	ids := make([]int, len(channels))
	pending := len(channels)
	err := model.OwnedChannelTransaction(c.Request.Context(), owner, 0, func(tx *gorm.DB, _ *model.Channel) error {
		if err := validateSupplierMutation(c, tx, owner); err != nil {
			return err
		}
		if reuseExisting {
			var err error
			pending, err = matchSupplierImports(tx, owner, channels, ids)
			if err != nil || pending == 0 {
				return err
			}
		}
		for i, channel := range channels {
			if ids[i] != 0 {
				continue
			}
			// The shallow field overrides the embedded model's GORM default.
			emptyGroup := ""
			row := struct {
				model.Channel `gorm:"embedded"`
				ExplicitGroup *string `gorm:"column:group"`
			}{Channel: channel, ExplicitGroup: &emptyGroup}
			if err := tx.Table("channels").Create(&row).Error; err != nil {
				return err
			}
			if err := writeOwnedAudit(c, tx, &row.Channel, "channel.create", "create", nil, ownedAuditSnapshot(&row.Channel)); err != nil {
				return err
			}
			ids[i] = row.Id
		}
		return model.BumpChannelSyncInTx(tx)
	})
	if err != nil {
		return nil, err
	}
	if req.routeDigests != nil {
		for i := range channels {
			if digest, err := supplierImportDigest(&channels[i]); err == nil {
				req.routeDigests[ids[i]] = digest
			}
		}
	}
	if pending > 0 {
		model.InitChannelCache()
		markAuditLogged(c)
	}
	return ids, nil
}

func UpdateOwnedChannel(c *gin.Context) {
	stored, ok := supplierByID(c, true)
	if !ok {
		return
	}
	req, keys, err := readOwnedConfig(c, false)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	updateSupplierConfig(c, stored, req, keys, false)
}

// Both front doors use the same validation and transaction. The caller may
// edit a draft without a grant, but never turn that into a live assignment.
func updateSupplierConfig(c *gin.Context, stored *model.Channel, req ownedChannelConfig, keys []string, standard bool) {
	if stored.PlatformBlocked && req.Status != nil && *req.Status == common.ChannelStatusEnabled {
		writeOwnedChannelMutationError(c, errSupplierPlatformBlocked)
		return
	}
	candidate := *stored
	if err := req.apply(&candidate, keys); err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	in := req.supplierRouteInput
	assigned := stored.OwnedApprovedAt > 0 || stored.HasOwnedRouteAssignment()
	if assigned && in.Weight == nil {
		in.Weight = common.GetPointer(stored.GetWeight())
		if in.Status == nil && stored.OwnedApprovedAt == 0 {
			// Metadata-only edits are not a request to launch a legacy draft.
			in.Status = common.GetPointer(stored.Status)
		}
	}
	if !assigned && in.Status != nil {
		if *in.Status == common.ChannelStatusEnabled || in.Group != nil && *in.Group != "" {
			in.defaults(stored)
		} else if in.Weight == nil && *in.Status == common.ChannelStatusManuallyDisabled {
			// A draft can be edited and kept paused without a route.
			in.Weight = common.GetPointer(0)
		}
	}
	g, err := supplierRequestedGrant(c, in)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if g.Enabled {
		executeSupplierRoute(c, *stored, candidate, g, in, standard)
		return
	}
	if assigned {
		before := *stored
		before.Key = candidate.Key
		if in.Priority.set || req.Group != nil || req.Weight != nil || supplierTargetChanged(&before, &candidate) {
			common.ApiErrorT(c, "Production channel configuration requires platform approval")
			return
		}
	}
	if in.Status != nil && *in.Status == common.ChannelStatusEnabled && !assigned {
		common.ApiErrorT(c, "Production channel configuration requires platform approval")
		return
	}
	// Validate the candidate outside the transaction, then require the locked
	// row to match that exact destination before a launch or key restoration.
	var validated map[int]string
	if in.Status != nil && *in.Status == common.ChannelStatusEnabled ||
		in.Status == nil && stored.Status != common.ChannelStatusEnabled && candidate.Status == common.ChannelStatusEnabled {
		if candidate.BaseURL == nil || service.ValidateOwnedChannelBaseURL(c.Request.Context(), *candidate.BaseURL) != nil {
			common.ApiErrorT(c, "Invalid base URL")
			return
		}
		validated = map[int]string{candidate.Id: *candidate.BaseURL}
	}
	result, err := mutateOwnedChannel(c, stored.Id, "channel.update", "edit", func(ch *model.Channel) error {
		if !ownedVerificationMatches(stored, ch) {
			return common.NewMessage("Channel destination changed; reload and retry")
		}
		if err := req.apply(ch, keys); err != nil {
			return err
		}
		if in.Status != nil {
			ch.Status = *in.Status
		}
		if ch.Status == common.ChannelStatusEnabled && validated != nil && supplierEnableBlockReason(ch, validated) != "" {
			return common.NewMessage("Production channel configuration requires platform approval")
		}
		if ch.Status == common.ChannelStatusEnabled && !hasEnabledMultiKey(ch) {
			return common.NewMessage("Invalid parameters")
		}
		candidate = *ch
		return nil
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if standard {
		notifyOwnedChannelMutation(c, result)
		common.ApiSuccess(c, supplierChannelView(&candidate, supplierReadGrant(c)))
		return
	}
	finishOwnedChannelMutation(c, result)
}

func PauseOwnedChannel(c *gin.Context) {
	setOwnedChannelStatus(c, common.ChannelStatusManuallyDisabled)
}
func SetOwnedChannelStatus(c *gin.Context) {
	var req ChannelStatusRequest
	if err := common.DecodeJsonBody(c.Request.Body, &req); err != nil || (req.Status != common.ChannelStatusManuallyDisabled && req.Status != common.ChannelStatusEnabled) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	setOwnedChannelStatus(c, req.Status)
}
func setOwnedChannelStatus(c *gin.Context, status int) {
	id, ok := ownedChannelID(c)
	if !ok {
		return
	}
	var validatedURL string
	if status == common.ChannelStatusEnabled {
		var destination model.Channel
		if err := model.DB.WithContext(c.Request.Context()).Model(&model.Channel{}).Select("base_url", "platform_blocked").
			Where("id = ? AND owner_user_id = ?", id, c.GetInt("id")).Take(&destination).Error; err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
		if destination.PlatformBlocked {
			writeOwnedChannelMutationError(c, errSupplierPlatformBlocked)
			return
		}
		if destination.BaseURL == nil || service.ValidateOwnedChannelBaseURL(c.Request.Context(), *destination.BaseURL) != nil {
			common.ApiErrorT(c, "Invalid base URL")
			return
		}
		validatedURL = *destination.BaseURL
	}
	result, err := mutateOwnedChannel(c, id, "channel.status_update", "status", func(channel *model.Channel) error {
		if status == common.ChannelStatusEnabled && channel.PlatformBlocked {
			return errSupplierPlatformBlocked
		}
		if status == common.ChannelStatusEnabled && (channel.OwnedApprovedAt <= 0 || !channel.HasOwnedRouteAssignment() || channel.Models == "" || channel.BaseURL == nil || *channel.BaseURL != validatedURL || !supportsOwnedChannelAPIKeys(channel) || len(channel.GetKeys()) == 0 || !hasEnabledMultiKey(channel)) {
			return common.NewMessage("Invalid parameters")
		}
		channel.Status = status
		if channel.PlatformBlocked {
			return nil
		}
		info := channel.GetOtherInfo()
		info["status_reason"] = "manual operation"
		info["status_time"] = common.GetTimestamp()
		channel.SetOtherInfo(info)
		return nil
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	finishOwnedChannelMutation(c, result)
}

type ownedMutationResult struct {
	notice               string
	oldGroups, oldModels string
	id                   int
	closeSockets         bool
	changed              bool
}

func mutateOwnedChannel(c *gin.Context, id int, action, operation string, change func(*model.Channel) error) (ownedMutationResult, error) {
	result := ownedMutationResult{}
	owner := c.GetInt("id")
	if owner <= 0 {
		return result, gorm.ErrRecordNotFound
	}
	return mutateSupplierChannel(c, owner, id, action, operation, change)
}

// A zero owner is reserved for a platform endpoint managing an existing supplier row.
func mutateSupplierChannel(c *gin.Context, owner, id int, action, operation string, change func(*model.Channel) error) (ownedMutationResult, error) {
	result := ownedMutationResult{}
	var retiredProxy string
	err := model.OwnedChannelTransaction(c.Request.Context(), owner, id, func(tx *gorm.DB, channel *model.Channel) error {
		if channel.OwnerUserID == 0 {
			return gorm.ErrRecordNotFound
		}
		if owner > 0 {
			if err := validateSupplierMutation(c, tx, owner); err != nil {
				return err
			}
		}
		var before model.AuditFields
		prevStatus, prevModels := channel.Status, channel.Models
		if channel.Status == common.ChannelStatusEnabled && channel.HasOwnedRouteAssignment() {
			result.oldGroups, result.oldModels = channel.Group, channel.Models
		}
		prevInfo := channel.OtherInfo
		prevTestModel, prevMapping := channel.TestModel, channel.ModelMapping
		original := *channel
		before = ownedAuditSnapshot(channel)
		if err := change(channel); err != nil {
			return err
		}
		var launchSync string
		if owner > 0 {
			if err := guardSupplierMutation(c, tx, &original, channel, &launchSync); err != nil {
				return err
			}
		} else {
			info := channel.GetOtherInfo()
			if model.CancelChannelAutomation(info) {
				channel.SetOtherInfo(info)
			}
		}
		after := ownedAuditSnapshot(channel)
		result.changed = supplierTargetChanged(&original, channel) || prevInfo != channel.OtherInfo || !reflect.DeepEqual(before, after)
		if result.changed {
			if proxy := supplierProxy(&original); proxy != supplierProxy(channel) {
				retiredProxy = proxy
			}
			columns := []string{"name", "remark", "tag", "priority", "type", "base_url", "models", "key", "channel_info", "status", "other_info", "settings", "other", "auto_ban", "header_override", "param_override", "OpenAIOrganization", "status_code_mapping", "setting"}
			if !equalStringPtr(prevMapping, channel.ModelMapping) {
				columns = append(columns, "model_mapping")
			}
			if !equalStringPtr(prevTestModel, channel.TestModel) {
				columns = append(columns, "test_model")
			}
			if err := tx.Model(channel).Select(columns).Updates(channel).Error; err != nil {
				return err
			}
		}
		if result.changed && (prevStatus != channel.Status || prevModels != channel.Models || original.PlatformBlocked != channel.PlatformBlocked || original.GetTag() != channel.GetTag() || original.GetPriority() != channel.GetPriority()) {
			if err := channel.UpdateAbilities(tx); err != nil {
				return err
			}
		}
		if result.changed {
			if launchSync == "" {
				if err := model.BumpChannelSyncInTx(tx); err != nil {
					return err
				}
			}
		}
		if result.changed && channel.OwnedApprovedAt > 0 {
			switch {
			case prevStatus != channel.Status && channel.Status != common.ChannelStatusEnabled:
				result.notice = "paused"
			case prevStatus != channel.Status && channel.Status == common.ChannelStatusEnabled:
				result.notice = "resumed"
			case operation == "replace":
				result.notice = "keys_replaced"
			}
		}
		result.id = channel.Id
		result.closeSockets = channel.Status != common.ChannelStatusEnabled && (prevStatus == common.ChannelStatusEnabled || action == "channel.status_update")
		return writeOwnedAudit(c, tx, channel, action, operation, before, ownedAuditSnapshot(channel))
	})
	if err == nil && retiredProxy != "" {
		service.InvalidateProxyClient(retiredProxy)
	}
	return result, err
}

func finishOwnedChannelMutation(c *gin.Context, result ownedMutationResult) {
	notifyOwnedChannelMutation(c, result)
	common.ApiSuccess(c, gin.H{"id": result.id})
}

func notifyOwnedChannelMutation(c *gin.Context, result ownedMutationResult) {
	if result.notice != "" {
		service.NotifyOwnedRoutingChange(result.id, result.notice, result.oldGroups, result.oldModels)
	}
	if result.changed {
		model.InitChannelCache()
	}
	if result.closeSockets {
		closeActiveChannelWebSockets([]int{result.id})
	}
	markAuditLogged(c)
}

func ownedAuditSnapshot(channel *model.Channel) model.AuditFields {
	keys := channel.GetKeys()
	hints := make([]map[string]any, 0, len(keys))
	for i, key := range keys {
		status := common.ChannelStatusEnabled
		if saved, ok := channel.ChannelInfo.MultiKeyStatusList[i]; ok {
			status = saved
		}
		hints = append(hints, map[string]any{"hint": ownedCredentialHint(channel.Type, key), "status": status})
	}
	var baseURL any = channel.BaseURL
	if channel.BaseURL != nil && *channel.BaseURL != "" {
		if _, err := service.OwnedChannelOrigin(*channel.BaseURL); err != nil {
			baseURL = "[redacted legacy URL]"
		}
	}
	routes, _ := readOwnedAdvancedCustom(channel)
	// Capture changes without recording a platform-supplied organization verbatim.
	orgRef := ""
	if org := channel.OpenAIOrganization; org != nil && *org != "" {
		orgRef = supplierProof(channel, "audit_org", *org)
	}
	return model.AuditFields{
		"name": channel.Name, "remark": channel.Remark, "type": channel.Type,
		"base_url": baseURL, "models": channel.Models, "status": channel.Status,
		"owned_approved_at": channel.OwnedApprovedAt, "platform_blocked": channel.PlatformBlocked, "group": channel.Group, "tag": channel.GetTag(),
		"priority": channel.GetPriority(), "weight": channel.GetWeight(),
		"key_count": len(keys), "keys": hints, "strategy": channel.ChannelInfo.MultiKeyMode,
		"test_model": channel.TestModel, "model_mapping": channel.ModelMapping,
		"advanced_custom": routes, "cloud": ownedCloudConfig(channel),
		"has_header_override": nonemptyOverride(channel.HeaderOverride), "has_param_override": nonemptyOverride(channel.ParamOverride),
		"has_proxy": supplierProxy(channel) != "", "auto_ban": channel.GetAutoBan(),
		"openai_organization_ref": orgRef,
	}
}

func writeOwnedAudit(c *gin.Context, tx *gorm.DB, channel *model.Channel, action, operation string, before, after model.AuditFields) error {
	params := model.AuditFields{"id": channel.Id, "action": operation, "name": channel.Name, "type": channel.Type, "status": channel.Status}
	if action == "channel.create" {
		params["count"] = 1
	}
	return model.WriteChannelAudit(tx, c, model.AuditLog{
		ChannelID: channel.Id, UserId: c.GetInt("id"), Username: c.GetString("username"), ActorRole: c.GetInt("role"),
		Category: model.AuditCategoryOperation, Action: action, Status: 200, Success: true, Content: auditContentEN(action, params),
		Other: model.AuditOther{Op: &model.AuditOperation{Action: action, Params: params},
			AdminInfo: auditOperatorInfo(c), RootInfo: model.AuditFields{"before": before, "after": after, "owner_user_id": channel.OwnerUserID}},
	})
}

// Platform edits use the current locked row when combining routing and key data.
// Select explicit submitted columns, including empty groups and other zero values.
func updatePlatformOwnedChannel(c *gin.Context, patch *PatchChannel, original *model.Channel, fields map[string]any) error {
	if _, present := fields["base_url"]; present && (patch.BaseURL == nil || len(*patch.BaseURL) > 2048 || service.ValidateOwnedChannelBaseURL(c.Request.Context(), *patch.BaseURL) != nil) {
		return common.NewMessage("Invalid base URL")
	}
	if _, ok := fields["models"]; ok {
		normalized, err := model.NormalizeOwnedChannelModels(patch.Models)
		if err != nil {
			return err
		}
		patch.Models = normalized
	}
	var keys []string
	var err error
	if patch.Key != "" {
		channelType := original.Type
		if _, ok := fields["type"]; ok {
			channelType = patch.Type
		}
		keys, err = parseOwnedCredentials(channelType, patch.Key)
		if err != nil {
			return err
		}
	}
	candidate, _, err := platformOwnedCandidate(patch, original, fields, keys)
	if err != nil {
		return err
	}
	probed := needsOwnedAdmission(original, &candidate)
	if probed {
		if err := verifyOwnedChannel(c.Request.Context(), &candidate, nil); err != nil {
			return err
		}
	}
	var notice, previousGroup, previousModels string
	err = model.OwnedChannelTransaction(c.Request.Context(), 0, patch.Id, func(tx *gorm.DB, stored *model.Channel) error {
		if stored.OwnerUserID == 0 {
			return gorm.ErrRecordNotFound
		}
		if channelHasSensitiveChanges(patch, stored, fields) && !authz.Can(c.GetInt("id"), c.GetInt("role"), authz.ChannelSensitiveWrite) {
			return common.NewMessage("Unauthorized, insufficient privileges")
		}
		if len(keys) > 0 && (stored.Type != original.Type || channelOrigin(stored.GetBaseURL()) != channelOrigin(original.GetBaseURL())) {
			return common.NewMessage("Channel destination changed; reload and retry")
		}
		current, columns, err := platformOwnedCandidate(patch, stored, fields, keys)
		if err != nil {
			return err
		}
		if needsOwnedAdmission(stored, &current) {
			if !probed || !ownedVerificationMatches(&candidate, &current) || !ownedVerificationMatches(original, stored) {
				return common.NewMessage("Channel changed during verification. Reload and retry")
			}
			if current.HasOwnedRouteAssignment() && current.OwnedApprovedAt == 0 {
				current.OwnedApprovedAt = common.GetTimestamp()
				columns = append(columns, "owned_approved_at")
			}
		}
		if ownedTargetChanged(stored, &current) || stored.Group != current.Group || stored.GetWeight() != current.GetWeight() || stored.GetPriority() != current.GetPriority() {
			info := stored.GetOtherInfo()
			changed := model.CancelChannelAutomation(info)
			if stored.Key != current.Key && info[supplierKeyProof] != nil {
				delete(info, supplierKeyProof)
				changed = true
			}
			if changed {
				current.SetOtherInfo(info)
				columns = append(columns, "other_info")
			}
		}
		if len(columns) > 0 {
			if err := tx.Model(&model.Channel{}).Where("id = ?", current.Id).Select(columns).Updates(&current).Error; err != nil {
				return err
			}
		}
		if err := current.UpdateAbilities(tx); err != nil {
			return err
		}
		if err := model.BumpChannelSyncInTx(tx); err != nil {
			return err
		}
		if stored.OwnedApprovedAt == 0 && current.OwnedApprovedAt > 0 {
			notice = "admitted"
		} else if stored.OwnedApprovedAt > 0 && (ownedTargetChanged(stored, &current) ||
			stored.Group != current.Group || stored.GetWeight() != current.GetWeight() || stored.GetPriority() != current.GetPriority()) {
			notice = "platform_edit"
		}
		previousGroup, previousModels = stored.Group, stored.Models
		if err := writeOwnedAudit(c, tx, &current, "channel.update", "platform_edit", ownedAuditSnapshot(stored), ownedAuditSnapshot(&current)); err != nil {
			return err
		}
		patch.Channel = current
		return nil
	})
	if err == nil && notice != "" {
		service.NotifyOwnedRoutingChange(patch.Id, notice, previousGroup, previousModels)
	}
	return err
}

func needsOwnedAdmission(before, after *model.Channel) bool {
	if before.Key != after.Key {
		return true
	}
	if after.HasOwnedRouteAssignment() && (!before.HasOwnedRouteAssignment() || before.OwnedApprovedAt == 0) {
		return true
	}
	return (before.OwnedApprovedAt > 0 || after.HasOwnedRouteAssignment()) && ownedTargetChanged(before, after)
}

func supplierTargetChanged(before, after *model.Channel) bool {
	return ownedTargetChanged(before, after) || !equalStringPtr(before.StatusCodeMapping, after.StatusCodeMapping) || !reflect.DeepEqual(before.AutoBan, after.AutoBan)
}

func ownedTargetChanged(before, after *model.Channel) bool {
	return before.Key != after.Key || before.Type != after.Type || before.Models != after.Models ||
		!equalStringPtr(before.BaseURL, after.BaseURL) || !equalStringPtr(before.ModelMapping, after.ModelMapping) ||
		!equalStringPtr(before.OpenAIOrganization, after.OpenAIOrganization) || !equalStringPtr(before.HeaderOverride, after.HeaderOverride) ||
		!equalStringPtr(before.ParamOverride, after.ParamOverride) || !equalStringPtr(before.Setting, after.Setting) ||
		before.OtherSettings != after.OtherSettings || before.Other != after.Other
}

func applyOwnedPatchField[T any](fields map[string]any, columns *[]string, name string, target *T, value T) {
	if _, ok := fields[name]; ok {
		*target = value
		*columns = append(*columns, name)
	}
}

// Build the same candidate for the probe and the locked write, including
// explicit zero and NULL values. Only the submitted fields are ever persisted.
func platformOwnedCandidate(patch *PatchChannel, stored *model.Channel, fields map[string]any, keys []string) (model.Channel, []string, error) {
	current := *stored
	columns := make([]string, 0, len(fields)+2)
	applyOwnedPatchField(fields, &columns, "type", &current.Type, patch.Type)
	applyOwnedPatchField(fields, &columns, "name", &current.Name, patch.Name)
	applyOwnedPatchField(fields, &columns, "remark", &current.Remark, patch.Remark)
	applyOwnedPatchField(fields, &columns, "base_url", &current.BaseURL, patch.BaseURL)
	applyOwnedPatchField(fields, &columns, "models", &current.Models, patch.Models)
	applyOwnedPatchField(fields, &columns, "group", &current.Group, patch.Group)
	applyOwnedPatchField(fields, &columns, "priority", &current.Priority, patch.Priority)
	applyOwnedPatchField(fields, &columns, "weight", &current.Weight, patch.Weight)
	applyOwnedPatchField(fields, &columns, "model_mapping", &current.ModelMapping, patch.ModelMapping)
	applyOwnedPatchField(fields, &columns, "status_code_mapping", &current.StatusCodeMapping, patch.StatusCodeMapping)
	applyOwnedPatchField(fields, &columns, "auto_ban", &current.AutoBan, patch.AutoBan)
	applyOwnedPatchField(fields, &columns, "tag", &current.Tag, patch.Tag)
	applyOwnedPatchField(fields, &columns, "test_model", &current.TestModel, patch.TestModel)
	if _, ok := fields["openai_organization"]; ok {
		current.OpenAIOrganization = patch.OpenAIOrganization
		columns = append(columns, "OpenAIOrganization")
	}
	applyOwnedPatchField(fields, &columns, "header_override", &current.HeaderOverride, patch.HeaderOverride)
	applyOwnedPatchField(fields, &columns, "param_override", &current.ParamOverride, patch.ParamOverride)
	applyOwnedPatchField(fields, &columns, "setting", &current.Setting, patch.Setting)
	applyOwnedPatchField(fields, &columns, "settings", &current.OtherSettings, patch.OtherSettings)
	applyOwnedPatchField(fields, &columns, "other", &current.Other, patch.Other)
	if _, err := readOwnedAdvancedCustom(&current); err != nil {
		return current, nil, err
	}
	if ownedCredentialBindingChanged(stored, &current) {
		if patch.KeyMode != nil && *patch.KeyMode == "append" {
			return current, nil, common.NewMessage("Changing upstream requires new credentials")
		}
		if err := checkOwnedRebind(stored, keys); err != nil {
			return current, nil, err
		}
	}
	if len(keys) > 0 {
		action := "replace"
		if patch.KeyMode != nil && *patch.KeyMode == "append" {
			action = "append"
		}
		if err := updateOwnedChannelKeys(&current, ownedChannelKeyRequest{Action: action}, keys); err != nil {
			return current, nil, err
		}
		columns = append(columns, "key", "channel_info")
	}
	if patch.MultiKeyMode != nil && *patch.MultiKeyMode != "" {
		mode := constant.MultiKeyMode(*patch.MultiKeyMode)
		if mode != constant.MultiKeyModePolling && mode != constant.MultiKeyModeRandom {
			return current, nil, common.NewMessage("Invalid parameters")
		}
		current.ChannelInfo.MultiKeyMode = mode
		if len(keys) == 0 {
			columns = append(columns, "channel_info")
		}
	}
	if err := validateOwnedCloudChannel(&current, current.GetKeys(), false); err != nil {
		return current, nil, err
	}
	if !supportsOwnedChannelAPIKeys(&current) || (current.Status == common.ChannelStatusEnabled && (current.Models == "" || current.BaseURL == nil || channelOrigin(*current.BaseURL) == "" || len(current.GetKeys()) == 0)) {
		return current, nil, common.NewMessage("Invalid parameters")
	}
	return current, columns, nil
}
