package model

import (
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

var group2model2channels map[string]map[string][]int // enabled channel
var channelsIDM map[int]*Channel                     // all channels include disabled
// channel2advancedCustomConfig caches parsed Advanced Custom (type 58) configs so
// path-aware selection avoids re-parsing JSON per request. Refreshed on full sync.
var channel2advancedCustomConfig map[int]*kitdto.AdvancedCustomConfig
var channelSyncLock sync.RWMutex

// channelCacheReloadLock runs one channel cache reload at a time, so a reload
// that read the database earlier never publishes over a later one.
var channelCacheReloadLock sync.Mutex

func InitChannelCache() {
	if err := ReloadChannelCache(); err != nil {
		common.SysError(common.LogText("failed to load channels: %s", err.Error()))
	}
}

// ReloadChannelCache returns a failed read to the node synchronizer so it
// retries the same revision while traffic continues using the previous view.
func ReloadChannelCache() error {
	channelCacheReloadLock.Lock()
	defer channelCacheReloadLock.Unlock()
	if !common.MemoryCacheEnabled {
		InvalidatePricingCache()
		rebuildTaskAliasView()
		return nil
	}
	newChannelId2channel := make(map[int]*Channel)
	newChannel2advancedCustomConfig := make(map[int]*kitdto.AdvancedCustomConfig)
	newGroup2model2channels := make(map[string]map[string][]int)
	var channels []*Channel
	if err := DB.Find(&channels).Error; err != nil {
		return err
	}
	for _, channel := range channels {
		newChannelId2channel[channel.Id] = channel
		channel.prepareRelaySnapshot()
		if channel.ChannelInfo.IsMultiKey {
			channel.Keys = channel.GetKeys()
			channel.pollingCursor = new(atomic.Int64)
			channel.pollingCursor.Store(int64(channel.ChannelInfo.MultiKeyPollingIndex))
		}
		if channel.Type == constant.ChannelTypeAdvancedCustom {
			if config := channel.GetOtherSettings().AdvancedCustom; config != nil {
				newChannel2advancedCustomConfig[channel.Id] = config
			}
		}
		if !channel.routingEnabled() {
			continue
		}
		models := channel.GetModels()
		for _, group := range channel.GetGroups() {
			if newGroup2model2channels[group] == nil {
				newGroup2model2channels[group] = make(map[string][]int)
			}
			for _, model := range models {
				newGroup2model2channels[group][model] = append(newGroup2model2channels[group][model], channel.Id)
			}
		}
	}

	// sort by priority
	for group, model2channels := range newGroup2model2channels {
		for model, channels := range model2channels {
			sort.Slice(channels, func(i, j int) bool {
				return newChannelId2channel[channels[i]].GetPriority() > newChannelId2channel[channels[j]].GetPriority()
			})
			newGroup2model2channels[group][model] = channels
		}
	}

	channelSyncLock.Lock()
	group2model2channels = newGroup2model2channels
	for id, channel := range newChannelId2channel {
		if old := channelsIDM[id]; old != nil && old.pollingCursor != nil && old.Key == channel.Key &&
			channel.ChannelInfo.MultiKeyMode == constant.MultiKeyModePolling && old.ChannelInfo.MultiKeyMode == constant.MultiKeyModePolling {
			channel.pollingCursor = old.pollingCursor
		}
	}
	channelsIDM = newChannelId2channel
	channel2advancedCustomConfig = newChannel2advancedCustomConfig
	channelSyncLock.Unlock()
	// Lock ordering: InvalidatePricingCache acquires updatePricingLock, and
	// GetPricing (holding updatePricingLock) nests channelSyncLock.RLock via
	// loadPricingAdvancedCustomConfigs. channelSyncLock MUST be released before
	// invalidating the pricing cache, otherwise the reversed order deadlocks.
	InvalidatePricingCache()
	rebuildTaskAliasView()
	common.SysLog(common.LogText("channels synced from database"))
	return nil
}

func SyncChannelCache(frequency int) {
	for {
		time.Sleep(time.Duration(frequency) * time.Second)
		common.SysLog(common.LogText("syncing channels from database"))
		InitChannelCache()
	}
}

func GetRandomSatisfiedChannel(
	group string,
	model string,
	retry int,
	filters []dto.ChannelFilter,
) (*Channel, error) {
	return GetRandomSatisfiedChannelMatching(group, model, retry, filters, nil)
}

// GetRandomSatisfiedChannelMatching applies an optional request-local exclusion
// before ranking candidates. accept must be read-only and cannot access the
// DB or channel cache: memory-backed selection holds the channel read lock.
func GetRandomSatisfiedChannelMatching(group, model string, retry int, filters []dto.ChannelFilter, accept func(*Channel) bool) (*Channel, error) {
	if !common.MemoryCacheEnabled {
		return getChannelMatching(group, model, retry, filters, accept)
	}

	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	candidates := func(name string) []int {
		ids, _ := filterCandidateIDs(group2model2channels[group][name], model, filters)
		if accept == nil {
			return ids
		}
		// ids may alias the shared cache.
		found := make([]int, 0, len(ids))
		for _, id := range ids {
			if ch := channelsIDM[id]; ch != nil && accept(ch) {
				found = append(found, id)
			}
		}
		return found
	}
	channels := candidates(model)

	// If no channels found, try to find channels with the normalized model name.
	if len(channels) == 0 {
		normalizedModel := ratio_setting.RoutingMatchModelName(model)
		if normalizedModel != model {
			channels = candidates(normalizedModel)
		}
	}

	if len(channels) == 0 {
		return nil, nil
	}

	if len(channels) == 1 {
		if channel, ok := channelsIDM[channels[0]]; ok {
			return channel, nil
		}
		return nil, fmt.Errorf("database consistency error: channel #%d does not exist, please contact the administrator", channels[0])
	}

	uniquePriorities := make(map[int]bool)
	for _, channelId := range channels {
		if channel, ok := channelsIDM[channelId]; ok {
			uniquePriorities[int(channel.GetPriority())] = true
		} else {
			return nil, fmt.Errorf("database consistency error: channel #%d does not exist, please contact the administrator", channelId)
		}
	}
	var sortedUniquePriorities []int
	for priority := range uniquePriorities {
		sortedUniquePriorities = append(sortedUniquePriorities, priority)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(sortedUniquePriorities)))

	if retry >= len(uniquePriorities) {
		retry = len(uniquePriorities) - 1
	}
	targetPriority := int64(sortedUniquePriorities[retry])

	// get the priority for the given retry number
	var sumWeight = 0
	var targetChannels []*Channel
	for _, channelId := range channels {
		if channel, ok := channelsIDM[channelId]; ok {
			if channel.GetPriority() == targetPriority {
				sumWeight += channel.GetWeight()
				targetChannels = append(targetChannels, channel)
			}
		} else {
			return nil, fmt.Errorf("database consistency error: channel #%d does not exist, please contact the administrator", channelId)
		}
	}

	if len(targetChannels) == 0 {
		return nil, errors.New(fmt.Sprintf("no channel found, group: %s, model: %s, priority: %d", group, model, targetPriority))
	}

	// smoothing factor and adjustment
	smoothingFactor := 1
	smoothingAdjustment := 0

	if sumWeight == 0 {
		// when all channels have weight 0, set sumWeight to the number of channels and set smoothing adjustment to 100
		// each channel's effective weight = 100
		sumWeight = len(targetChannels) * 100
		smoothingAdjustment = 100
	} else if sumWeight/len(targetChannels) < 10 {
		// when the average weight is less than 10, set smoothing factor to 100
		smoothingFactor = 100
	}

	// Calculate the total weight of all channels up to endIdx
	totalWeight := sumWeight * smoothingFactor

	// Generate a random value in the range [0, totalWeight)
	randomWeight := rand.Intn(totalWeight)

	// Find a channel based on its weight
	for _, channel := range targetChannels {
		randomWeight -= channel.GetWeight()*smoothingFactor + smoothingAdjustment
		if randomWeight < 0 {
			return channel, nil
		}
	}
	// return null if no channel is not found
	return nil, errors.New("channel not found")
}

