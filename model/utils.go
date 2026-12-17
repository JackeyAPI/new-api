package model

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/bytedance/gopkg/util/gopool"
	"gorm.io/gorm"
)

const (
	BatchUpdateTypeUserQuota = iota
	BatchUpdateTypeTokenQuota
	BatchUpdateTypeUsedQuota
	BatchUpdateTypeChannelUsedQuota
	BatchUpdateTypeRequestCount
	BatchUpdateTypeCount // if you add a new type, you need to add a new map and a new lock
)

var batchUpdateStores []map[int]int
var batchUpdateLocks []sync.Mutex

func init() {
	for range BatchUpdateTypeCount {
		batchUpdateStores = append(batchUpdateStores, make(map[int]int))
		batchUpdateLocks = append(batchUpdateLocks, sync.Mutex{})
	}
}

// InitBatchUpdater returns a drain callback. Do not cancel a transaction in
// progress just because SIGTERM was received. All regular flushes are bounded.
func InitBatchUpdater() func(context.Context) error {
	stop, done := make(chan struct{}), make(chan struct{})
	gopool.Go(func() {
		defer close(done)
		ticker := time.NewTicker(time.Duration(max(1, common.BatchUpdateInterval)) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				batchUpdate()
			}
		}
	})
	requestStop := sync.OnceFunc(func() { close(stop) })
	return func(ctx context.Context) error {
		requestStop()
		select {
		case <-done:
			return flushQuotaBatches(ctx, true)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func addNewRecord(type_ int, id int, value int) {
	batchUpdateLocks[type_].Lock()
	defer batchUpdateLocks[type_].Unlock()
	old, ok := batchUpdateStores[type_][id]
	if !ok {
		batchUpdateStores[type_][id] = value
		return
	}

	sum := old + value
	if (value > 0 && sum < old) || (value < 0 && sum > old) {
		common.SysError(common.LogText("batch update overflow: type=%d id=%d old=%d value=%d", type_, id, old, value))
		if value > 0 {
			sum = math.MaxInt
		} else {
			sum = math.MinInt
		}
	}
	batchUpdateStores[type_][id] = sum
}

func batchUpdate() {
	if err := flushQuotaBatches(context.Background(), false); err != nil {
		recoveryAlert("flush_failed", "quota")
	}
}

// The DB/queue slow path never holds a store mutex. Keep one immutable
// retry on a double outage and continue coalescing fresh deltas in the maps.
var quotaFlushGate = make(chan struct{}, 1)
var pendingQuotaBatches []*quotaBatch

func flushQuotaBatches(ctx context.Context, final bool) error {
	select {
	case quotaFlushGate <- struct{}{}:
		defer func() { <-quotaFlushGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	work := pendingQuotaBatches
	pendingQuotaBatches = nil
	var failed error
	for _, batch := range work {
		if err := persistQuotaBatch(ctx, batch); err != nil {
			pendingQuotaBatches = append(pendingQuotaBatches, batch)
			failed = errors.Join(failed, err)
		}
	}
	if failed == nil || final {
		if batch := detachQuotaBatch(); batch != nil {
			if err := persistQuotaBatch(ctx, batch); err != nil {
				pendingQuotaBatches = append(pendingQuotaBatches, batch)
				failed = errors.Join(failed, err)
			}
		}
	}
	return failed
}

func persistQuotaBatch(ctx context.Context, b *quotaBatch) error {
	var err error
	for range 2 {
		attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
		err = applyQuotaBatch(DB.WithContext(attempt), b)
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			break
		}
	}

	save, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if saveErr := queueRecovery(save, "batch", b.ID, b); saveErr != nil {
		recoveryAlert("unsaved", "batch-"+b.ID)
		return errors.Join(err, saveErr)
	}
	recoveryAlert("pending", "batch-"+b.ID)
	return nil
}

func RecordExist(err error) (bool, error) {
	if err == nil {
		return true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return false, err
}

func shouldUpdateRedis(fromDB bool, err error) bool {
	return common.RedisEnabled && fromDB && err == nil
}
