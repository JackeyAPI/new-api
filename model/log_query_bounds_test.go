package model

import (
	"context"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestR16LogBounds(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	defer pool.Close()
	saved := LOG_DB
	LOG_DB = db
	defer func() { LOG_DB = saved }()
	require.NoError(t, db.AutoMigrate(&Log{}))
	const last = 1503
	rows := make([]Log, logSearchCountLimit+2)
	for i := range rows {
		rows[i] = Log{UserId: 42, CreatedAt: 99, ChannelId: 7, Type: LogTypeConsume, Quota: 1}
	}
	rows[0].UserId = 8
	rows[len(rows)-1].ChannelId = last
	rows[len(rows)-1].CreatedAt = 100
	require.NoError(t, db.CreateInBatches(rows, 32).Error)
	ctx := context.Background()
	result, count, err := GetUserLogsContext(ctx, 42, LogFilter{}, 0, 3)
	require.NoError(t, err)
	require.Len(t, result, 3)
	require.EqualValues(t, logSearchCountLimit, count)
	ids := make([]int, last)
	for i := range ids {
		ids[i] = i + 1
	}
	var n int64
	require.NoError(t, filterLogChannels(db.Model(&Log{}).Where("user_id = ?", 42), ids).Count(&n).Error)
	require.EqualValues(t, len(rows)-1, n)
	require.NoError(t, filterLogChannels(db.Model(&Log{}), nil).Count(&n).Error)
	require.Zero(t, n)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, _, err = GetAllLogsContext(cancelled, LogFilter{}, 0, 10)
	require.Error(t, err)
	_, err = LogFilter{}.UsageStatsContext(cancelled)
	require.Error(t, err)
	_, err = DeleteOldLogBatch(cancelled, 100, 11)
	require.ErrorIs(t, err, context.Canceled)
	n, err = DeleteOldLogBatch(ctx, 100, 11)
	require.NoError(t, err)
	require.EqualValues(t, 11, n)
	require.NoError(t, db.Model(&Log{}).Where("created_at = ?", 100).Count(&n).Error)
	require.EqualValues(t, 1, n)
}
