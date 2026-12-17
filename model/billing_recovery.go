package model

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/google/uuid"
	"gorm.io/gorm/clause"
)

// One id per record, never per request. WebSocket turns may share a request id.
// Historical rows have NULL ids. ClickHouse has no enforcing unique index.
func writeUsageEvidence(row *Log) error {
	if row.Type != LogTypeConsume && row.Type != LogTypeRefund {
		return LOG_DB.Omit("RecoveryID").Create(row).Error
	}
	if row.RecoveryID == nil {
		id := uuid.NewString()
		row.RecoveryID = &id
	}
	db := LOG_DB
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		db = db.Omit("RecoveryID")
	}
	err := db.Create(row).Error
	if err == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	// A late error may follow a committed INSERT. Never repeat settlement here.
	pending := queueRecovery(ctx, "log", *row.RecoveryID, row)
	if pending != nil {
		recoveryAlert("unsaved", "log-"+*row.RecoveryID)
	} else {
		recoveryAlert("pending", "log-"+*row.RecoveryID)
	}
	return err
}

const recoveryHash = "jackey:billing:pending:v1"

var validRecoveryName = regexp.MustCompile("^(log|batch|dashboard)-[a-zA-Z0-9_-]{1,96}$")

func recoveryAlert(status, name string) {
	common.SysError(common.LogText("billing recovery %s: %s", status, name))
}

func recoveryCipher() (cipher.AEAD, error) {
	if common.CryptoSecret == "" {
		return nil, errors.New("billing recovery encryption key missing")
	}
	key, err := hex.DecodeString(common.GenerateHMAC(recoveryHash))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func queueRecovery(ctx context.Context, kind, id string, value any) error {
	name := kind + "-" + id
	if !validRecoveryName.MatchString(name) {
		return errors.New("invalid recovery identifier")
	}
	data, err := common.Marshal(value)
	if err != nil {
		return err
	}
	aead, err := recoveryCipher()
	if err != nil {
		return err
	}
	payload := aead.Seal(nil, nil, data, []byte(name))
	// Shared Redis is used ONLY on an exceptional write. No separate cloud
	// service or filesystem mount is required. Disk is the final fallback.
	if common.RedisEnabled && common.RDB != nil {
		if err = common.RDB.HSet(ctx, recoveryHash, name, payload).Err(); err == nil {
			return nil
		}
		recoveryAlert("redis_unavailable", name)
	}
	recoveryAlert("local_only", name)
	return saveEvidence(recoveryDir(), name, payload)
}

func recoveryDir() string {
	if dir := os.Getenv("JACKEY_BILLING_RECOVERY_DIR"); dir != "" {
		return dir
	}
	return filepath.Join("data", "billing-recovery")
}

func saveEvidence(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func replayEvidence(ctx context.Context, name string, payload []byte) error {
	if !validRecoveryName.MatchString(name) {
		return errors.New("invalid recovery identifier")
	}
	aead, err := recoveryCipher()
	if err != nil {
		return err
	}
	raw, err := aead.Open(nil, nil, payload, []byte(name))
	if err != nil {
		return err
	}
	kind, id, _ := strings.Cut(name, "-")
	switch kind {
	case "dashboard":
		return replayDashboard(ctx, id, raw)
	case "batch":
		return replayQuotaBatch(ctx, id, raw)
	case "log":
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			return errors.New("manual log reconciliation required")
		}
		var row Log
		if err = common.Unmarshal(raw, &row); err != nil {
			return err
		}
		row.RecoveryID = &id
		row.Id = 0
		return LOG_DB.WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "recovery_id"}}, DoNothing: true}).Create(&row).Error
	}
	return errors.New("unhandled recovery kind")
}

type recoveryWorker struct{ cursor uint64 }

func (w *recoveryWorker) drain(ctx context.Context) {
	dir := recoveryDir()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		recoveryAlert("read_failed", "directory")
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		name := entry.Name()
		if !entry.Type().IsRegular() || !validRecoveryName.MatchString(name) {
			continue
		}
		path := filepath.Join(dir, name)
		raw, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err == nil {
			err = replayEvidence(ctx, name, raw)
		}
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil && !os.IsNotExist(err) {
			recoveryAlert("retry_failed", name)
		}
	}
	if !common.RedisEnabled || common.RDB == nil {
		return
	}
	items, next, err := common.RDB.HScan(ctx, recoveryHash, w.cursor, "*", 64).Result()
	if err != nil {
		recoveryAlert("read_failed", "redis")
		return
	}
	w.cursor = next
	for i := 0; i+1 < len(items) && ctx.Err() == nil; i += 2 {
		name := items[i]
		if !validRecoveryName.MatchString(name) {
			continue
		}
		if replayEvidence(ctx, name, []byte(items[i+1])) != nil || common.RDB.HDel(ctx, recoveryHash, name).Err() != nil {
			recoveryAlert("retry_failed", name)
		}
	}
}

var recoveryLife struct {
	sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func StartConsumeLogRecovery() {
	recoveryLife.Lock()
	defer recoveryLife.Unlock()
	if recoveryLife.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	recoveryLife.cancel = cancel
	recoveryLife.done = done
	go func() {
		defer close(done)
		var w recoveryWorker
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			cycle, end := context.WithTimeout(ctx, 8*time.Second)
			w.drain(cycle)
			end()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func StopConsumeLogRecovery(ctx context.Context) error {
	recoveryLife.Lock()
	defer recoveryLife.Unlock()
	if recoveryLife.cancel == nil {
		return nil
	}
	recoveryLife.cancel()
	select {
	case <-recoveryLife.done:
		recoveryLife.cancel = nil
		return nil
	case <-ctx.Done():
		return fmt.Errorf("billing recovery: %w", ctx.Err())
	}
}
