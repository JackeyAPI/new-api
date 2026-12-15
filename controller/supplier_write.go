package controller

import (
	"crypto/sha256"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/vertex"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// New API uploads wrap the channel, edits send it directly. Decode only fields
// the supplier may supply. In particular, a whole-form submission can include
// platform defaults without ever granting access to those columns.
type supplierChannelInput struct {
	supplierRouteInput
	supplierOptions
	ID           int                   `json:"id"`
	Type         *int                  `json:"type"`
	Tag          *string               `json:"tag"`
	Name         *string               `json:"name"`
	Remark       *string               `json:"remark"`
	BaseURL      *string               `json:"base_url"`
	Models       *string               `json:"models"`
	ModelMapping *string               `json:"model_mapping"`
	TestModel    *string               `json:"test_model"`
	Key          string                `json:"key"`
	Other        *string               `json:"other"`
	Settings     *string               `json:"settings"`
	KeyMode      string                `json:"key_mode"`
	MultiKeyMode constant.MultiKeyMode `json:"multi_key_mode"`
}

// Map "other" and "settings" into the existing allowlist. Never copy raw
// settings or channel_info. Advanced fields have their own typed validators.
func (in supplierChannelInput) config(c *gin.Context, stored *model.Channel, mode string) (ownedChannelConfig, []string, error) {
	create := stored == nil
	invalid := common.NewMessage("Invalid parameters")
	req := ownedChannelConfig{supplierOptions: in.supplierOptions, supplierRouteInput: in.supplierRouteInput, Tag: in.Tag, TestModel: in.TestModel, ModelMapping: in.ModelMapping, Name: in.Name, Remark: in.Remark, Type: in.Type, Models: in.Models, BaseURL: in.BaseURL, Mode: mode}
	if strings.TrimSpace(in.Key) != "" {
		req.Keys = &in.Key
		if !create {
			req.KeyMode = in.KeyMode
		}
	}
	ch := model.Channel{Type: constant.ChannelTypeOpenAI}
	if !create {
		ch = *stored
		if req.Type == nil {
			req.Type = &stored.Type
		}
		if req.Keys != nil && req.BaseURL == nil && *req.Type == stored.Type {
			req.BaseURL = new(stored.GetBaseURL())
		}
		if stored.ChannelInfo.IsMultiKey || strings.Contains(in.Key, "\n") || req.KeyMode == "append" {
			req.KeyStrategy = in.MultiKeyMode
		}
	}
	if in.Type != nil {
		ch.Type = *in.Type
	}
	if create && (req.BaseURL == nil || strings.TrimSpace(*req.BaseURL) == "") {
		req.BaseURL = new(constant.GetChannelBaseURL(ch.Type))
	}
	if in.Other != nil {
		ch.Other = *in.Other
	}
	if in.Settings != nil {
		ch.OtherSettings = *in.Settings
	}
	if isOwnedCloudChannel(ch.Type) {
		cfg := ownedCloudConfig(&ch)
		if cfg == nil {
			return req, nil, invalid
		}
		switch ch.Type {
		case constant.ChannelTypeAzure:
			if cfg.AzureVersion == "" {
				cfg.AzureVersion = constant.AzureDefaultAPIVersion
			}
		case constant.ChannelTypeAws:
			if cfg.AwsAPI == "" {
				cfg.AwsAPI = dto.AwsApiTypeInvokeModel
			}
			if cfg.AwsKeyType == "" {
				cfg.AwsKeyType = dto.AwsKeyTypeAKSK
			}
		case constant.ChannelTypeVertexAi:
			if strings.HasPrefix(strings.TrimSpace(cfg.VertexRegion), "{") {
				var regions map[string]string
				if common.UnmarshalJsonStr(cfg.VertexRegion, &regions) != nil || len(regions) != 1 || regions["default"] == "" {
					return req, nil, invalid
				}
				cfg.VertexRegion = regions["default"]
			}
			if cfg.VertexVersion == "" {
				cfg.VertexVersion = "v1"
			}
			if cfg.VertexKeyType == "" {
				cfg.VertexKeyType = dto.VertexKeyTypeJSON
			}
		}
		if create || !reflect.DeepEqual(cfg, ownedCloudConfig(stored)) {
			req.Cloud = cfg
		}
	}
	if ch.Type == constant.ChannelTypeAdvancedCustom && (create || in.Settings != nil) {
		custom, err := readOwnedAdvancedCustom(&ch)
		if err != nil {
			return req, nil, err
		}
		req.AdvancedCustom = custom
	}
	return validateOwnedConfig(c, req, create)
}

func supplierDeploymentAliases(ch *model.Channel, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return "", nil
	}
	invalid := common.NewMessage("Invalid parameters")
	var aliases map[string]string
	if len(raw) > 64<<10 || common.UnmarshalJsonStr(raw, &aliases) != nil || aliases == nil {
		return "", invalid
	}
	if len(aliases) == 0 {
		return "", nil
	}
	names := ch.GetModels()
	for name, target := range aliases {
		if !slices.Contains(names, name) || target == "" || len(target) > 255 || strings.TrimSpace(target) != target ||
			strings.ContainsAny(target, "\x00\r\n,?#%\\") || strings.Contains(target, "..") ||
			ch.Type == constant.ChannelTypeAzure && !ownedAzureModel.MatchString(target) {
			return "", invalid
		}
		if _, _, err := helper.ResolveChannelModel(aliases, name); err != nil {
			return "", invalid
		}
	}
	encoded, err := common.Marshal(aliases)
	return string(encoded), err
}

