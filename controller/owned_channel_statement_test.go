package controller

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSupplierStatementDatabaseMatrix(t *testing.T) {
	prevMaster := common.IsMasterNode
	common.IsMasterNode = true
	t.Cleanup(func() { common.IsMasterNode = prevMaster })
	for _, tc := range []struct {
		name string
		env  string
		typ  common.DatabaseType
	}{{"sqlite", "", common.DatabaseTypeSQLite}, {"postgres", "AUDIT_POSTGRES_DSN", common.DatabaseTypePostgreSQL}, {"mysql", "AUDIT_MYSQL_DSN", common.DatabaseTypeMySQL}, {"clickhouse", "AUDIT_CLICKHOUSE_DSN", common.DatabaseTypeClickHouse}} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if tc.env != "" && dsn == "" {
				t.Skip(tc.env + " is not configured")
			}
			logs, isolated := newAuditTestDatabase(t, tc.name, dsn)
			mainDB, _ := newAuditTestDatabase(t, "sqlite", "")
			useLogExportDatabases(t, mainDB, logs, common.DatabaseTypeSQLite, tc.typ)
			if tc.typ == common.DatabaseTypeClickHouse {
				t.Setenv("LOG_SQL_DSN", isolated)
				require.NoError(t, model.InitLogDB())
			} else {
				require.NoError(t, logs.AutoMigrate(&model.Log{}))
			}
			month := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
			first := month.Unix()
			log := model.Log{ChannelId: 8, CreatedAt: first, Type: model.LogTypeConsume, ModelName: "m", PromptTokens: 2, CompletionTokens: 3, Other: `{"cache_tokens":0,"cache_write_tokens":4}`}
			const bulkN = 10003
			bulk := make([]model.Log, bulkN)
			for i := range bulk {
				bulk[i] = log
			}
			if tc.typ == common.DatabaseTypeClickHouse {
				require.NoError(t, model.LOG_DB.Exec("INSERT INTO logs (channel_id,created_at,type,model_name,prompt_tokens,completion_tokens,other) SELECT ?,?,?,?,?,?,? FROM numbers(10003)", int32(log.ChannelId), log.CreatedAt, int32(log.Type), log.ModelName, int64(log.PromptTokens), int64(log.CompletionTokens), log.Other).Error)
			} else {
				require.NoError(t, model.LOG_DB.CreateInBatches(&bulk, 100).Error)
			}
			add := func(change func(*model.Log)) {
				row := log
				change(&row)
				require.NoError(t, model.LOG_DB.Create(&row).Error)
			}
			add(func(r *model.Log) { r.CreatedAt-- })
			add(func(r *model.Log) { r.CreatedAt = month.AddDate(0, 1, 0).Unix() })
			add(func(r *model.Log) { r.ChannelId++ })
			add(func(r *model.Log) { r.Type = model.LogTypeError })
			add(func(r *model.Log) { r.Type = model.LogTypeRefund })
			add(func(r *model.Log) { r.TokenName = "Model test"; r.Content = "Model test" })
			add(func(r *model.Log) {
				r.TokenName = "Model test"
				r.Content = "Model test"
				r.TokenId = 101
				r.UpstreamRequestId = "Exact_ID%"
			})
			add(func(r *model.Log) {
				r.ModelName = "M"
				r.CreatedAt = month.AddDate(0, 1, 0).Unix() - 1
				r.Other = "malformed"
				r.UpstreamRequestId = "exact_ID%"
			})
			add(func(r *model.Log) {
				r.ModelName = "M"
				r.CreatedAt = month.AddDate(0, 1, 0).Unix() - 1
				r.Other = `{"cache_tokens":8,"cache_write_tokens":1}`
			})
			rows, total, capped, err := model.FindOwnedChannelConsumption(t.Context(), 8, first, month.AddDate(0, 1, 0).Unix()-1, "", "Exact_ID%", 0, 20)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, 1, total)
			require.False(t, capped)
			lines, err := readFixtureStatement(t.Context(), 8, month)
			require.NoError(t, err)
			require.Len(t, lines, 2)
			require.Equal(t, "2024-02-01", lines[0].Day)
			require.Equal(t, "m", lines[0].ModelName)
			require.EqualValues(t, bulkN+1, lines[0].Records)
			require.EqualValues(t, (bulkN+1)*2, lines[0].PromptTokens)
			require.EqualValues(t, (bulkN+1)*3, lines[0].CompletionTokens)
			require.NotNil(t, lines[0].CacheReadTokens)
			require.Zero(t, *lines[0].CacheReadTokens)
			require.NotNil(t, lines[0].CacheCreationTokens)
			require.EqualValues(t, (bulkN+1)*4, *lines[0].CacheCreationTokens)
			require.Equal(t, "2024-02-29", lines[1].Day)
			require.Equal(t, "M", lines[1].ModelName)
			require.EqualValues(t, 2, lines[1].Records)
			require.Nil(t, lines[1].CacheReadTokens)
			require.Nil(t, lines[1].CacheCreationTokens)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err = readFixtureStatement(ctx, 8, month)
			require.ErrorIs(t, err, context.Canceled)
			t.Logf("February UTC includes %d + %d consumption records, known zero and unknown counters; excludes other channel, adjacent months, test, refund and error; exact upstream ID is case-sensitive", lines[0].Records, lines[1].Records)
		})
	}
}

