package middleware

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// Callers must be able to distinguish local admission failures from an
// upstream HTTP 429 without parsing a translated error message.
var (
	ErrOwnedProbeBudgetUnavailable = common.NewMessage("Connectivity test budget unavailable; retry shortly")
	ErrOwnedProbeBudgetExhausted   = common.NewMessage("Connectivity test request limit reached; use a smaller batch or retry in one minute")
)

const ownedProbeBudgetScript = `
local cost = tonumber(ARGV[1])
local owner = tonumber(redis.call('GET', KEYS[1]) or '0')
local total = tonumber(redis.call('GET', KEYS[2]) or '0')
if owner + cost > tonumber(ARGV[2]) or total + cost > tonumber(ARGV[3]) then return 0 end
for _, key in ipairs(KEYS) do
 if redis.call('INCRBY', key, cost) == cost then redis.call('EXPIRE', key, 60) end
end
return 1
`

// Reservations for both budgets are indivisible. Count all scheduled calls up front
// so a failed batch cannot retry indefinitely at the expense of other suppliers.
func ReserveOwnedProbeRequests(ctx context.Context, ownerID, count int) error {
	if ownerID <= 0 {
		return common.NewMessage("Invalid parameters")
	}
	return reserveProbeRequests(ctx, ownerID, count)
}

// The reserved ID 0 is shared only by platform-owned recovery probes.
func ReserveRecoveryProbeRequests(ctx context.Context, count int) error {
	return reserveProbeRequests(ctx, 0, count)
}

func reserveProbeRequests(ctx context.Context, ownerID, count int) error {
	ownerLimit := max(1, common.GetEnvOrDefault("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", 600))
	totalLimit := max(1, common.GetEnvOrDefault("OWNED_CHANNEL_PROBE_REQUESTS_PER_MINUTE", 1800))
	if count <= 0 {
		return common.NewMessage("Invalid parameters")
	}
	var allowed bool
	if common.RedisEnabled {
		if common.RDB == nil {
			return ErrOwnedProbeBudgetUnavailable
		}
		const prefix = redisRateLimitNamespace + ":{owned-channel-probes}:"
		keys := []string{prefix + strconv.Itoa(ownerID), prefix + "total"}
		value, err := common.RDB.Eval(ctx, ownedProbeBudgetScript, keys, count, ownerLimit, totalLimit).Int()
		if err != nil {
			return ErrOwnedProbeBudgetUnavailable
		}
		allowed = value == 1
	} else {
		allowed = localOwnedProbeWindow.take(time.Now().Unix()/60, ownerID, count, ownerLimit, totalLimit)
	}
	if !allowed {
		return ErrOwnedProbeBudgetExhausted
	}
	return nil
}

type ownedProbeWindow struct {
	mu     sync.Mutex
	minute int64
	total  int
	owners map[int]int
}

var localOwnedProbeWindow ownedProbeWindow

func (w *ownedProbeWindow) take(minute int64, ownerID, count, ownerLimit, totalLimit int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.minute != minute || w.owners == nil {
		w.minute = minute
		w.total = 0
		w.owners = make(map[int]int)
	}
	if count > ownerLimit-w.owners[ownerID] || count > totalLimit-w.total {
		return false
	}
	w.owners[ownerID] += count
	w.total += count
	return true
}
