package model

import (
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

// Owned channels enter service only after an operator assigns a positive
// routing weight. Platform channels retain their historical weight semantics.
func (channel *Channel) routingEnabled() bool {
	return channel.Status == common.ChannelStatusEnabled && !channel.PlatformBlocked && (channel.OwnerUserID == 0 || channel.OwnedApprovedAt > 0 && channel.HasOwnedRouteAssignment())
}

// HasOwnedRouteAssignment reports a platform allocation independently of pause or ban.
func (channel *Channel) HasOwnedRouteAssignment() bool {
	return channel.OwnerUserID != 0 && channel.GetWeight() > 0 && len(channel.GetGroups()) > 0
}

// OwnedRouteMatches checks the actual configuration of an owned channel in
// addition to any cached pin or old ability row.
func (channel *Channel) OwnedRouteMatches(group, model string) bool {
	if !channel.routingEnabled() || !slices.Contains(channel.GetGroups(), group) {
		return false
	}
	models := channel.GetModels()
	return slices.Contains(models, model) || slices.Contains(models, ratio_setting.RoutingMatchModelName(model))
}

func IsChannelEnabledForGroupModel(group string, modelName string, channelID int) bool {
	if group == "" || modelName == "" || channelID <= 0 {
		return false
	}
	if !common.MemoryCacheEnabled {
		return isChannelEnabledForGroupModelDB(group, modelName, channelID)
	}

	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	if group2model2channels == nil {
		return false
	}

	if isChannelIDInList(group2model2channels[group][modelName], channelID) {
		return true
	}
	normalized := ratio_setting.RoutingMatchModelName(modelName)
	if normalized != "" && normalized != modelName {
		return isChannelIDInList(group2model2channels[group][normalized], channelID)
	}
	return false
}

func IsChannelEnabledForAnyGroupModel(groups []string, modelName string, channelID int) bool {
	if len(groups) == 0 {
		return false
	}
	for _, g := range groups {
		if IsChannelEnabledForGroupModel(g, modelName, channelID) {
			return true
		}
	}
	return false
}

func isChannelEnabledForGroupModelDB(group string, modelName string, channelID int) bool {
	names := []string{modelName}
	if normalized := ratio_setting.RoutingMatchModelName(modelName); normalized != "" && normalized != modelName {
		names = append(names, normalized)
	}
	// Affinity and existing WebSocket sessions must not trust a leftover ability
	// for an owned channel whose assignment or status has since changed.
	var channel Channel
	ability := DB.Model(&Ability{}).Select("channel_id").
		Where("channel_id = ? AND "+commonGroupCol+" = ? AND model IN ? AND enabled = ?", channelID, group, names, true)
	row := DB.Model(&Channel{}).Select("owner_user_id", "group", "models", "status", "platform_blocked", "weight", "owned_approved_at").
		Where("id IN (?)", ability).Limit(1).Scan(&channel)
	return row.Error == nil && row.RowsAffected == 1 && (channel.OwnerUserID == 0 || channel.OwnedRouteMatches(group, modelName))
}

func isChannelIDInList(list []int, channelID int) bool {
	return slices.Contains(list, channelID)
}
