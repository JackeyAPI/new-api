package controller

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type ownedChannelKeyRequest struct {
	ExpectedBaseURL *string               `json:"expected_base_url"`
	ExpectedType    *int                  `json:"expected_type"`
	Action          string                `json:"action"`
	Keys            string                `json:"keys"`
	KeyID           string                `json:"key_id"`
	Strategy        constant.MultiKeyMode `json:"strategy"`
}

type ownedChannelKey struct {
	DisableReason string `json:"disable_reason,omitempty"`
	DisabledAt    int64  `json:"disabled_at,omitempty"`
	Id            string `json:"id"`
	Hint          string `json:"hint"`
	Status        int    `json:"status"`
}

const maxOwnedChannelKeys = 256

func ownedChannelKeyID(channelID int, key string) string {
	// Use an opaque, stable handle so a concurrent delete/index shift cannot
	// make a partner disable or delete a different key than the one selected.
	mac := hmac.New(sha256.New, []byte(common.CryptoSecret))
	mac.Write([]byte("owned-channel-key:" + strconv.Itoa(channelID) + ":" + key))
	return hex.EncodeToString(mac.Sum(nil))
}

func parseOwnedChannelKeys(input string) ([]string, error) {
	return parseOwnedKeyLines(input, 512, maxOwnedChannelKeys)
}

func parseOwnedKeyLines(input string, keyBytes, keyLimit int) ([]string, error) {
	if len(input) > keyLimit*(keyBytes+1) {
		return nil, common.NewMessage("Invalid parameters")
	}
	keys := make([]string, 0)
	seen := make(map[string]struct{})
	for line := range strings.SplitSeq(input, "\n") {
		key := strings.TrimSpace(line)
		if key == "" {
			continue
		}
		if len(key) > keyBytes || strings.IndexFunc(key, func(r rune) bool { return r < '!' || r > '~' }) >= 0 ||
			strings.HasPrefix(key, "{") || strings.HasPrefix(key, "[") {
			return nil, common.NewMessage("Invalid parameters")
		}
		if _, exists := seen[key]; !exists {
			seen[key] = struct{}{}
			keys = append(keys, key)
		}
		if len(keys) > keyLimit {
			return nil, common.NewMessage("Invalid parameters")
		}
	}
	if len(keys) == 0 {
		return nil, common.NewMessage("Invalid parameters")
	}
	return keys, nil
}

func supportsOwnedChannelAPIKeys(channel *model.Channel) bool {
	return channel.SupportsOwnedChannelAPIKeys()
}

func GetOwnedChannelKeys(c *gin.Context) {
	id, ok := ownedChannelID(c)
	if !ok {
		return
	}
	var channel model.Channel
	if err := model.DB.Where("id = ? AND owner_user_id = ?", id, c.GetInt("id")).Take(&channel).Error; err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if !supportsOwnedChannelAPIKeys(&channel) {
		common.ApiErrorT(c, "This channel type does not support self-service key management")
		return
	}
	keys := channel.GetKeys()
	result := make([]ownedChannelKey, 0, len(keys))
	for index, key := range keys {
		hint := ownedCredentialHint(channel.Type, key)
		status := common.ChannelStatusEnabled
		if savedStatus, exists := channel.ChannelInfo.MultiKeyStatusList[index]; exists {
			status = savedStatus
		}
		entry := ownedChannelKey{Id: ownedChannelKeyID(channel.Id, key), Hint: hint, Status: status}
		if status != common.ChannelStatusEnabled {
			entry.DisabledAt = channel.ChannelInfo.MultiKeyDisabledTime[index]
			if status == common.ChannelStatusAutoDisabled {
				entry.DisableReason = safeOwnedDisableReason(channel.ChannelInfo.MultiKeyDisabledReason[index])
			}
		}
		result = append(result, entry)
	}
	common.ApiSuccess(c, gin.H{
		"keys": result, "multi_key": channel.ChannelInfo.IsMultiKey, "strategy": channel.ChannelInfo.MultiKeyMode,
	})
}

