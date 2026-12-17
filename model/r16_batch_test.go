package model

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestBatchQuotaFailureNotLostOrDuplicated(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	user := createReserveTestUser(t, 100)
	token := createReserveTestToken(t, 100)
	injected := false
	const hook = "test:fail_quota_write"
	require.NoError(t, DB.Callback().Update().Before("gorm:update").Register(hook, func(tx *gorm.DB) {
		if tx.Statement.Table == "users" && !injected {
			injected = true
			tx.AddError(errors.New("injected user write failure"))
		}
	}))
	t.Cleanup(func() { require.NoError(t, DB.Callback().Update().Remove(hook)) })
	addNewRecord(BatchUpdateTypeUserQuota, user.Id, -7)
	addNewRecord(BatchUpdateTypeTokenQuota, token.Id, -7)
	batchUpdate()
	batchUpdate()
	require.True(t, injected)
	require.Equal(t, 93, getUserQuotaFromDB(t, user.Id))
	require.Equal(t, 93, getTokenFromDB(t, token.Id).RemainQuota)
}

func TestFixAbilityRollbackOnFailure(t *testing.T) {
	truncateTables(t)
	channel := Channel{Name: "repair", Models: "new", Group: "default", Status: common.ChannelStatusEnabled}
	require.NoError(t, DB.Create(&channel).Error)
	require.NoError(t, DB.Create(&Ability{ChannelId: channel.Id, Group: "default", Model: "old", Enabled: true}).Error)
	const hook = "test:fail_ability_write"
	require.NoError(t, DB.Callback().Create().Before("gorm:create").Register(hook, func(tx *gorm.DB) {
		if tx.Statement.Table == "abilities" {
			tx.AddError(errors.New("injected repair failure"))
		}
	}))
	t.Cleanup(func() { require.NoError(t, DB.Callback().Create().Remove(hook)) })
	_, _, err := FixAbility()
	var old []Ability
	require.NoError(t, DB.Where("channel_id = ?", channel.Id).Find(&old).Error)
	require.Len(t, old, 1)
	require.Equal(t, "old", old[0].Model)
	require.Error(t, err)
}

// Commit to the real DB first. Only the acknowledgement is lost.
type lostQuotaACK struct{ *sql.DB }
type lostQuotaTx struct{ *sql.Tx }

var errLostQuotaACK = errors.New("injected lost quota ACK")

func (d lostQuotaACK) BeginTx(ctx context.Context, opt *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := d.DB.BeginTx(ctx, opt)
	if err != nil {
		return nil, err
	}
	return &lostQuotaTx{tx}, nil
}
func (t lostQuotaTx) Commit() error {
	if err := t.Tx.Commit(); err != nil {
		return err
	}
	return errLostQuotaACK
}

func TestBatchQuotaReceiptDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(":memory:")
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "receipt_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			oldDB, oldType, oldCache := DB, common.MainDatabaseType(), common.MemoryCacheEnabled
			DB, common.MemoryCacheEnabled = db, false
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			initCol()
			tables := []any{&User{}, &Token{}, &Channel{}, &Ability{}, &SystemTask{}, &BatchQuotaReceipt{}}
			t.Cleanup(func() {
				DB, common.MemoryCacheEnabled = oldDB, oldCache
				common.SetMainDatabaseType(oldType)
				initCol()
				defer sqlDB.Close()
				require.NoError(t, db.Migrator().DropTable(tables...))
			})
			versionQuery := "select version()"
			if dialect == "sqlite" {
				versionQuery = "select sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database version %s", version)
			require.NoError(t, db.AutoMigrate(tables[:len(tables)-1]...))
			user := createReserveTestUser(t, 100)
			token := createReserveTestToken(t, 100)
			channel := Channel{Name: "r16-receipt", Models: "test", Group: "default", Status: common.ChannelStatusEnabled}
			require.NoError(t, db.Create(&channel).Error)
			for range 2 {
				require.NoError(t, db.AutoMigrate(&BatchQuotaReceipt{}))
			}
			resetBatchUpdateTestState(t)
			addNewRecord(BatchUpdateTypeUserQuota, user.Id, -7)
			addNewRecord(BatchUpdateTypeTokenQuota, token.Id, -7)
			addNewRecord(BatchUpdateTypeChannelUsedQuota, channel.Id, 7)
			addNewRecord(BatchUpdateTypeUsedQuota, user.Id, 7)
			addNewRecord(BatchUpdateTypeRequestCount, user.Id, 1)
			batch := detachQuotaBatch()
			broken := db.Session(&gorm.Session{NewDB: true, Context: t.Context()})
			broken.Statement.ConnPool = lostQuotaACK{sqlDB}
			require.ErrorIs(t, applyQuotaBatch(broken, batch), errLostQuotaACK)
			require.Equal(t, 93, getUserQuotaFromDB(t, user.Id))
			data, err := common.Marshal(batch)
			require.NoError(t, err)
			require.Error(t, replayQuotaBatch(t.Context(), common.GetUUID(), data))
			for range 2 {
				require.NoError(t, replayQuotaBatch(t.Context(), batch.ID, data))
			}
			require.NoError(t, db.First(&user, user.Id).Error)
			require.Equal(t, 93, user.Quota)
			require.Equal(t, 7, user.UsedQuota)
			require.Equal(t, 1, user.RequestCount)
			require.Equal(t, 93, getTokenFromDB(t, token.Id).RemainQuota)
			require.NoError(t, db.First(&channel, channel.Id).Error)
			require.EqualValues(t, 7, channel.UsedQuota)
			var receiptCount int64
			require.NoError(t, db.Model(&BatchQuotaReceipt{}).Count(&receiptCount).Error)
			require.EqualValues(t, 1, receiptCount)

			require.NoError(t, db.Create(&Ability{ChannelId: channel.Id, Group: "default", Model: "old", Enabled: true}).Error)
			const name = "test:batch_rollback"
			require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
				if tx.Statement.Table == "receipt_test_abilities" {
					tx.AddError(errors.New("injected failure"))
				}
			}))
			_, _, err = FixAbility()
			require.Error(t, err)
			var ability Ability
			require.NoError(t, db.First(&ability).Error)
			require.Equal(t, "old", ability.Model)
			require.NoError(t, db.Callback().Create().Remove(name))
			n, _, err := FixAbility()
			require.NoError(t, err)
			require.Equal(t, 1, n)
			ability = Ability{}
			require.NoError(t, db.First(&ability).Error)
			require.Equal(t, "test", ability.Model)
		})
	}
}

