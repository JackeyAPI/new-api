package model

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// A failure can happen before SQL runs or after it has committed. Both records
// intentionally share the same client request, as in multi-round conversations.
func TestConsumeLogRecovery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JACKEY_BILLING_RECOVERY_DIR", dir)
	id := common.NewRequestId()
	defer LOG_DB.Where("request_id = ?", id).Delete(&Log{})
	injected := errors.New("injected database failure")
	cb := LOG_DB.Callback().Create()
	const before = "test:consume_before"
	const after = "test:consume_after"
	require.NoError(t, cb.Before("gorm:create").Register(before, func(tx *gorm.DB) {
		if log, ok := tx.Statement.Dest.(*Log); ok && log.Quota == 31 {
			tx.AddError(injected)
		}
	}))
	require.NoError(t, cb.After("gorm:commit_or_rollback_transaction").Register(after, func(tx *gorm.DB) {
		if log, ok := tx.Statement.Dest.(*Log); ok && log.Quota == 52 {
			tx.AddError(injected)
		}
	}))
	var pending []Log
	for _, q := range []int{31, 52} {
		row := Log{RequestId: id, Type: LogTypeConsume, Quota: q, Other: "private-evidence"}
		err := createLog(&row)
		pending = append(pending, row)
		require.ErrorIs(t, err, injected)
	}
	require.NoError(t, cb.Remove(before))
	require.NoError(t, cb.Remove(after))
	var count int64
	require.NoError(t, LOG_DB.Model(&Log{}).Where("request_id = ?", id).Count(&count).Error)
	require.EqualValues(t, 1, count)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	ctx := context.Background()
	for _, entry := range entries {
		data, e := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, e)
		require.NotContains(t, string(data), "private-evidence")
		require.Error(t, replayEvidence(ctx, entry.Name()+"x", data))
		require.NoError(t, replayEvidence(ctx, entry.Name(), data))
	}
	// Simulate process restart before the recovery evidence was acknowledged.
	var worker recoveryWorker
	worker.drain(ctx)
	entries, err = os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
	var logs []Log
	require.NoError(t, LOG_DB.Where("request_id = ?", id).Order("quota").Find(&logs).Error)
	require.Len(t, logs, 2)
	for i, row := range logs {
		require.Equal(t, pending[i].Quota, row.Quota)
		require.Equal(t, pending[i].RecoveryID, row.RecoveryID)
		require.Equal(t, "private-evidence", row.Other)
	}
}

func TestRecoveryRedisReopenAndTamper(t *testing.T) {
	useUserCacheMiniRedis(t)
	dir := t.TempDir()
	t.Setenv("JACKEY_BILLING_RECOVERY_DIR", dir)
	ctx := context.Background()
	id := common.GetUUID()
	defer LOG_DB.Where("recovery_id = ?", id).Delete(&Log{})
	require.NoError(t, queueRecovery(ctx, "log", id, Log{RequestId: common.NewRequestId(), Type: LogTypeConsume, Quota: 8}))
	require.NoError(t, common.RDB.HSet(ctx, recoveryHash, "log-invalid", "tampered").Err())
	StartConsumeLogRecovery()
	defer StopConsumeLogRecovery(ctx)
	require.Eventually(t, func() bool { return common.RDB.HLen(ctx, recoveryHash).Val() == 1 }, 3*time.Second, 10*time.Millisecond)
	require.True(t, common.RDB.HExists(ctx, recoveryHash, "log-invalid").Val())
	var row Log
	require.NoError(t, LOG_DB.Where("recovery_id = ?", id).First(&row).Error)
	require.Equal(t, 8, row.Quota)
}

func TestConsumeLogRecoveryOnSplitDatabase(t *testing.T) {
	for _, tc := range []struct {
		name common.DatabaseType
		env  string
		dial func(string) gorm.Dialector
	}{
		{common.DatabaseTypeMySQL, "TEST_FIXED_MYSQL_LOG_DSN", mysql.Open},
		{common.DatabaseTypePostgreSQL, "TEST_FIXED_POSTGRES_LOG_DSN", postgres.Open},
	} {
		t.Run(string(tc.name), func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skip("isolated split log DB not configured")
			}
			db, err := gorm.Open(tc.dial(dsn), &gorm.Config{})
			require.NoError(t, err)
			sql, err := db.DB()
			require.NoError(t, err)
			defer sql.Close()
			prev, old := LOG_DB, common.LogDatabaseType()
			defer func() { LOG_DB = prev; common.SetDatabaseTypes(common.MainDatabaseType(), old); initCol() }()
			LOG_DB = db
			common.SetDatabaseTypes(common.MainDatabaseType(), tc.name)
			initCol()
			require.NoError(t, db.AutoMigrate(&Log{}))
			TestConsumeLogRecovery(t)
		})
	}
}

func TestRecoveryRedisDownFallsBackToDisk(t *testing.T) {
	server := useUserCacheMiniRedis(t)
	dir := t.TempDir()
	t.Setenv("JACKEY_BILLING_RECOVERY_DIR", dir)
	server.SetError("ERR temporary outage")
	id := common.GetUUID()
	defer LOG_DB.Where("recovery_id = ?", id).Delete(&Log{})
	ctx := context.Background()
	require.NoError(t, queueRecovery(ctx, "log", id, Log{RequestId: common.NewRequestId(), Type: LogTypeConsume, Quota: 8}))
	require.FileExists(t, filepath.Join(dir, "log-"+id))
	server.SetError("")
	var w recoveryWorker
	w.drain(ctx)
	require.NoFileExists(t, filepath.Join(dir, "log-"+id))
	var row Log
	require.NoError(t, LOG_DB.Where("recovery_id = ?", id).First(&row).Error)
	require.Equal(t, 8, row.Quota)
}
