package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/go-redis/redis/v8"
)

type ownedAttemptCounts struct{ ok, failed int64 }
type ownedAttemptSecond struct {
	at       int64
	channels map[int]ownedAttemptCounts
	overflow bool
}
type ownedAttemptHistory struct {
	mu sync.Mutex
	// Holds both five-minute comparison windows plus notification timer slack.
	ring [720]ownedAttemptSecond
}

var ownedAttempts ownedAttemptHistory

func RecordOwnedRelayAttempt(ctx context.Context, info *relaycommon.RelayInfo, err *types.NewAPIError) {
	if info == nil || info.OwnedAttemptChannelID <= 0 {
		return
	}
	id := info.OwnedAttemptChannelID
	info.OwnedAttemptChannelID = 0
	if info.IsChannelTest {
		return
	}
	outcome := perfmetrics.ClassifyRelayOutcome(ctx, info, err)
	if outcome == perfmetrics.OutcomeIgnored {
		return
	}
	ownedAttempts.record(time.Now().Unix(), id, outcome == perfmetrics.OutcomeSuccess)
}

func (h *ownedAttemptHistory) record(at int64, id int, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	slot := &h.ring[at%int64(len(h.ring))]
	if slot.at != at {
		*slot = ownedAttemptSecond{at: at, channels: make(map[int]ownedAttemptCounts)}
	}
	counts, exists := slot.channels[id]
	// Bound distinct channels per second, independently of the incoming request rate.
	if !exists && len(slot.channels) >= 512 {
		slot.overflow = true
		return
	}
	if ok {
		counts.ok++
	} else {
		counts.failed++
	}
	slot.channels[id] = counts
}
func sumOwnedAttempt(n *model.OwnedWindowCounts, counts ownedAttemptCounts, at, change int64) {
	if at < change {
		n.BeforeOK += counts.ok
		n.BeforeError += counts.failed
	} else {
		n.AfterOK += counts.ok
		n.AfterError += counts.failed
	}
}
func (h *ownedAttemptHistory) window(id int, change int64) (model.OwnedWindowCounts, error) {
	var n model.OwnedWindowCounts
	h.mu.Lock()
	defer h.mu.Unlock()
	for at := change - 300; at < change+300; at++ {
		b := &h.ring[at%int64(len(h.ring))]
		if b.at != at {
			continue
		}
		if b.overflow {
			return n, errors.New("owned attempt telemetry at capacity")
		}
		sumOwnedAttempt(&n, b.channels[id], at, change)
	}
	return n, nil
}

func ownedAttemptKey(id int, minute int64) string {
	return fmt.Sprintf("owned_channel_attempt:v1:%d:%d", id, minute)
}

// Cells are absolute per-process counts. A failed or ambiguous pipeline can be
// replayed without double counting, and each key always receives its TTL.
const setOwnedAttemptCells = `redis.call('HSET', KEYS[1], unpack(ARGV)); redis.call('EXPIRE', KEYS[1], 900); return 1`

func (h *ownedAttemptHistory) flush(ctx context.Context, rdb *redis.Client, node string, from, through int64) error {
	if rdb == nil {
		return errors.New("shared attempt counter unavailable")
	}
	fields := make(map[string][]any)
	for at := max(from, through-719); at <= through; at++ {
		// Keep the critical section local to one second of counters. Network I/O
		// and pipeline assembly are outside the relay-path lock.
		h.mu.Lock()
		b := h.ring[at%720]
		if b.at == at {
			field := node + "/" + strconv.FormatInt(at, 10)
			for id, c := range b.channels {
				key := ownedAttemptKey(id, at/60)
				fields[key] = append(fields[key], field, strconv.FormatInt(c.ok, 10)+"/"+strconv.FormatInt(c.failed, 10))
			}
			if b.overflow {
				key := ownedAttemptKey(0, at/60)
				fields[key] = append(fields[key], field, "overflow")
			}
		}
		h.mu.Unlock()
	}
	if len(fields) == 0 {
		return nil
	}
	_, err := rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for key, args := range fields {
			p.Eval(ctx, setOwnedAttemptCells, []string{key}, args...)
		}
		return nil
	})
	return err
}
func flushOwnedAttempts() {
	period := time.NewTicker(2 * time.Second)
	defer period.Stop()
	next := time.Now().Unix() - 2
	node := common.GetUUID()
	for now := range period.C {
		// Retry at most 15 seconds per tick when a shared cache recovers.
		next = max(next, now.Unix()-719)
		through := min(next+14, now.Unix()-1)
		ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		err := ownedAttempts.flush(ctx, common.RDB, node, next, through)
		cancel()
		if err == nil {
			next = through + 1
		} else if now.Unix()%30 < 2 {
			common.SysLog("owned_channel_shared_attempt_flush_failed")
		}
	}
}

func readSharedOwnedAttemptWindow(ctx context.Context, rdb *redis.Client, id int, change int64) (model.OwnedWindowCounts, error) {
	var n model.OwnedWindowCounts
	if rdb == nil {
		return n, errors.New("shared attempt counter unavailable")
	}
	var cells, overflow []*redis.StringStringMapCmd
	_, err := rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for minute := (change - 300) / 60; minute <= (change+299)/60; minute++ {
			cells = append(cells, p.HGetAll(ctx, ownedAttemptKey(id, minute)))
			overflow = append(overflow, p.HGetAll(ctx, ownedAttemptKey(0, minute)))
		}
		return nil
	})
	if err != nil {
		return n, err
	}
	within := func(field string) (int64, bool) {
		_, value, _ := strings.Cut(field, "/")
		at, err := strconv.ParseInt(value, 10, 64)
		return at, err == nil && at >= change-300 && at < change+300
	}
	for _, cmd := range overflow {
		for field := range cmd.Val() {
			if _, ok := within(field); ok {
				return n, errors.New("shared owned attempt telemetry at capacity")
			}
		}
	}
	for _, cmd := range cells {
		for field, value := range cmd.Val() {
			at, ok := within(field)
			if !ok {
				continue
			}
			success, failed, _ := strings.Cut(value, "/")
			x, xErr := strconv.ParseInt(success, 10, 64)
			y, yErr := strconv.ParseInt(failed, 10, 64)
			if xErr != nil || yErr != nil {
				return n, errors.New("invalid owned attempt cell")
			}
			sumOwnedAttempt(&n, ownedAttemptCounts{x, y}, at, change)
		}
	}
	return n, nil
}
func ownedAttemptWindow(ctx context.Context, id int, change int64) (model.OwnedWindowCounts, error) {
	if common.RedisEnabled {
		counts, err := readSharedOwnedAttemptWindow(ctx, common.RDB, id, change)
		if err == nil || !constant.ErrorLogEnabled {
			return counts, err
		}
	}
	if constant.ErrorLogEnabled && model.LOG_DB != nil {
		return model.OwnedChangeErrorCounts(ctx, id, change)
	}
	return ownedAttempts.window(id, change)
}
