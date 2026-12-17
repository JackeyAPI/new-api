package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestShutdownHTTPTimeoutBudget(t *testing.T) {
	t.Setenv("SHUTDOWN_TIMEOUT_SECONDS", "110")
	t.Setenv("AWS_EXECUTION_ENV", "")
	t.Setenv("ECS_CONTAINER_METADATA_URI_V4", "")
	require.Equal(t, 110*time.Second, shutdownHTTPTimeout())
	t.Setenv("AWS_EXECUTION_ENV", "AWS_ECS_FARGATE")
	require.Equal(t, 100*time.Second, shutdownHTTPTimeout())
	t.Setenv("SHUTDOWN_TIMEOUT_SECONDS", "60")
	require.Equal(t, 60*time.Second, shutdownHTTPTimeout())
}

func TestShutdownWaitsForAccounting(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	oldDB, oldLogs := model.DB, model.LOG_DB
	oldStore, oldInterval, oldDashboard, oldLog, oldRedis := common.BatchUpdateEnabled, common.BatchUpdateInterval, common.DataExportEnabled, common.LogConsumeEnabled, common.RedisEnabled
	t.Cleanup(func() {
		common.BatchUpdateEnabled, common.BatchUpdateInterval, common.DataExportEnabled, common.LogConsumeEnabled, common.RedisEnabled = oldStore, oldInterval, oldDashboard, oldLog, oldRedis
		model.DB, model.LOG_DB = oldDB, oldLogs
		require.NoError(t, sqlDB.Close())
	})
	common.BatchUpdateEnabled, common.BatchUpdateInterval, common.DataExportEnabled, common.LogConsumeEnabled, common.RedisEnabled = true, 3600, true, true, false
	model.DB, model.LOG_DB = db, db
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.Channel{}, &model.Log{}, &model.QuotaData{}, &model.BatchQuotaReceipt{}))
	const n = 64
	user := model.User{Username: "local-shutdown", Password: "test-hash", Quota: 10000, Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&user).Error)
	token := model.Token{Key: "test-shutdown", UserId: user.Id, RemainQuota: 10000}
	ch := model.Channel{Name: "local", Key: "test"}
	require.NoError(t, db.Create(&token).Error)
	require.NoError(t, db.Create(&ch).Error)
	ready := make(chan error, n)
	release := make(chan struct{})
	releaseRequests := sync.OnceFunc(func() { close(release) })
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &gin.Context{Request: r}
		c.Set("username", user.Username)
		info := &relaycommon.RelayInfo{UserId: user.Id, TokenId: token.Id, TokenKey: token.Key, ForcePreConsume: true}
		info.UserSetting.BillingPreference = "wallet_only"
		b, e := service.NewBillingSession(c, info, 7)
		if e != nil {
			ready <- fmt.Errorf("reserve %v", e)
			w.WriteHeader(500)
			return
		}
		ready <- nil
		<-release
		if r.URL.Path == "/refund" {
			b.Refund(c)
			b.Refund(c)
		} else {
			if err := b.Settle(5); err != nil {
				w.WriteHeader(500)
				return
			}
			model.UpdateUserUsedQuotaAndRequestCount(user.Id, 5)
			model.UpdateChannelUsedQuota(ch.Id, 5)
			model.RecordConsumeLog(c, user.Id, model.RecordConsumeLogParams{ChannelId: ch.Id, TokenId: token.Id, ModelName: "local", Quota: 5})
		}
		w.WriteHeader(http.StatusOK)
	})
	ts := httptest.NewUnstartedServer(handler)
	drain := prepareHTTPServer(ts.Config)
	require.Equal(t, 30*time.Second, ts.Config.ReadHeaderTimeout)
	require.Equal(t, 120*time.Second, ts.Config.IdleTimeout)
	ts.Config.RegisterOnShutdown(releaseRequests)
	ts.Start()
	defer ts.Close()
	defer releaseRequests()
	stop := model.InitBatchUpdater()
	results := make(chan error, n)
	for i := range n {
		go func() {
			url := ts.URL + "/settle"
			if i%2 == 0 {
				url = ts.URL + "/refund"
			}
			r, err := ts.Client().Get(url)
			if err == nil {
				r.Body.Close()
				if r.StatusCode != http.StatusOK {
					err = fmt.Errorf("HTTP %d", r.StatusCode)
				}
			}
			results <- err
		}()
	}
	for range n {
		require.NoError(t, <-ready)
	}
	require.NoError(t, shutdownServer(ts.Config, 5*time.Second, drain, stop))
	for range n {
		require.NoError(t, <-results)
	}
	require.NoError(t, db.First(&user, user.Id).Error)
	require.NoError(t, db.First(&token, token.Id).Error)
	require.NoError(t, db.First(&ch, ch.Id).Error)
	require.Equal(t, 10000-5*n/2, user.Quota)
	require.Equal(t, 5*n/2, user.UsedQuota)
	require.Equal(t, n/2, user.RequestCount)
	require.Equal(t, 10000-5*n/2, token.RemainQuota)
	require.Equal(t, 5*n/2, token.UsedQuota)
	require.EqualValues(t, 5*n/2, ch.UsedQuota)
	var count int64
	require.NoError(t, db.Model(&model.Log{}).Where("type = ? AND quota = ?", model.LogTypeConsume, 5).Count(&count).Error)
	require.EqualValues(t, n/2, count)
	var agg struct {
		Total    int
		Requests int
	}
	require.NoError(t, db.Model(&model.QuotaData{}).Select("SUM(quota) AS total, SUM(count) AS requests").Scan(&agg).Error)
	require.EqualValues(t, 5*n/2, agg.Total)
	require.EqualValues(t, n/2, agg.Requests)
	require.NoError(t, db.Model(&model.BatchQuotaReceipt{}).Count(&count).Error)
	require.EqualValues(t, 2, count) // quota and dashboard have independent receipts
	require.NoError(t, model.CloseDB())
}

func TestShutdownForcedCloseWaitsForHandlerExit(t *testing.T) {
	started, exited := make(chan struct{}), make(chan struct{})
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(exited)
	}))
	drain := prepareHTTPServer(ts.Config)
	ts.Start()
	defer ts.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if r, err := ts.Client().Get(ts.URL); err == nil {
			r.Body.Close()
		}
	}()
	<-started
	flushed := false
	err := shutdownServer(ts.Config, 0, drain, func(ctx context.Context) error {
		select {
		case <-exited:
			flushed = true
		default:
			t.Error("flushed while a handler could still enqueue billing")
		}
		return ctx.Err()
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.True(t, flushed)
	<-done
}
