package controller

import (
	"errors"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
)

func (r *automationRow) expireProbes(now int64) {
	last := r.lastProbeAt
	if last == 0 {
		// Legacy snapshots encoded a success in the due time.
		last = r.NextProbeAt
		if r.Probes == 1 {
			last -= 60
		}
	}
	if r.Phase == "isolated" && r.Probes > 0 && now-last >= 900 {
		r.Probes = 0
	}
}

func (r automationRow) canProbe(now int64) bool {
	return r.Probeable && r.Status == common.ChannelStatusManuallyDisabled && r.Phase == "isolated" && r.Baseline > 0 && r.NextProbeAt > 0 && r.NextProbeAt <= now && r.Probes < 2
}

func (r *automationRow) isolate(now int64, repeat bool) {
	if repeat {
		r.CooldownStep = min(r.CooldownStep+1, 4)
	}
	delays := [5]int64{600, 1200, 2400, 4800, 7200}
	r.NextProbeAt = now + delays[max(0, min(r.CooldownStep, 4))]
	r.Status = common.ChannelStatusManuallyDisabled
	r.Phase = "isolated"
	r.Reason = "rate_limit"
	r.Probes = 0
	r.PreviousWeight = 0
	if r.Baseline <= 0 || !r.Probeable {
		r.Phase = "manual"
		r.Reason = "missing_baseline"
		if !r.Probeable {
			r.Reason = "unprobeable"
		}
		r.NextProbeAt = 0
	}
}

func (r *automationRow) probe(now int64, info map[string]any, err error) {
	switch {
	case err == nil:
		r.Probes++
		if r.Reason == "probe_deferred" {
			r.Reason = ""
		}
		r.lastProbeAt = now
		r.NextProbeAt = now
		if r.Probes < 2 {
			r.NextProbeAt += 60
		}
	case localProbeDeferral(err) != "":
		// Deferring a probe must neither spend a transient attempt nor
		// refresh the 15-minute validity of an earlier successful probe.
		if r.Probes == 1 && r.lastProbeAt == 0 {
			r.lastProbeAt = r.NextProbeAt - 60
		}
		r.NextProbeAt = now + 60
		r.Reason = "probe_deferred"
	case errors.Is(err, errSupplierProbeLimited):
		r.isolate(now, true)
		delete(info, "automation_transient")
	case errors.Is(err, errSupplierProbeHard):
		r.Phase = "manual"
		r.Reason = "credential_or_deployment"
		r.NextProbeAt = 0
		r.Probes = 0
	default:
		r.Probes = 0
		r.Reason = "probe_failed"
		if info["automation_transient"] == "1" {
			r.Phase = "manual"
			r.NextProbeAt = 0
		} else {
			info["automation_transient"] = "1"
			r.NextProbeAt = now + 300
		}
	}
}

// A count of minute buckets alone cannot prove that they all follow the last write.
func (q automationRequest) fullRecoveryWindow(r automationRow) bool {
	return q.Minutes >= 5 && q.Minutes <= 30 && q.End-max(r.ChangedAt, r.Approved) >= int64(q.Minutes)*60
}

func (q automationRequest) healthyForRecovery(r automationRow) bool {
	if q.Hard || q.Requests < 35 || q.Minutes < 1 || q.Minutes > 30 ||
		100*q.Limited >= 2*q.Requests || 100*q.Failed > 3*q.Requests {
		return false
	}
	if r.Phase == "trial" {
		if r.ExtendedTrial {
			// Accept only a cumulative window from this trial's actual start.
			return (q.End-r.ChangedAt)/60 == int64(q.Minutes)
		}
		return q.Minutes >= 10 && q.Requests >= 70 && q.End-r.ChangedAt >= 600
	}
	return (r.Phase == "reduced" || r.Phase == "recovering") && q.fullRecoveryWindow(r)
}

