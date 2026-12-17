package service

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// Conservatively refuse automatic withdrawal if any eligible HTTP client
// could be forced onto an unavailable channel. No affinity records are read.
func AutomationMayWithdraw(modelName string) bool {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	cfg := operation_setting.GetChannelAffinitySetting()
	if cfg == nil || !cfg.Enabled {
		return true
	}
	for _, rule := range cfg.Rules {
		mode, _ := EffectiveSessionMode(cfg, rule)
		if mode != "strict" || !matchAnyRegexCached(rule.ModelRegex, modelName) {
			continue
		}
		if len(rule.PathRegex) == 0 || matchAnyRegexCached(rule.PathRegex, "/v1/responses") || matchAnyRegexCached(rule.PathRegex, "/v1/chat/completions") {
			return false
		}
	}
	return true
}

// Use the same Azure aliases as the 429 retry path. Export no key, endpoint,
// plain hash or token prefix, only server-keyed equivalence classes.
func AutomationPools(ch *model.Channel) (string, string) {
	host, key := quotaHost(ch.GetBaseURL()), strings.TrimSpace(ch.Key)
	if ch.ChannelInfo.IsMultiKey || host == "" || key == "" {
		return "", ""
	}
	if ch.HeaderOverride != nil && *ch.HeaderOverride != "" {
		var headers map[string]any
		if common.UnmarshalJsonStr(*ch.HeaderOverride, &headers) != nil || overridesCredentials(headers) {
			return "", ""
		}
	}
	return common.HmacSha256("v7/host/"+host, common.CryptoSecret)[:24], common.HmacSha256("v7/key/"+key, common.CryptoSecret)[:24]
}