func CacheGetChannel(id int) (*Channel, error) {
	if !common.MemoryCacheEnabled {
		return GetChannelById(id, true)
	}
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	c, ok := channelsIDM[id]
	if !ok {
		return nil, fmt.Errorf("channel #%d no longer exists", id)
	}
	return c, nil
}

func CacheGetChannelInfo(id int) (*ChannelInfo, error) {
	if !common.MemoryCacheEnabled {
		channel, err := GetChannelById(id, true)
		if err != nil {
			return nil, err
		}
		return &channel.ChannelInfo, nil
	}
	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	c, ok := channelsIDM[id]
	if !ok {
		return nil, fmt.Errorf("channel #%d no longer exists", id)
	}
	return &c.ChannelInfo, nil
}

// Reload just the affected row on automatic status changes. Serialize the
// read and publication with full rebuilds, so neither can install stale data
// over a newer snapshot. No polling or database lock is held by the caller.
func refreshChannelStatusCache(id int) {
	if !common.MemoryCacheEnabled {
		return
	}
	channelCacheReloadLock.Lock()
	defer channelCacheReloadLock.Unlock()
	channel, err := GetChannelById(id, true)
	if err != nil {
		return
	}
	channelSyncLock.Lock()
	defer channelSyncLock.Unlock()
	old := channelsIDM[id]
	if old == nil {
		return
	}
	publishChannelStateLocked(old, channel)
}

