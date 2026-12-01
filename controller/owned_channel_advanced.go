package controller

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

var ownedAdvancedEndpoints = []struct {
	path string
	kind constant.EndpointType
}{
	{"/v1/chat/completions", constant.EndpointTypeOpenAI},
	{"/v1/responses", constant.EndpointTypeOpenAIResponse},
	{"/v1/messages", constant.EndpointTypeAnthropic},
	{"/v1/embeddings", constant.EndpointTypeEmbeddings},
}

const ownedAdvancedRouteError = "Advanced Custom requires native forwarding routes on the channel Base URL with a reference to its API key"

var plainOwnedRoutePath = regexp.MustCompile(`^/[a-zA-Z0-9_./~-]*$`)

func validateOwnedAdvancedCustom(config *dto.AdvancedCustomConfig) error {
	invalid := common.NewMessage(ownedAdvancedRouteError)
	if config == nil || len(config.Routes) == 0 || len(config.Routes) > 16 {
		return invalid
	}
	hasForwarding := false
	for _, route := range config.Routes {
		incoming, upstream := strings.TrimSpace(route.IncomingPath), strings.TrimSpace(route.UpstreamPath)
		supported := incoming == dto.AdvancedCustomModelListPath
		for _, endpoint := range ownedAdvancedEndpoints {
			if incoming == endpoint.path {
				supported = true
				hasForwarding = true
				break
			}
		}
		if !supported || !route.IsNative() || route.PassThroughBodyEnabled || len(upstream) > 512 ||
			!plainOwnedRoutePath.MatchString(upstream) || strings.HasPrefix(upstream, "//") ||
			path.Clean(upstream) != strings.TrimSuffix(upstream, "/") && upstream != "/" ||
			len(route.Models) > 100 {
			return invalid
		}
		if auth := route.Auth; auth != nil {
			name, value := strings.TrimSpace(auth.Name), strings.TrimSpace(auth.Value)
			if strings.TrimSpace(auth.Type) != dto.AdvancedCustomAuthTypeHeader ||
				!(strings.EqualFold(name, "Authorization") && value == "Bearer {api_key}" ||
					strings.EqualFold(name, "X-Api-Key") && value == "{api_key}") {
				return invalid
			}
		}
		for _, rule := range route.Models {
			rule = strings.TrimSpace(rule)
			normalized, err := model.NormalizeOwnedChannelModels(rule)
			if normalized != rule || err != nil || strings.Contains(rule, ",") || strings.HasPrefix(rule, "re:") {
				return invalid
			}
		}
	}
	if !hasForwarding || config.Validate() != nil {
		return invalid
	}
	return nil
}

func readOwnedAdvancedCustom(channel *model.Channel) (*dto.AdvancedCustomConfig, error) {
	if channel.Type != constant.ChannelTypeAdvancedCustom {
		return nil, nil
	}
	var settings dto.ChannelOtherSettings
	if err := common.UnmarshalJsonStr(channel.OtherSettings, &settings); err != nil {
		return nil, common.NewMessage(ownedAdvancedRouteError)
	}
	if err := validateOwnedAdvancedCustom(settings.AdvancedCustom); err != nil {
		return nil, err
	}
	return settings.AdvancedCustom, nil
}

// Only the typed route list is writable by the supplier. Preserve every other
// setting, including keys this version of the server does not recognize.
func setOwnedAdvancedCustom(channel *model.Channel, config *dto.AdvancedCustomConfig) error {
	settings := make(map[string]json.RawMessage)
	if channel.OtherSettings != "" && (common.UnmarshalJsonStr(channel.OtherSettings, &settings) != nil || settings == nil) {
		return common.NewMessage("Invalid parameters")
	}
	if config == nil {
		delete(settings, "advanced_custom")
	} else {
		encoded, err := common.Marshal(config)
		if err != nil {
			return err
		}
		settings["advanced_custom"] = encoded
	}
	encoded, err := common.Marshal(settings)
	if err != nil {
		return err
	}
	channel.OtherSettings = string(encoded)
	return nil
}

func hasOwnedPlatformOtherSettings(channel *model.Channel) bool {
	if channel.OtherSettings == "" || channel.OtherSettings == "{}" {
		return false
	}
	var settings map[string]json.RawMessage
	if common.UnmarshalJsonStr(channel.OtherSettings, &settings) != nil || settings == nil {
		return true
	}
	if channel.Type == constant.ChannelTypeAdvancedCustom {
		if _, err := readOwnedAdvancedCustom(channel); err != nil {
			return true
		}
		delete(settings, "advanced_custom")
	}
	if isOwnedCloudChannel(channel.Type) {
		if ownedCloudConfig(channel) == nil {
			return true
		}
		for _, field := range supplierCloudSettingFields {
			delete(settings, field)
		}
	}
	return len(settings) != 0
}
