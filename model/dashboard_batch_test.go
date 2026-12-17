package model

import (
	"context"
	"errors"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
	"os"
	"testing"
	"time"
)

func TestDashboardBatchDatabaseMatrix(t *testing.T) {
	for _, name := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(name, func(t *testing.T) {
			var dial gorm.Dialector = sqlite.Open(":memory:")
			if name != "sqlite" {
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if name == "postgres" {
					dsn = os.Getenv("TEST_POSTGRES_DSN")
				}
				if dsn == "" {
					t.Skip("dedicated test database not set")
				}
				if name == "postgres" {
					dial = postgres.Open(dsn)
				} else {
					dial = mysql.Open(dsn)
				}
			}
			db, e := gorm.Open(dial, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "r16_dash_test_"}})
			require.NoError(t, e)
			raw, e := db.DB()
			require.NoError(t, e)
			raw.SetMaxOpenConns(1)
			defer raw.Close()
			old, cache := DB, CacheQuotaData
			DB = db
			CacheQuotaData = make(map[string]*QuotaData)
			defer func() { DB = old; CacheQuotaData = cache }()
			require.NoError(t, db.AutoMigrate(&BatchQuotaReceipt{}, &QuotaData{}))
			defer db.Migrator().DropTable(&QuotaData{}, &BatchQuotaReceipt{})
			dir := t.TempDir()
			t.Setenv("JACKEY_BILLING_RECOVERY_DIR", dir)
			const hook = "test:hold_dashboard"
			entered, release := make(chan struct{}), make(chan struct{})
			var inserts int
			require.NoError(t, db.Callback().Create().Before("gorm:create").Register(hook, func(tx *gorm.DB) {
				if tx.Statement.Table != "r16_dash_test_quota_data" {
					return
				}
				inserts++
				if inserts == 1 {
					close(entered)
					<-release
				}
				if inserts == 2 {
					tx.AddError(errors.New("injected second chunk failure"))
				}
			}))
			for i := range 135 {
				LogQuotaData(QuotaDataLogParams{ChannelID: i, UserID: 7, Quota: 13, TokenUsed: 8, CacheReadTokens: 3})
			}
			done := make(chan error, 1)
			go func() { done <- FlushQuotaDataContext(context.Background()) }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("no insert")
			}
			before := time.Now()
			added := make(chan struct{})
			go func() {
				LogQuotaData(QuotaDataLogParams{ChannelID: 0, UserID: 7, Quota: 1, TokenUsed: 4})
				close(added)
			}()
			select {
			case <-added:
				t.Logf("new request during stalled DB write: %s", time.Since(before))
			case <-time.After(time.Second):
				t.Error("request blocked behind DB")
			}
			close(release)
			require.NoError(t, <-done)
			require.NoError(t, db.Callback().Create().Remove(hook))
			var count int64
			require.NoError(t, db.Model(&QuotaData{}).Count(&count).Error)
			require.Zero(t, count)
			require.NoError(t, FlushQuotaDataContext(t.Context()))
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			var w recoveryWorker
			w.drain(t.Context())
			var result []QuotaData
			require.NoError(t, db.Order("channel_id").Find(&result).Error)
			require.Len(t, result, 135)
			require.Equal(t, 14, result[0].Quota)
			require.Equal(t, 2, result[0].Count)
			require.Equal(t, 12, result[0].TokenUsed)
			for _, r := range result {
				require.EqualValues(t, 3, r.CacheReadTokens)
			}
			require.NoError(t, db.Model(&BatchQuotaReceipt{}).Count(&count).Error)
			require.EqualValues(t, 2, count)
			require.NoError(t, db.Model(&QuotaData{}).Count(&count).Error)
			require.EqualValues(t, 135, count)
		})
	}
}
