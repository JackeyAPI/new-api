package service

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
)

type ownedChangeNotice struct {
	id                        int
	operation, groups, models string
	at                        int64
}

var ownedNotices = make(chan ownedChangeNotice, 256)
var startOwnedNotices sync.Once

// An unavailable mail/webhook receiver must never prevent an emergency pause.
// Emit the change to the platform log even when the notifier is congested.
func NotifyOwnedRoutingChange(id int, operation, previousGroups, previousModels string) {
	event := ownedChangeNotice{id: id, operation: operation, groups: previousGroups, models: previousModels, at: time.Now().Unix()}
	common.SysLog(fmt.Sprintf("owned_channel_change channel_id=%d operation=%q", id, operation))
	select {
	case ownedNotices <- event:
	default:
		common.SysLog(fmt.Sprintf("owned_channel_notice_queue_full channel_id=%d", id))
	}
}

func StartOwnedChangeNotifications() {
	startOwnedNotices.Do(func() {
		go runOwnedNotifications()
		if common.RedisEnabled {
			go flushOwnedAttempts()
		}
	})
}

func runOwnedNotifications() {
	timer := time.NewTicker(15 * time.Second)
	defer timer.Stop()
	pending := map[int]ownedChangeNotice{}
	for {
		select {
		case e := <-ownedNotices:
			// Keep the earliest baseline during a burst of rotations.
			if _, exists := pending[e.id]; !exists && e.operation != "paused" && e.operation != "auto_disabled" {
				if len(pending) < 4096 {
					pending[e.id] = e
				} else {
					common.SysLog("owned_channel_error_monitor_queue_full")
				}
			}
			reportOwnedChange(e)
		case now := <-timer.C:
			for id, e := range pending {
				if now.Unix() < e.at+305 {
					continue
				}
				delete(pending, id)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				counts, err := ownedAttemptWindow(ctx, id, e.at)
				cancel()
				if err != nil {
					common.SysLog(fmt.Sprintf("owned_channel_error_monitor_unavailable channel_id=%d", id))
					continue
				}
				if ownedErrorsIncreased(counts) {
					sendOwnedNotification(e, i18n.MsgOwnedErrorSpike, fmt.Sprintf("%d/%d → %d/%d", counts.BeforeError, counts.BeforeOK+counts.BeforeError, counts.AfterError, counts.AfterOK+counts.AfterError), true)
				}
			}
		}
	}
}

func ownedErrorsIncreased(n model.OwnedWindowCounts) bool {
	before, after := n.BeforeOK+n.BeforeError, n.AfterOK+n.AfterError
	// Require a material sample. A previously idle channel also alerts when
	// its first traffic shows sustained errors.
	if after < 20 || n.AfterError < 5 {
		return false
	}
	rate := float64(n.AfterError) / float64(after)
	if before < 20 {
		return rate >= 0.25
	}
	return rate >= float64(n.BeforeError)/float64(before)+0.10 && rate >= 0.15
}

func reportOwnedChange(e ownedChangeNotice) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	missing, err := model.MissingOwnedRoutes(ctx, e.groups, e.models)
	cancel()
	if err != nil {
		common.SysLog(fmt.Sprintf("owned_channel_capacity_check_unavailable channel_id=%d", e.id))
	}
	if len(missing) > 0 {
		details := strings.Join(missing[:min(len(missing), 8)], ", ")
		if len(missing) > 8 {
			details += fmt.Sprintf(" (+%d)", len(missing)-8)
		}
		sendOwnedNotification(e, i18n.MsgOwnedCapacityLost, details, true)
		return
	}
	sendOwnedNotification(e, i18n.MsgOwnedChange, e.operation, false)
}

var ownedNoticeActions = map[string]string{
	"paused": i18n.MsgOwnedPaused, "resumed": i18n.MsgOwnedResumed, "keys_replaced": i18n.MsgOwnedKeysReplaced,
	"platform_edit": i18n.MsgOwnedPlatformEdit, "admitted": i18n.MsgOwnedAdmitted, "auto_disabled": i18n.MsgOwnedAutoDisabled,
}

func sendOwnedNotification(e ownedChangeNotice, message, details string, critical bool) {
	level := "info"
	if critical {
		level = "critical"
	}
	common.SysLog(fmt.Sprintf("owned_channel_alert level=%s channel_id=%d event=%s details=%q", level, e.id, message, details))
	NotifyChannelWatchers(fmt.Sprintf("owned_%d_%s_%s", e.id, level, message), func(lang string) (string, string) {
		localized := details
		if message == i18n.MsgOwnedChange {
			localized = i18n.Translate(lang, ownedNoticeActions[e.operation])
		}
		params := map[string]any{"ID": e.id, "Details": localized}
		return i18n.Translate(lang, message, params), i18n.Translate(lang, i18n.MsgOwnedNoticeDetail, params)
	})
}