func SupplierAddChannel(c *gin.Context) {
	var body struct {
		Mode         string                `json:"mode"`
		MultiKeyMode constant.MultiKeyMode `json:"multi_key_mode"`
		Channel      *supplierChannelInput `json:"channel"`
	}
	if common.DecodeJsonBody(c.Request.Body, &body) != nil || body.Channel == nil || body.Mode == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	req, keys, err := body.Channel.config(c, nil, body.Mode)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if body.Mode == "multi_to_single" {
		req.KeyStrategy = body.MultiKeyMode
	}
	indices, err := supplierInputIndices(req, keys)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	g, err := supplierRequestedGrant(c, body.Channel.supplierRouteInput)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if g.Enabled {
		req.routeDigests = map[int][32]byte{}
	}
	ids, err := createOwnedChannels(c, req, keys, true)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	results := make([]gin.H, 0, len(indices))
	for i, channel := range indices {
		if channel >= 0 {
			results = append(results, gin.H{"input_index": i, "channel_id": ids[channel]})
		}
	}
	data := gin.H{"ids": ids, "results": results}
	if g.Enabled {
		data["launches"] = launchSupplierImports(c, ids, body.Channel.supplierRouteInput, g, req.routeDigests)
	}
	if len(ids) == 1 {
		data["id"] = ids[0]
	}
	respondSupplierImports(c, data)
}

// Preserve the client's input positions, including gaps and duplicate keys.
// For multi_to_single every nonempty input maps to the same channel.
func supplierInputIndices(req ownedChannelConfig, keys []string) ([]int, error) {
	if req.Mode == "single" {
		return []int{0}, nil
	}
	invalid := common.NewMessage("Invalid parameters")
	raw := strings.TrimSpace(*req.Keys)
	var inputs []string
	if req.Type != nil && *req.Type == constant.ChannelTypeVertexAi && strings.HasPrefix(raw, "[") {
		// The credentials were already validated. Re-encode the same typed
		// representation without parsing each private key a second time.
		var accounts []vertex.Credentials
		if common.UnmarshalJsonStr(raw, &accounts) != nil {
			return nil, invalid
		}
		for _, account := range accounts {
			encoded, err := common.Marshal(account)
			if err != nil {
				return nil, invalid
			}
			inputs = append(inputs, string(encoded))
		}
	} else if req.Type != nil && *req.Type == constant.ChannelTypeVertexAi && strings.HasPrefix(raw, "{") {
		return []int{0}, nil
	} else {
		inputs = strings.Split(*req.Keys, "\n")
	}
	indices := make([]int, len(inputs))
	used := 0
	for i, s := range inputs {
		key := strings.TrimSpace(s)
		if key == "" {
			indices[i] = -1
			continue
		}
		used++
		if used > maxOwnedChannelKeys {
			return nil, invalid
		}
		if req.Mode == "batch" {
			indices[i] = slices.Index(keys, key)
			if indices[i] < 0 {
				return nil, invalid
			}
		}
	}
	return indices, nil
}

// Scope retries to one owner and logical upstream. A shared address with
// different keys or model sets remains distinct. No key enters an SQL filter,
// audit identity or client-visible deduplication token.
func supplierImportDigest(ch *model.Channel) ([32]byte, error) {
	address, err := url.Parse(ch.GetBaseURL())
	if err != nil {
		return [32]byte{}, err
	}
	models, keys := ch.GetModels(), slices.Clone(ch.GetKeys())
	slices.Sort(models)
	slices.Sort(keys)
	routes, err := readOwnedAdvancedCustom(ch)
	if err != nil {
		return [32]byte{}, err
	}
	mapping, err := supplierDeploymentAliases(ch, ch.GetModelMapping())
	if err != nil {
		return [32]byte{}, err
	}
	b, err := common.Marshal([]any{ch.Type, channelOrigin(ch.GetBaseURL()), strings.TrimRight(address.EscapedPath(), "/"), models, keys, ownedCloudConfig(ch), routes, mapping})
	return sha256.Sum256(b), err
}

func matchSupplierImports(tx *gorm.DB, owner int, channels []model.Channel, ids []int) (int, error) {
	var existing []model.Channel
	if err := tx.Select("id", "type", "key", "models", "model_mapping", "base_url", "other", "settings").
		Where("owner_user_id = ? AND type = ?", owner, channels[0].Type).Order("id").Find(&existing).Error; err != nil {
		return 0, err
	}
	known := make(map[[32]byte]int, len(existing))
	for i := range existing {
		digest, err := supplierImportDigest(&existing[i])
		if err != nil {
			continue // An invalid legacy address cannot match a validated input.
		}
		if known[digest] == 0 {
			known[digest] = existing[i].Id
		}
	}
	pending := 0
	for i := range channels {
		digest, err := supplierImportDigest(&channels[i])
		if err != nil {
			return 0, err
		}
		ids[i] = known[digest]
		if ids[i] == 0 {
			pending++
		}
	}
	return pending, nil
}

func SupplierUpdateChannel(c *gin.Context) {
	var input supplierChannelInput
	if common.DecodeJsonBody(c.Request.Body, &input) != nil || input.ID <= 0 || c.GetInt("id") <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	var stored model.Channel
	if err := supplierRows(c).Where("id = ?", input.ID).Take(&stored).Error; err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	req, keys, err := input.config(c, &stored, "")
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if input.Weight == nil && input.Group == nil && !input.Priority.set && input.Status == nil && input.Tag == nil && input.Name == nil && input.Remark == nil && input.Type == nil && input.BaseURL == nil && input.Models == nil &&
		req.Cloud == nil && req.AdvancedCustom == nil && req.Keys == nil && req.KeyStrategy == "" && input.TestModel == nil && input.ModelMapping == nil && input.supplierOptions == (supplierOptions{}) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	updateSupplierConfig(c, &stored, req, keys, true)
}
