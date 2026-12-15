package model

import (
	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// Lock the owner before checking its channels, in the same order as self-service creation.
func ensureUserHasNoChannels(tx *gorm.DB, userID int) error {
	var user User
	if err := lockForUpdate(tx.Unscoped()).Select("id", "role").Take(&user, userID).Error; err != nil {
		return err
	}
	var ids []int
	if err := tx.Model(&Channel{}).Where("owner_user_id = ?", userID).Limit(1).Pluck("id", &ids).Error; err != nil {
		return err
	}
	if len(ids) != 0 {
		return common.NewMessage("Remove the owned channels before deleting this account")
	}
	if user.Role == common.RoleChannelAdminUser {
		return tx.Where("owner_user_id = ?", userID).Delete(&SupplierGrant{}).Error
	}
	return nil
}

func freezeOwnedChannels(tx *gorm.DB, userID int, hooks []ChannelChangeHook) error {
	// Re-enabling a suspended supplier, or granting the role again, must
	// never resurrect the previous self-admission authority or its revision.
	if err := tx.Model(&SupplierGrant{}).Where("owner_user_id = ? AND enabled = ?", userID, true).Updates(map[string]any{
		"enabled": false, "allowed_groups": "[]", "allowed_hosts": "[]", "max_weight": 0, "revision": gorm.Expr("revision + 1"),
	}).Error; err != nil {
		return err
	}
	var channels []Channel
	if err := lockForUpdate(tx).Where("owner_user_id = ?", userID).Order("id").Find(&channels).Error; err != nil {
		return err
	}
	if len(channels) == 0 {
		return nil
	}
	if err := tx.Model(&Channel{}).Where("owner_user_id = ?", userID).Updates(map[string]any{"platform_blocked": true, "status": common.ChannelStatusManuallyDisabled}).Error; err != nil {
		return err
	}
	ids := make([]int, 0, len(channels))
	for i := range channels {
		before := &channels[i]
		ids = append(ids, before.Id)
		if before.PlatformBlocked && before.Status == common.ChannelStatusManuallyDisabled {
			continue
		}
		after := *before
		after.PlatformBlocked, after.Status = true, common.ChannelStatusManuallyDisabled
		for _, hook := range hooks {
			if err := hook(tx, before, &after); err != nil {
				return err
			}
		}
	}
	for first := 0; first < len(ids); first += 500 {
		if err := tx.Model(&Ability{}).Where("channel_id IN ?", ids[first:min(first+500, len(ids))]).Update("enabled", false).Error; err != nil {
			return err
		}
	}
	return bumpSyncTopic(tx, SyncTopicChannels)
}
