package model

import (
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// Only positive changes occupy this five-minute alert ledger. It is never
// consulted to grant or deny a supplier's requested routing weight.
type SupplierShareGain struct {
	ID      int64  `gorm:"primaryKey"`
	OwnerID int    `gorm:"index:,composite:owner_pool"`
	Pool    string `gorm:"size:64;index:,composite:owner_pool"`
	At      int64  `gorm:"index"`
	Gain    float64
}

// Committed transfers are independent of the laptop's observation store. An
// outstanding request that times out must not consume a second budget on retry.
type AutomationTransfer struct {
	ID          int64  `gorm:"primaryKey"`
	OperationID string `gorm:"size:32;uniqueIndex"`
	ChannelID   int
	Priority    int64 `gorm:"index"`
	At          int64 `gorm:"index"`
	WindowEnd   int64
	Regular     bool
	Amount      int
}

// Lock in ID order for the last-route check and multi-writer recovery budget.
// Never hold these locks across an upstream probe.
func AutomationPool(tx *gorm.DB, group string, lock bool) ([]Channel, error) {
	var channels []Channel
	q := AutomationGroup(tx, group).Order("id")
	if lock {
		q = lockForUpdate(q)
	}
	err := q.Find(&channels).Error
	return channels, err
}

func CancelChannelAutomation(info map[string]any) bool {
	changed := false
	for key := range info {
		if strings.HasPrefix(key, "automation_") || key == "cooldown_until" {
			delete(info, key)
			changed = true
		}
	}
	return changed
}

// IsSupplierRoutingMetadata identifies server-only routing state. Keep it
// across platform edits and omit it from imports and clones.
func IsSupplierRoutingMetadata(key string) bool {
	switch key {
	case "supplier_proxy_proof", "supplier_key_proof", "supplier_header_proof", "supplier_param_proof", "supplier_org_proof",
		"supplier_launch_at", "supplier_sync_id", "share_alert_at", "supplier_awaiting_start", "supplier_config_version", "supplier_changed_at":
		return true
	}
	return false
}

// Supplier launch timestamps, lease state and opaque version bindings must
// never be imported from a client-supplied other_info.
func StripManagedChannelInfo(info map[string]any) bool {
	changed := ClearSKU429Recovery(info)
	for k := range info {
		if IsSupplierRoutingMetadata(k) {
			delete(info, k)
			changed = true
		}
	}
	return changed
}

func ChannelSyncReady(tx *gorm.DB) (bool, error) {
	var task SystemTask
	res := tx.Select("id", "status").Where("type = ?", SyncTaskType(SyncTopicChannels)).Order("id desc").Limit(1).Find(&task)
	return task.ID == 0 || task.Status == SystemTaskStatusSucceeded, res.Error
}

func HasActiveChannelAutomation(info map[string]any) bool {
	phase, _ := info["automation_state"].(string)
	return phase != ""
}

func ChannelAutomationEnabled() bool {
	return common.GetEnvOrDefaultBool("JACKEY_AUTOMATION_V7_ENABLED", false)
}

// Keep the acknowledgement lookup and manual task history retention in sync.
const supplierSyncReceiptSeconds = 24 * 60 * 60

// A delay propagating a new route must not eat into its ten-minute guard.
func SupplierGuardUntil(tx *gorm.DB, ch *Channel) int64 {
	guards, _ := SupplierGuardWindows(tx, []Channel{*ch})
	return guards[ch.Id]
}

// Read every relevant acknowledgement in a single query for the monitor.
func SupplierGuardWindows(tx *gorm.DB, channels []Channel) (map[int]int64, error) {
	now := common.GetTimestamp()
	guards := make(map[int]int64)
	pending := make(map[int]string)
	var taskIDs []string
	for i := range channels {
		ch := &channels[i]
		info := ch.GetOtherInfo()
		raw, _ := info["supplier_launch_at"].(string)
		launch, _ := strconv.ParseInt(raw, 10, 64)
		if launch <= 0 {
			continue
		}
		guards[ch.Id] = (launch+59)/60*60 + 600
		id, _ := info["supplier_sync_id"].(string)
		if id != "" && tx != nil && now-launch < supplierSyncReceiptSeconds {
			pending[ch.Id] = id
			taskIDs = append(taskIDs, id)
		}
	}
	if len(taskIDs) == 0 {
		return guards, nil
	}
	var acknowledgements []SystemTask
	err := tx.Select("task_id", "updated_at").Where("task_id IN ? AND type = ? AND status = ?", taskIDs, SyncTaskType(SyncTopicChannels), SystemTaskStatusSucceeded).Find(&acknowledgements).Error
	seen := make(map[string]int64)
	for _, ack := range acknowledgements {
		seen[ack.TaskID] = ack.UpdatedAt
	}
	for channel, id := range pending {
		at, ok := seen[id]
		if !ok {
			at = now
		}
		guards[channel] = max(guards[channel], (at+59)/60*60+600)
	}
	return guards, err
}

func AutomationGroup(tx *gorm.DB, group string) *gorm.DB {
	q := tx.Model(&Channel{})
	col := q.Statement.Quote("group")
	cond := "(',' || " + col + " || ',') LIKE ? ESCAPE '!'"
	if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		cond = "CONCAT(',', " + col + ", ',') LIKE ? ESCAPE '!'"
	}
	return q.Where(cond, channelGroupFilterPattern(group))
}
