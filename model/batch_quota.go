package model

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
)

// BatchQuotaReceipt is committed in the same transaction as every delta.
// An acknowledgement lost after COMMIT must not replay the relative updates.
// Receipts stay valid for as long as an outstanding recovery job can resurface.
type BatchQuotaReceipt struct {
	BatchID   string `gorm:"primaryKey;size:32"`
	CreatedAt int64
}

// Immutable after detaching the stores. No raw token, key or customer content.
type quotaBatch struct {
	ID     string        `json:"id"`
	At     int64         `json:"at"`
	Stores []map[int]int `json:"stores"`
}

func detachQuotaBatch() *quotaBatch {
	var b *quotaBatch
	for i := range BatchUpdateTypeCount {
		batchUpdateLocks[i].Lock()
		if len(batchUpdateStores[i]) > 0 {
			if b == nil {
				b = &quotaBatch{ID: common.GetUUID(), At: common.GetTimestamp(), Stores: make([]map[int]int, BatchUpdateTypeCount)}
			}
			b.Stores[i] = batchUpdateStores[i]
			batchUpdateStores[i] = make(map[int]int)
		}
		batchUpdateLocks[i].Unlock()
	}
	return b
}

func replayQuotaBatch(ctx context.Context, id string, data []byte) error {
	var b quotaBatch
	if err := common.Unmarshal(data, &b); err != nil {
		return err
	}
	if b.ID != id || len(id) != 32 || b.At <= 0 || len(b.Stores) != BatchUpdateTypeCount {
		return errors.New("invalid quota recovery batch")
	}
	return applyQuotaBatch(DB.WithContext(ctx), &b)
}

func applyQuotaBatch(db *gorm.DB, b *quotaBatch) error {
	stores := b.Stores
	users := make(map[int]struct{})
	for _, i := range []int{BatchUpdateTypeUserQuota, BatchUpdateTypeUsedQuota, BatchUpdateTypeRequestCount} {
		for id := range stores[i] {
			users[id] = struct{}{}
		}
	}
	// Every writer locks the tables in the same order, and rows by ascending ID.
	userIDs := slices.Sorted(maps.Keys(users))
	tokenIDs := slices.Sorted(maps.Keys(stores[BatchUpdateTypeTokenQuota]))
	channelIDs := slices.Sorted(maps.Keys(stores[BatchUpdateTypeChannelUsedQuota]))
	return withBatchReceipt(db, b.ID, b.At, func(tx *gorm.DB) error {
		for _, id := range userIDs {
			if err := updateUserQuotaUsedQuotaAndRequestCount(tx, id, stores[BatchUpdateTypeUserQuota][id], stores[BatchUpdateTypeUsedQuota][id], stores[BatchUpdateTypeRequestCount][id]); err != nil {
				return err
			}
		}
		for _, id := range tokenIDs {
			if err := increaseTokenQuotaTx(tx, id, stores[BatchUpdateTypeTokenQuota][id], b.At); err != nil {
				return err
			}
		}
		for _, id := range channelIDs {
			value := stores[BatchUpdateTypeChannelUsedQuota][id]
			if err := tx.Model(&Channel{}).Where("id = ?", id).Update("used_quota", gorm.Expr("used_quota + ?", value)).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func withBatchReceipt(db *gorm.DB, id string, at int64, apply func(*gorm.DB) error) error {
	var receiptFailed bool
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&BatchQuotaReceipt{BatchID: id, CreatedAt: at}).Error; err != nil {
			receiptFailed = true
			return err
		}
		return apply(tx)
	})
	if receiptFailed {
		// Check after rollback. PostgreSQL aborts the transaction on a duplicate,
		// and MySQL ON DUPLICATE KEY row counts depend on CLIENT_FOUND_ROWS.
		var receipt BatchQuotaReceipt
		if db.Where("batch_id = ?", id).Take(&receipt).Error == nil && receipt.CreatedAt == at {
			return nil
		}
	}
	return err
}
