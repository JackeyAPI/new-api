package model

import (
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

// Built before publication under the channel cache lock. Only relay selection
// reads this snapshot. Editors and database-backed reads use the raw fields.
type channelReadSnapshot struct {
	setting         dto.ChannelSettings
	other           dto.ChannelOtherSettings
	params, headers map[string]any
	enabled         []int
}

func (ch *Channel) prepareRelaySnapshot() {
	snap := &channelReadSnapshot{setting: ch.GetSetting(), other: ch.GetOtherSettings(), params: ch.GetParamOverride(), headers: ch.GetHeaderOverride()}
	if ch.ChannelInfo.IsMultiKey {
		for i := range ch.GetKeys() {
			if status, ok := ch.ChannelInfo.MultiKeyStatusList[i]; !ok || status == common.ChannelStatusEnabled {
				snap.enabled = append(snap.enabled, i)
			}
		}
	}
	ch.readSnapshot = snap
}
func copyOverride(v any) any {
	switch src := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(src))
		for k, x := range src {
			m[k] = copyOverride(x)
		}
		return m
	case []any:
		list := make([]any, len(src))
		for i, x := range src {
			list[i] = copyOverride(x)
		}
		return list
	default:
		return src
	}
}

func (ch *Channel) RelaySettings() (dto.ChannelSettings, dto.ChannelOtherSettings, map[string]any, map[string]any) {
	snap := ch.readSnapshot
	if snap == nil {
		return ch.GetSetting(), ch.GetOtherSettings(), ch.GetParamOverride(), ch.GetHeaderOverride()
	}
	setting, other := snap.setting, snap.other
	if setting.OwnedBaseURL != nil {
		setting.OwnedBaseURL = common.GetPointer(*setting.OwnedBaseURL)
	}
	setting.RequestPlugins = slices.Clone(setting.RequestPlugins)
	setting.TaskExtendPluginKeys = slices.Clone(setting.TaskExtendPluginKeys)
	if other.AdvancedCustom != nil {
		// Advanced configurations have arbitrarily nested template rules.
		other = ch.GetOtherSettings()
	} else {
		if other.OpenRouterEnterprise != nil {
			other.OpenRouterEnterprise = common.GetPointer(*other.OpenRouterEnterprise)
		}
		other.UpstreamModelUpdateLastDetectedModels = slices.Clone(other.UpstreamModelUpdateLastDetectedModels)
		other.UpstreamModelUpdateLastRemovedModels = slices.Clone(other.UpstreamModelUpdateLastRemovedModels)
		other.UpstreamModelUpdateIgnoredModels = slices.Clone(other.UpstreamModelUpdateIgnoredModels)
		other.PluginConfig = slices.Clone(other.PluginConfig)
	}
	return setting, other, copyOverride(snap.params).(map[string]any), copyOverride(snap.headers).(map[string]any)
}