// Require the routing table to match the channel snapshots instead of silently
// repairing or trusting a stale weight as available capacity.
func verifyAutomationAbilities(tx *gorm.DB, want map[int]automationRow) error {
	ids := make([]int, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	var abilities []model.Ability
	if err := tx.Where("channel_id IN ? AND model = ?", ids, skuRecoveryModel).Find(&abilities).Error; err != nil {
		return err
	}
	matched := 0
	for _, a := range abilities {
		if a.Group != skuRecoveryGroup {
			continue
		}
		row, ok := want[a.ChannelId]
		if !ok || a.Enabled != (row.Status == common.ChannelStatusEnabled) || int(a.Weight) != row.Weight ||
			(a.Priority == nil && row.Priority != 0) || (a.Priority != nil && *a.Priority != row.Priority) {
			return errSKURecoveryConflict
		}
		matched++
	}
	if matched != len(want) {
		return errSKURecoveryConflict
	}
	return nil
}

// Recompute pool budgets from locked rows and the committed transfer ledger.
// The monitor supplies evidence, never a global override or an arbitrary status.
func (q automationRequest) checkPool(tx *gorm.DB, r automationRow, rows []automationRow, now int64, regular bool, amount int) error {
	var h, trial int
	var liveWeight int64
	ids := make(map[int]automationRow)
	for _, peer := range rows {
		if peer.Priority != r.Priority || peer.ID == r.ID || peer.Status != common.ChannelStatusEnabled {
			continue
		}
		liveWeight += int64(peer.Weight)
		if peer.Phase == "trial" {
			trial += peer.Weight
		}
		independent := peer.QuotaPool != r.QuotaPool && peer.KeyPool != r.KeyPool
		if regular && (!peer.Eligible || !independent) {
			return errSKURecoveryConflict
		}
		if !slices.Contains(q.HealthyIDs, peer.ID) || !peer.Eligible || !independent || (peer.Phase != "" && peer.Phase != "reduced") {
			continue
		}
		if (regular || q.Action == "trial") && peer.GuardUntil >= q.End {
			continue
		}
		if q.HealthyVersions[peer.ID] != peer.Version {
			return errSKURecoveryConflict
		}
		ids[peer.ID] = peer
		h += peer.Weight
	}
	if amount > 0 || q.Action == "trial" {
		if h == 0 || len(ids) != len(q.HealthyIDs) {
			return errSKURecoveryConflict
		}
		if err := verifyAutomationAbilities(tx, ids); err != nil {
			return err
		}
	}
	if q.Action == "trial" && (q.Target > h/99 || trial+q.Target > h/49) {
		return errSKURecoveryConflict
	}
	if q.Action == "trial" && q.TrialDraws5m > 0 {
		// Confirm 15 min < 35 <= 30 min from the observed weighted draws
		// and the locked pool. A subsequent rise cannot opt into this mode.
		forecast := 3 * q.TrialDraws5m * int64(q.Target)
		threshold := 35 * (liveWeight + int64(q.Target))
		if r.Retry || 2*forecast < threshold || forecast >= threshold {
			return errSKURecoveryConflict
		}
	}
	if regular {
		var prior []model.AutomationTransfer
		if err := tx.Where("priority = ? AND at > ?", r.Priority, now-300).Find(&prior).Error; err != nil {
			return err
		}
		spent := 0
		for _, p := range prior {
			if p.Regular && (p.WindowEnd >= q.End || now-p.At < 60) {
				return errSKURecoveryConflict
			}
			spent += p.Amount
		}
		if amount+spent > h/5 {
			return errSKURecoveryConflict
		}
	}
	receipt := model.AutomationTransfer{OperationID: q.OperationID, ChannelID: r.ID, Priority: r.Priority, At: now, WindowEnd: q.End, Regular: regular, Amount: amount}
	if err := tx.Create(&receipt).Error; err != nil {
		return errSKURecoveryConflict
	}
	return tx.Where("at <= ?", now-86400).Delete(&model.AutomationTransfer{}).Error
}

func (q automationRequest) transition(tx *gorm.DB, ch *model.Channel, r automationRow, rows []automationRow, now int64, probeErr error) error {
	r.expireProbes(now)
	info := ch.GetOtherInfo()
	if info == nil {
		return errSKURecoveryConflict
	}
	guard := r.Approved > 0 && q.End > r.Approved && q.End <= r.GuardUntil
	guardAlarm := guard && q.Minutes == 1 && q.Requests >= 15 && 5*q.Failed >= q.Requests
	fast := q.Minutes == 1 && q.Requests >= 20 && 2*q.Limited >= q.Requests
	trial := r.Phase == "trial"
	regular := false
	active := r.Status == common.ChannelStatusEnabled
	if !active && q.Action != "trial" && q.Action != "probe" {
		return errSKURecoveryConflict
	}
	if q.Hard && q.Action != "pause" && q.Action != "manual" {
		return errSKURecoveryConflict
	}
	if r.Phase == "braked" && q.Action != "pause" {
		return errSKURecoveryConflict
	}
	if r.Phase == "manual" || r.Phase == "paused" {
		return errSKURecoveryConflict
	}
	if r.Phase == "" {
		// Zero means there were no two healthy windows. Still allow a
		// withdrawal, but never infer a recovery ceiling from a new weight.
		if q.Baseline != 0 && q.Baseline != r.Weight {
			return errSKURecoveryConflict
		}
		r.Baseline = q.Baseline
	}
	switch q.Action {
	case "brake":
		if !guardAlarm || q.Target != min(10, r.Cap) || r.Weight <= 10 || trial {
			return errSKURecoveryConflict
		}
		r.Phase = "braked"
		r.Reason = "technical"
		if q.Limited*5 >= q.Requests {
			r.Reason = "rate_limit"
		}
		r.Weight = q.Target
		r.Baseline = 0
	case "pause", "manual":
		if q.Target != 0 || !(q.Hard || trial && q.Action == "manual" || guardAlarm && (r.Weight <= 10 || r.Phase == "braked")) {
			return errSKURecoveryConflict
		}
		r.Status = common.ChannelStatusManuallyDisabled
		r.Phase = "manual"
		r.Reason = "review"
		if q.Hard {
			r.Reason = "credential_or_deployment"
		} else if guardAlarm {
			r.Reason = "technical"
		}
		r.NextProbeAt = 0
	case "reduce":
		if trial || guard || q.Target <= 0 || q.Target >= r.Weight ||
			!fast && (q.Requests < 35 || q.Minutes < 5 || q.Limited*100 < 2*q.Requests) {
			return errSKURecoveryConflict
		}
		if q.Action == "reduce" {
			percent := 80
			switch {
			case 100*q.Limited >= 20*q.Requests:
				percent = 20
			case 100*q.Limited >= 10*q.Requests:
				percent = 50
			case 100*q.Limited >= 5*q.Requests:
				percent = 70
			}
			if !fast && q.Limited*10 < q.Requests && q.Target < max(1, r.Weight*percent/100) {
				return errSKURecoveryConflict
			}
		}
		regular = true
		r.Weight = q.Target
		r.Phase = "reduced"
		r.PreviousWeight = 0
		r.Reason = "rate_limit"
		if r.Baseline == 0 {
			r.Reason = "missing_baseline"
		}
	case "isolate":
		if guard || q.Target != 0 || !fast && !(trial && q.Requests >= 35 && q.Limited*20 >= q.Requests ||
			!trial && q.Minutes >= 5 && (q.Requests >= 35 && q.Limited*10 >= q.Requests || q.Requests >= 10 && q.Limited*2 >= q.Requests)) {
			return errSKURecoveryConflict
		}
		regular = !trial
		repeat := trial || r.Phase == "recovering" || q.HealthySeconds < 3600 && automationNumber(info, "automation_last_isolation") > 0
		if !repeat {
			r.CooldownStep = 0
		}
		r.isolate(now, repeat)
		info["automation_last_isolation"] = strconv.FormatInt(now, 10)
		delete(info, "automation_transient")
	case "retry_pause":
		if !trial || r.Retry || q.Target != 0 || q.Minutes < 15 ||
			r.ExtendedTrial && (q.Minutes != 30 || q.Requests >= 35 || (q.End-r.ChangedAt)/60 != 30) {
			return errSKURecoveryConflict
		}
		r.Phase = "isolated"
		r.Status = common.ChannelStatusManuallyDisabled
		r.NextProbeAt = now + 1800
		r.Probes = 0
		r.Retry = true
		r.Reason = "insufficient_samples"
		if !r.Probeable {
			r.Phase = "manual"
			r.Reason = "unprobeable"
			r.NextProbeAt = 0
		}
	case "probe":
		if !r.canProbe(now) || q.Target != 0 {
			return errSKURecoveryConflict
		}
		r.probe(now, info, probeErr)
	case "trial":
		if !r.Probeable || r.Status != common.ChannelStatusManuallyDisabled || r.Phase != "isolated" || r.Probes != 2 || r.NextProbeAt > now ||
			q.Target < 1 || q.Target > min(r.Baseline, r.Cap) || !r.CanStop {
			return errSKURecoveryConflict
		}
		r.Phase = "trial"
		r.Status = common.ChannelStatusEnabled
		r.Weight = q.Target
		r.NextProbeAt = 0
		r.Probes = 0
		r.Reason = "review"
	case "rollback":
		if r.Phase != "recovering" || q.Target <= 0 || q.Target != r.PreviousWeight || q.Target >= r.Weight ||
			!q.fullRecoveryWindow(r) || q.Requests < 35 || 20*q.Failed < q.Requests {
			return errSKURecoveryConflict
		}
		regular = true
		r.Weight = q.Target
		r.Phase = "reduced"
		r.PreviousWeight = 0
		r.Reason = "technical"
	case "rise", "finish":
		if guard || !q.healthyForRecovery(r) {
			return errSKURecoveryConflict
		}
		goal := min(r.Cap, r.Baseline)
		if q.Action == "finish" {
			if r.Weight != goal || q.Target != r.Weight {
				return errSKURecoveryConflict
			}
			last := automationNumber(info, "automation_last_isolation")
			model.CancelChannelAutomation(info)
			if last > 0 {
				info["automation_last_isolation"] = strconv.FormatInt(last, 10)
				info["automation_step"] = strconv.Itoa(r.CooldownStep)
			}
			r.Phase = ""
			r.Reason = ""
		} else {
			if q.Target <= r.Weight || q.Target != min(goal, (3*r.Weight+1)/2) {
				return errSKURecoveryConflict
			}
			r.Phase = "recovering"
			r.Reason = "healthy"
			r.PreviousWeight = r.Weight
			r.Weight = q.Target
		}
	default:
		return errSKURecoveryConflict
	}
	amount := 0
	if active {
		amount = max(0, ch.GetWeight()-r.Weight)
		if r.Status != common.ChannelStatusEnabled {
			if !r.CanStop {
				return errSKURecoveryConflict
			}
			amount = ch.GetWeight()
		}
	}
	if err := q.checkPool(tx, r, rows, now, regular, amount); err != nil {
		return err
	}
	if r.Status != ch.Status {
		info["status_time"] = now
		info["status_reason"] = "SKU-5648 automation: " + r.Reason
	}
	ch.Status = r.Status
	ch.Weight = common.GetPointer(uint(r.Weight))
	if q.Action == "trial" && q.TrialDraws5m > 0 {
		info["automation_extended_trial"] = "1"
	} else {
		delete(info, "automation_extended_trial")
	}
	if r.Phase != "" {
		info["automation_state"] = r.Phase
		info["automation_reason"] = r.Reason
		info["automation_binding"] = r.CredentialVersion
		for key, value := range map[string]int{"weight": r.Weight, "status": r.Status, "step": r.CooldownStep, "probes": r.Probes, "baseline": r.Baseline, "previous": r.PreviousWeight} {
			info["automation_"+key] = strconv.Itoa(value)
		}
		info["cooldown_until"] = strconv.FormatInt(r.NextProbeAt, 10)
		if r.Probes > 0 && r.lastProbeAt > 0 {
			info["automation_probe_success_at"] = strconv.FormatInt(r.lastProbeAt, 10)
		} else {
			delete(info, "automation_probe_success_at")
		}
		if r.Retry {
			info["automation_retry"] = "1"
		}
	}
	info["automation_operation"] = q.OperationID
	info["automation_changed"] = strconv.FormatInt(now, 10)
	ch.SetOtherInfo(info)
	return nil
}