func TestBatchDrainWaitsForInFlightAndIncludesLastRefund(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	oldInterval := common.BatchUpdateInterval
	common.BatchUpdateInterval = 3600
	t.Cleanup(func() { common.BatchUpdateInterval = oldInterval })
	user := createReserveTestUser(t, 100)
	started, release := make(chan struct{}), make(chan struct{})
	const hook = "test:quota_drain"
	var block sync.Once
	require.NoError(t, DB.Callback().Update().Before("gorm:update").Register(hook, func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			block.Do(func() { close(started); <-release })
		}
	}))
	t.Cleanup(func() { require.NoError(t, DB.Callback().Update().Remove(hook)) })
	stop := InitBatchUpdater()
	addNewRecord(BatchUpdateTypeUserQuota, user.Id, -7)
	done := make(chan error, 1)
	go func() { done <- flushQuotaBatches(t.Context(), false) }()
	<-started
	addNewRecord(BatchUpdateTypeUserQuota, user.Id, 3)
	end := make(chan error, 1)
	go func() { end <- stop(t.Context()) }()
	close(release)
	require.NoError(t, <-done)
	require.NoError(t, <-end)
	require.Equal(t, 96, getUserQuotaFromDB(t, user.Id))
	require.NoError(t, stop(t.Context()))
	require.Equal(t, 96, getUserQuotaFromDB(t, user.Id))
}

func TestBatchQuotaDurableRecoveryAfterRollback(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	dir := t.TempDir()
	t.Setenv("JACKEY_BILLING_RECOVERY_DIR", dir)
	user := createReserveTestUser(t, 100)
	token := createReserveTestToken(t, 100)
	const hook = "test:quota_rollback"
	var attempts int
	require.NoError(t, DB.Callback().Update().Before("gorm:update").Register(hook, func(tx *gorm.DB) {
		if tx.Statement.Table == "tokens" {
			attempts++
			tx.AddError(errors.New("injected failure after user update"))
		}
	}))
	addNewRecord(BatchUpdateTypeUserQuota, user.Id, -13)
	addNewRecord(BatchUpdateTypeTokenQuota, token.Id, -13)
	require.NoError(t, flushQuotaBatches(t.Context(), true))
	require.NoError(t, DB.Callback().Update().Remove(hook))
	require.Equal(t, 2, attempts)
	require.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
	require.Equal(t, 100, getTokenFromDB(t, token.Id).RemainQuota)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Contains(t, entries[0].Name(), "batch-")
	payload, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	require.NoError(t, err)
	require.NotContains(t, string(payload), "stores")
	require.NoError(t, replayEvidence(t.Context(), entries[0].Name(), payload))
	require.NoError(t, replayEvidence(t.Context(), entries[0].Name(), payload))
	require.Equal(t, 87, getUserQuotaFromDB(t, user.Id))
	require.Equal(t, 87, getTokenFromDB(t, token.Id).RemainQuota)
}