// The key list, enabled indexes and routing membership must become visible
// together. Callers hold channelSyncLock and pass a private copy of the row.
func publishChannelStateLocked(old, channel *Channel) {
	id := channel.Id
	channel.Keys = nil
	channel.Keys = channel.GetKeys()
	channel.pollingCursor = nil
	if channel.ChannelInfo.IsMultiKey {
		channel.pollingCursor = old.pollingCursor
		if channel.pollingCursor == nil || old.Key != channel.Key || old.ChannelInfo.MultiKeyMode != channel.ChannelInfo.MultiKeyMode {
			channel.pollingCursor = new(atomic.Int64)
			channel.pollingCursor.Store(int64(channel.ChannelInfo.MultiKeyPollingIndex))
		}
	}
	channel.prepareRelaySnapshot()
	channelsIDM[id] = channel
	if old.routingEnabled() == channel.routingEnabled() && old.Group == channel.Group &&
		old.Models == channel.Models && old.GetPriority() == channel.GetPriority() {
		return
	}
	for _, group := range old.GetGroups() {
		for _, model := range old.GetModels() {
			if routes := group2model2channels[group]; routes != nil {
				routes[model] = slices.DeleteFunc(routes[model], func(n int) bool { return n == id })
			}
		}
	}
	if !channel.routingEnabled() {
		return
	}
	if group2model2channels == nil {
		group2model2channels = make(map[string]map[string][]int)
	}
	for _, group := range channel.GetGroups() {
		if group2model2channels[group] == nil {
			group2model2channels[group] = make(map[string][]int)
		}
		for _, model := range channel.GetModels() {
			ids := append(group2model2channels[group][model], id)
			sort.SliceStable(ids, func(i, j int) bool { return channelsIDM[ids[i]].GetPriority() > channelsIDM[ids[j]].GetPriority() })
			group2model2channels[group][model] = ids
		}
	}
}

func CacheUpdateChannelStatus(id int, status int) {
	if !common.MemoryCacheEnabled {
		return
	}
	channelSyncLock.Lock()
	defer channelSyncLock.Unlock()
	if channel, ok := channelsIDM[id]; ok {
		updated := *channel
		updated.Status = status
		channelsIDM[id] = &updated
	}
	if status != common.ChannelStatusEnabled {
		// delete the channel from group2model2channels
		for group, model2channels := range group2model2channels {
			for model, channels := range model2channels {
				for i, channelId := range channels {
					if channelId == id {
						// remove the channel from the slice
						group2model2channels[group][model] = append(channels[:i], channels[i+1:]...)
						break
					}
				}
			}
		}
	}
}

func CacheUpdateChannel(channel *Channel) {
	if !common.MemoryCacheEnabled {
		return
	}
	channelSyncLock.Lock()
	if channel == nil {
		channelSyncLock.Unlock()
		return
	}

	if channelsIDM == nil {
		channelsIDM = make(map[int]*Channel)
	}
	if oldChannel, ok := channelsIDM[channel.Id]; ok {
		logger.LogDebug(nil, "CacheUpdateChannel before: id=%d, name=%s, status=%d, polling_index=%d", channel.Id, channel.Name, channel.Status, oldChannel.ChannelInfo.MultiKeyPollingIndex)
	}
	copyChannel := *channel
	channel = &copyChannel
	if channel.ChannelInfo.IsMultiKey {
		channel.Keys = nil
		channel.Keys = channel.GetKeys()
		if old := channelsIDM[channel.Id]; old != nil && old.Key == channel.Key && old.pollingCursor != nil {
			channel.pollingCursor = old.pollingCursor
		} else {
			channel.pollingCursor = new(atomic.Int64)
			channel.pollingCursor.Store(int64(channel.ChannelInfo.MultiKeyPollingIndex))
		}
	}
	channel.prepareRelaySnapshot()
	channelsIDM[channel.Id] = channel
	if channel2advancedCustomConfig == nil {
		channel2advancedCustomConfig = make(map[int]*kitdto.AdvancedCustomConfig)
	}
	delete(channel2advancedCustomConfig, channel.Id)
	if channel.Type == constant.ChannelTypeAdvancedCustom {
		if config := channel.GetOtherSettings().AdvancedCustom; config != nil {
			channel2advancedCustomConfig[channel.Id] = config
		}
	}
	logger.LogDebug(nil, "CacheUpdateChannel after: id=%d, name=%s, status=%d, polling_index=%d", channel.Id, channel.Name, channel.Status, channel.ChannelInfo.MultiKeyPollingIndex)
	// Lock ordering: do NOT hold channelSyncLock while calling
	// InvalidatePricingCache. GetPricing acquires updatePricingLock first and then
	// channelSyncLock.RLock (via loadPricingAdvancedCustomConfigs); acquiring
	// updatePricingLock while holding channelSyncLock would be an AB-BA deadlock.
	channelSyncLock.Unlock()
	InvalidatePricingCache()
}
