package model

import (
	"context"
	"gorm.io/gorm/clause"
	"path/filepath"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestChannelStatementDedicatedReader(t *testing.T) {
	previousPath, previousReader, previousLogs := common.SQLitePath, statementReader, LOG_DB
	previousDialect := common.LogDatabaseType()
	t.Cleanup(func() {
		if statementReader != nil && statementReader != previousReader {
			_ = closeDB(statementReader)
		}
		common.SQLitePath, statementReader, LOG_DB = previousPath, previousReader, previousLogs
		common.SetLogDatabaseType(previousDialect)
	})
	common.SQLitePath = filepath.Join(t.TempDir(), "replica.db")
	common.SetLogDatabaseType(common.DatabaseTypeSQLite)
	t.Setenv("LOG_SQL_READ_DSN", "local")
	// A separate writer with no logs table detects any fallback or accidental
	// migration of the reporting replica.
	var err error
	LOG_DB, err = gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "writer.db")), &gorm.Config{})
	require.NoError(t, err)
	writer := LOG_DB
	t.Cleanup(func() { _ = closeDB(writer) })
	require.NoError(t, initStatementReader())
	require.False(t, statementReader.Migrator().HasTable(&Log{}))
	require.NoError(t, statementReader.AutoMigrate(&Log{}))
	start := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC).Unix()
	require.NoError(t, statementReader.Create(&Log{ChannelId: 33, CreatedAt: start, Type: LogTypeConsume, ModelName: "replica-only"}).Error)
	page, err := ChannelUsageStatementPage(t.Context(), 33, start, start+86400, 0)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "replica-only", page.Items[0].ModelName)
	require.False(t, writer.Migrator().HasTable(&Log{}))
	pool, err := statementReader.DB()
	require.NoError(t, err)
	require.Equal(t, 1, pool.Stats().MaxOpenConnections)
	// Inject a reader deadline for the initial work size. The browser can
	// resume from exactly the same second, without re-querying older pages.
	forceTimeout := false
	require.NoError(t, statementReader.Callback().Row().Before("gorm:row").Register("test:slow-statement", func(tx *gorm.DB) {
		limit, ok := tx.Statement.Clauses["LIMIT"].Expression.(clause.Limit)
		if ok && (forceTimeout || limit.Offset == maxStatementBatch) {
			tx.AddError(context.DeadlineExceeded)
		}
	}))
	small, err := ChannelUsageStatementPage(t.Context(), 33, start, start+86400, 0)
	require.NoError(t, err)
	require.Empty(t, small.Items)
	require.Equal(t, start, small.Next)
	require.Equal(t, maxStatementBatch/10, small.BatchSize)
	resumed, err := ChannelUsageStatementPage(t.Context(), 33, small.Next, small.Until, small.BatchSize)
	require.NoError(t, err)
	require.Len(t, resumed.Items, 1)
	require.Zero(t, resumed.BatchSize)
	forceTimeout = true
	_, err = ChannelUsageStatementPage(t.Context(), 33, start, start+86400, minStatementBatch)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	t.Log("slow report page resumes at the same UTC second with a 10x smaller batch; failed minimum-size reads return an error without totals")

}