func UpdateOwnedChannelKeys(c *gin.Context) {
	id, ok := ownedChannelID(c)
	if !ok {
		return
	}
	var request ownedChannelKeyRequest
	if err := common.DecodeJsonBody(c.Request.Body, &request); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	var submitted []string
	if request.Action == "append" || request.Action == "replace" {
		if request.ExpectedType == nil || request.ExpectedBaseURL == nil || channelOrigin(*request.ExpectedBaseURL) == "" {
			common.ApiErrorT(c, "Channel destination changed; reload and retry")
			return
		}
		var err error
		submitted, err = parseOwnedCredentials(*request.ExpectedType, request.Keys)
		if err != nil {
			common.ApiError(c, err)
			return
		}
	}

	var preview *model.Channel
	if request.Action == "append" || request.Action == "replace" || request.Action == "enable" {
		preview = new(model.Channel)
		if err := model.DB.WithContext(c.Request.Context()).Where("id = ? AND owner_user_id = ?", id, c.GetInt("id")).Take(preview).Error; err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
		if (request.ExpectedType != nil && *request.ExpectedType != preview.Type) || (request.ExpectedBaseURL != nil && *request.ExpectedBaseURL != preview.GetBaseURL()) {
			common.ApiErrorT(c, "Channel destination changed; reload and retry")
			return
		}
		candidates := submitted
		if request.Action == "enable" {
			for _, key := range preview.GetKeys() {
				if ownedChannelKeyID(id, key) == request.KeyID {
					candidates = []string{key}
					break
				}
			}
			if len(candidates) == 0 {
				common.ApiErrorT(c, "Invalid parameters")
				return
			}
		}
		if !middleware.AllowOwnedChannelProbe(c) {
			return
		}
		if err := verifyOwnedChannel(c.Request.Context(), preview, candidates); err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
	}
	result, err := mutateOwnedChannel(c, id, "channel.multi_key_manage", request.Action, func(channel *model.Channel) error {
		if preview != nil && !ownedVerificationMatches(preview, channel) {
			return common.NewMessage("Channel destination changed; reload and retry")
		}
		if (request.ExpectedType != nil && *request.ExpectedType != channel.Type) || (request.ExpectedBaseURL != nil && *request.ExpectedBaseURL != channel.GetBaseURL()) {
			return common.NewMessage("Channel destination changed; reload and retry")
		}
		if !supportsOwnedChannelAPIKeys(channel) {
			return common.NewMessage("This channel type does not support self-service key management")
		}
		if err := updateOwnedChannelKeys(channel, request, submitted); err != nil {
			return err
		}
		disableMultiKeyChannelIfUnavailable(channel)
		restoreMultiKeyChannelIfAvailable(channel)
		return nil
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	finishOwnedChannelMutation(c, result)

}

func ownedKeyHint(key string) string {
	if len(key) > 8 {
		return "••••" + key[len(key)-4:]
	}
	return "••••"
}

func updateOwnedChannelKeys(channel *model.Channel, request ownedChannelKeyRequest, submitted []string) error {
	keys := channel.GetKeys()
	info := &channel.ChannelInfo
	switch request.Action {
	case "append", "replace":
		next := submitted
		if request.Action == "append" {
			next = slices.Clone(keys)
			for _, key := range submitted {
				if !slices.Contains(next, key) {
					next = append(next, key)
				}
			}
		}
		limit := maxOwnedChannelKeys
		if isOwnedCloudChannel(channel.Type) {
			limit = maxOwnedCloudCredentials
		}
		if len(next) > limit {
			return common.NewMessage("Invalid parameters")
		}
		setOwnedChannelKeys(channel, keys, next)
		if request.Strategy != "" {
			return updateOwnedChannelKeys(channel, ownedChannelKeyRequest{Action: "strategy", Strategy: request.Strategy}, nil)
		}
	case "strategy":
		if !info.IsMultiKey || (request.Strategy != constant.MultiKeyModeRandom && request.Strategy != constant.MultiKeyModePolling) {
			return common.NewMessage("Invalid parameters")
		}
		info.MultiKeyMode = request.Strategy
	case "enable", "disable", "delete":
		index := slices.IndexFunc(keys, func(key string) bool {
			return hmac.Equal([]byte(ownedChannelKeyID(channel.Id, key)), []byte(request.KeyID))
		})
		if index < 0 {
			return common.NewMessage("Invalid parameters")
		}
		switch request.Action {
		case "enable":
			delete(info.MultiKeyStatusList, index)
			delete(info.MultiKeyDisabledReason, index)
			delete(info.MultiKeyDisabledTime, index)
		case "disable":
			info.IsMultiKey = true
			info.MultiKeySize = len(keys)
			if info.MultiKeyMode == "" {
				info.MultiKeyMode = constant.MultiKeyModeRandom
			}
			if info.MultiKeyStatusList == nil {
				info.MultiKeyStatusList = make(map[int]int)
			}
			if info.MultiKeyStatusList[index] != common.ChannelStatusManuallyDisabled {
				if info.MultiKeyDisabledTime == nil {
					info.MultiKeyDisabledTime = map[int]int64{}
				}
				info.MultiKeyDisabledTime[index] = common.GetTimestamp()
				delete(info.MultiKeyDisabledReason, index)
			}
			info.MultiKeyStatusList[index] = common.ChannelStatusManuallyDisabled
		case "delete":
			if len(keys) == 1 {
				return common.NewMessage("Cannot delete the last key")
			}
			next := slices.Delete(slices.Clone(keys), index, index+1)
			setOwnedChannelKeys(channel, keys, next)
		}
	default:
		return common.NewMessage("Invalid parameters")
	}
	return nil
}

func setOwnedChannelKeys(channel *model.Channel, previous, next []string) {
	info := &channel.ChannelInfo
	oldIndex := make(map[string]int, len(previous))
	for index, key := range previous {
		oldIndex[key] = index
	}
	statuses := make(map[int]int)
	reasons := make(map[int]string)
	times := make(map[int]int64)
	for index, key := range next {
		previousIndex, exists := oldIndex[key]
		if !exists {
			continue
		}
		if status, ok := info.MultiKeyStatusList[previousIndex]; ok {
			statuses[index] = status
		}
		if reason, ok := info.MultiKeyDisabledReason[previousIndex]; ok {
			reasons[index] = reason
		}
		if disabledAt, ok := info.MultiKeyDisabledTime[previousIndex]; ok {
			times[index] = disabledAt
		}
	}
	info.IsMultiKey = info.IsMultiKey || len(next) > 1
	if info.IsMultiKey {
		info.MultiKeySize = len(next)
		if info.MultiKeyMode == "" {
			info.MultiKeyMode = constant.MultiKeyModeRandom
		}
	}
	info.MultiKeyStatusList = statuses
	info.MultiKeyDisabledTime = times
	info.MultiKeyDisabledReason = reasons
	if !slices.Equal(previous, next) {
		info.MultiKeyPollingIndex = 0
	}
	channel.Key = strings.Join(next, "\n")
	channel.Keys = nil
}

func writeOwnedChannelMutationError(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
		return
	}
	var message *common.Message
	if errors.As(err, &message) {
		common.ApiError(c, message)
		return
	}
	common.ApiErrorT(c, "Failed to update channel")
}

func managePlatformSupplierKeys(c *gin.Context, request MultiKeyManageRequest) {
	if multiKeyActionRequiresSensitiveWrite(request.Action) && !authz.Can(c.GetInt("id"), c.GetInt("role"), authz.ChannelSensitiveWrite) {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}
	var preview *model.Channel
	if request.Action == "enable_key" || request.Action == "enable_all_keys" {
		preview = new(model.Channel)
		if err := model.DB.WithContext(c.Request.Context()).Where("id = ? AND owner_user_id <> 0", request.ChannelId).Take(preview).Error; err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
		keys := preview.GetKeys()
		if request.Action == "enable_key" {
			if request.KeyIndex == nil || *request.KeyIndex < 0 || *request.KeyIndex >= len(keys) {
				common.ApiErrorT(c, "Key index out of range")
				return
			}
			keys = []string{keys[*request.KeyIndex]}
		}
		if !middleware.AllowOwnedChannelProbe(c) {
			return
		}
		if err := verifyOwnedChannel(c.Request.Context(), preview, keys); err != nil {
			writeOwnedChannelMutationError(c, err)
			return
		}
	}
	result, err := mutateSupplierChannel(c, 0, request.ChannelId, "channel.multi_key_manage", request.Action, func(channel *model.Channel) error {
		if preview != nil && !ownedVerificationMatches(preview, channel) {
			return common.NewMessage("Channel destination changed; reload and retry")
		}
		if !channel.ChannelInfo.IsMultiKey {
			return common.NewMessage("This channel is not in multi-key mode")
		}
		if err := applyPlatformSupplierKeyAction(channel, request); err != nil {
			return err
		}
		disableMultiKeyChannelIfUnavailable(channel)
		restoreMultiKeyChannelIfAvailable(channel)
		return nil
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	finishOwnedChannelMutation(c, result)
}

func applyPlatformSupplierKeyAction(channel *model.Channel, request MultiKeyManageRequest) error {
	keys := channel.GetKeys()
	info := &channel.ChannelInfo
	switch request.Action {
	case "enable_key", "disable_key", "delete_key":
		if request.KeyIndex == nil || *request.KeyIndex < 0 || *request.KeyIndex >= len(keys) {
			return common.NewMessage("Key index out of range")
		}
		action := strings.TrimSuffix(request.Action, "_key")
		return updateOwnedChannelKeys(channel, ownedChannelKeyRequest{Action: action, KeyID: ownedChannelKeyID(channel.Id, keys[*request.KeyIndex])}, nil)
	case "enable_all_keys":
		info.MultiKeyStatusList, info.MultiKeyDisabledReason, info.MultiKeyDisabledTime = nil, nil, nil
	case "disable_all_keys":
		if info.MultiKeyStatusList == nil {
			info.MultiKeyStatusList = make(map[int]int)
		}
		for i := range keys {
			if status := info.MultiKeyStatusList[i]; status == 0 || status == common.ChannelStatusEnabled {
				info.MultiKeyStatusList[i] = common.ChannelStatusManuallyDisabled
			}
		}
	case "delete_disabled_keys":
		remaining := make([]string, 0, len(keys))
		for i, key := range keys {
			if info.MultiKeyStatusList[i] != common.ChannelStatusAutoDisabled {
				remaining = append(remaining, key)
			}
		}
		if len(remaining) == 0 {
			return common.NewMessage("Cannot delete the last key")
		}
		if len(remaining) == len(keys) {
			return common.NewMessage("No auto-disabled keys to delete")
		}
		setOwnedChannelKeys(channel, keys, remaining)
	default:
		return common.NewMessage("Unsupported operation")
	}
	return nil
}