func TestPostgresOwnedStatementPlan(t *testing.T) {
	if os.Getenv("TEST_OWNED_LOG_PLAN") != "1" || os.Getenv("TEST_MANAGE_USER_DIALECT") != "postgres" {
		t.Skip("requires local PostgreSQL plan fixture")
	}
	setupManageUserTestDB(t)
	db := model.LOG_DB
	start := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, db.Exec(`INSERT INTO logs (channel_id,type,created_at,model_name,prompt_tokens,completion_tokens,other)
	SELECT CASE WHEN i%3=0 THEN 1 ELSE 2+i%90 END,2,?+i%80000,'model-'||(i%5),1000,50,'{"cache_tokens":0,"cache_write_tokens":2}' FROM generate_series(1,150000) i`, start.Unix()).Error)
	require.NoError(t, db.Exec("VACUUM ANALYZE logs").Error)
	rec := &consumptionPlanRecorder{Interface: logger.Default}
	model.LOG_DB = db.Session(&gorm.Session{Logger: rec})
	defer func() { model.LOG_DB = db }()
	lines, err := readFixtureStatement(t.Context(), 1, start)
	require.NoError(t, err)
	require.Len(t, lines, 5)
	require.Len(t, rec.queries, 58)
	var plan []string
	require.NoError(t, db.Raw("EXPLAIN (ANALYZE, BUFFERS) "+rec.queries[1]).Scan(&plan).Error)
	t.Logf("Actual daily statement SQL over 150,000 fixture entries; selected channel has 50,000 records:\n%s\n%s", rec.queries[1], strings.Join(plan, "\n"))
	// The whole boundary second must appear once even when it contains more
	// than a work unit. Page two begins at the following second.
	require.NoError(t, db.Exec(`INSERT INTO logs (channel_id,type,created_at,model_name,prompt_tokens,completion_tokens,other)
	SELECT 777,2,?+CASE WHEN i<=100008 THEN 0 ELSE 1 END,'same',1,0,'{}'
	FROM generate_series(1,100010) i`, start.Unix()).Error)
	end := start.Unix() + 86400
	one, err := model.ChannelUsageStatementPage(t.Context(), 777, start.Unix(), end, 0)
	require.NoError(t, err)
	require.Len(t, one.Items, 1)
	require.EqualValues(t, 100008, one.Items[0].Records)
	require.Equal(t, start.Unix()+1, one.Next)
	require.Equal(t, end, one.Until)
	two, err := model.ChannelUsageStatementPage(t.Context(), 777, one.Next, one.Until, one.BatchSize)
	require.NoError(t, err)
	require.Zero(t, two.Next)
	require.Len(t, two.Items, 1)
	require.EqualValues(t, 2, two.Items[0].Records)
	t.Log("100,010 records split into continuation pages of 100,008 and 2, with no duplicate or missing rows at the same-second boundary")
}

func readFixtureStatement(ctx context.Context, id int, month time.Time) ([]model.ChannelStatementLine, error) {
	var lines []model.ChannelStatementLine
	until := month.AddDate(0, 1, 0).Unix()
	cursor := month.Unix()
	batch := 0
	for cursor < until {
		page, err := model.ChannelUsageStatementPage(ctx, id, cursor, until, batch)
		if err != nil {
			return nil, err
		}
		lines = append(lines, page.Items...)
		if page.BatchSize == 0 {
			break
		}
		cursor, batch = page.Next, page.BatchSize
	}
	return lines, nil
}
