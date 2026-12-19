package controller

import (
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Compare the effective persisted row in the transaction, not the caller's
// field names. Partial updates, concurrent rotations and tag edits must agree.
func checkPlatformCredentialBinding(tx *gorm.DB, c *gin.Context, before, after *model.Channel, replace bool, fields map[string]any) error {
	if before.OwnerUserID != 0 {
		return nil
	}
	a, b := before.GetSetting(), after.GetSetting()
	oldOptions, newOptions := before.GetOtherSettings(), after.GetOtherSettings()
	// A partial edit can omit type. Vertex uses Other to choose the host,
	// while e.g. Azure uses the same field for its API version.
	regionChanged := after.Type == constant.ChannelTypeVertexAi && !sameChannelOverride(&before.Other, &after.Other)
	if regionChanged {
		if err := validateVertexRegions(after.Other); err != nil {
			return err
		}
	}
	urlChanged, proxyChanged := before.GetBaseURL() != after.GetBaseURL(), a.Proxy != b.Proxy
	otherChange := regionChanged || before.Type != after.Type || a.TLSInsecureSkipVerify != b.TLSInsecureSkipVerify ||
		!slices.Equal(a.RequestPlugins, b.RequestPlugins) || !slices.Equal(a.TaskPluginBindings(), b.TaskPluginBindings()) ||
		!reflect.DeepEqual(oldOptions.AdvancedCustom, newOptions.AdvancedCustom) ||
		!reflect.DeepEqual(oldOptions.PluginConfig, newOptions.PluginConfig) ||
		!sameChannelOverride(before.HeaderOverride, after.HeaderOverride) || !sameChannelOverride(before.ParamOverride, after.ParamOverride)
	if !(urlChanged || proxyChanged || otherChange) || model.RootChannelAccess(tx, c, service.AccessTokenScopeOf(authz.ChannelSecretView), false) {
		return nil
	}
	// Only single-channel edits by a sensitive writer can reuse the stored key.
	// Tag edits supply no fields. An appended key must not carry other keys along.
	_, hasURL := fields["base_url"]
	_, hasSettings := fields["setting"]
	reuse := !otherChange && (!urlChanged || hasURL) && (!proxyChanged || hasSettings) &&
		before.Key == after.Key && c.GetInt("role") == common.RoleAdminUser &&
		authz.Can(c.GetInt("id"), common.RoleAdminUser, authz.ChannelSensitiveWrite) &&
		(!c.GetBool("use_access_token") || c.GetBool("access_token_legacy") ||
			service.AccessTokenScopeGranted(c.GetStringSlice("access_token_scopes"), service.AccessTokenScopeOf(authz.ChannelSensitiveWrite)))
	if before.Key != "" && !replace && !reuse {
		return errSavedModelPreviewTarget
	}
	// An explicit replacement key does not authorize forwarding other stored
	// credentials, including previous headers or an authenticated proxy.
	if nonemptyOverride(before.HeaderOverride) && sameChannelOverride(before.HeaderOverride, after.HeaderOverride) ||
		nonemptyOverride(before.ParamOverride) && sameChannelOverride(before.ParamOverride, after.ParamOverride) ||
		!reuse && a.Proxy != "" && a.Proxy == b.Proxy ||
		len(oldOptions.PluginConfig) > 0 && reflect.DeepEqual(oldOptions.PluginConfig, newOptions.PluginConfig) ||
		retainsAdvancedAuth(oldOptions.AdvancedCustom, newOptions.AdvancedCustom) {
		return common.NewMessage("Remove platform overrides before changing upstream")
	}
	return nil
}

func retainsAdvancedAuth(before, after *dto.AdvancedCustomConfig) bool {
	if before == nil || after == nil {
		return false
	}
	previous := make(map[string]struct{})
	for _, route := range before.Routes {
		if route.Auth != nil && route.Auth.Value != "" {
			previous[route.Auth.Value] = struct{}{}
		}
	}
	for _, route := range after.Routes {
		if route.Auth != nil {
			if _, ok := previous[route.Auth.Value]; ok {
				return true
			}
		}
	}
	return false
}

func sameChannelOverride(before, after *string) bool {
	if !nonemptyOverride(before) && !nonemptyOverride(after) {
		return true
	}
	if before == nil || after == nil {
		return false
	}
	// The web editor can reformat JSON without changing the route.
	if *before == *after {
		return true
	}
	var a, b map[string]any
	return common.UnmarshalJsonStr(*before, &a) == nil && common.UnmarshalJsonStr(*after, &b) == nil && reflect.DeepEqual(a, b)
}

// Keep routing metadata in a disabled draft. Only retain known structural
// settings, never opaque provider credentials or embedded authorization values.
func stripPlatformCopyCredentials(ch *model.Channel) {
	settings := ch.GetSetting()
	other := ch.GetOtherSettings()
	ch.Key, ch.Keys, ch.ChannelInfo = "", nil, model.ChannelInfo{}
	ch.Status = common.ChannelStatusManuallyDisabled
	ch.Other, ch.OtherInfo, ch.OtherSettings = "", "", ""
	ch.ParamOverride, ch.HeaderOverride, ch.OpenAIOrganization, ch.Setting = nil, nil, nil, nil
	if settings.TaskPluginKey != "" || len(settings.TaskExtendPluginKeys) > 0 {
		ch.SetSetting(dto.ChannelSettings{TaskPluginKey: settings.TaskPluginKey, TaskExtendPluginKeys: settings.TaskExtendPluginKeys})
	}
	if ch.Type == constant.ChannelTypeAdvancedCustom && other.AdvancedCustom != nil {
		routes := slices.Clone(other.AdvancedCustom.Routes)
		for i := range routes {
			routes[i].Auth = nil
			routes[i].UpstreamPath, _, _ = strings.Cut(routes[i].UpstreamPath, "?")
		}
		ch.SetOtherSettings(dto.ChannelOtherSettings{AdvancedCustom: &dto.AdvancedCustomConfig{Routes: routes}})
	}
	if ch.BaseURL != nil {
		if u, err := url.Parse(*ch.BaseURL); err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			ch.BaseURL = nil
		}
	}
}
