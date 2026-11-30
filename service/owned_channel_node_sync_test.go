package service

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"net/http/httptest"
)

// Use separate processes with independent routing caches and a shared database.
// The follower runs the same sync tick that applies channel revisions in production.
func TestOwnedChannelBlockPropagatesToAnotherNode(t *testing.T) {
	const followerDB = "TEST_OWNED_CHANNEL_FOLLOWER_DATABASE"
	path := os.Getenv(followerDB)
	follower := path != ""
	if !follower {
		path = filepath.Join(t.TempDir(), "shared.db")
	}
	db, err := gorm.Open(sqlite.Open(path+"?_pragma=busy_timeout(5000)"), &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	old, cache := model.DB, common.MemoryCacheEnabled
	model.DB, common.MemoryCacheEnabled = db, true
	t.Cleanup(func() { model.DB, common.MemoryCacheEnabled = old, cache; model.InitChannelCache(); _ = conn.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if follower {
		ReadStartupSyncRevisions()
		RegisterSyncTopic(model.SyncTopicChannels, func(context.Context) error { return model.ReloadChannelCache() })
		require.NoError(t, model.ReloadChannelCache())
		applyStartupSyncRevisions()
		selected, err := model.GetRandomSatisfiedChannel("assigned", "test-model", 0, nil)
		require.NoError(t, err)
		require.NotNil(t, selected, "follower must first serve the owned channel")
		unassigned, err := model.GetRandomSatisfiedChannel("only-group", "test-model", 0, nil)
		require.NoError(t, err)
		require.Nil(t, unassigned, "a group without a positive weight must remain unroutable on the follower")
		start := NodeSyncStates()[model.SyncTopicChannels].Revision
		require.NoError(t, os.WriteFile(path+".ready", []byte("ready"), 0600))
		require.Eventually(t, func() bool {
			syncNodeTopics(ctx)
			return NodeSyncStates()[model.SyncTopicChannels].Revision > start
		}, 15*time.Second, 50*time.Millisecond)
		selected, err = model.GetRandomSatisfiedChannel("assigned", "test-model", 0, nil)
		require.NoError(t, err)
		require.Nil(t, selected)
		cached, err := model.CacheGetChannel(1)
		require.NoError(t, err)
		require.True(t, cached.PlatformBlocked)
		t.Logf("follower pid=%d applied revision %d -> %d; owned channel unroutable", os.Getpid(), start, NodeSyncStates()[model.SyncTopicChannels].Revision)
		return
	}
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.SystemTask{}))
	channel := model.Channel{Id: 1, OwnerUserID: 72, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(1)), Key: "test", Status: common.ChannelStatusEnabled, Name: "owned", Models: "test-model", Group: "assigned"}
	require.NoError(t, channel.Insert())
	groupOnly := model.Channel{Id: 2, OwnerUserID: 72, Key: "test", Status: common.ChannelStatusEnabled, Name: "pending-weight", Models: "test-model", Group: "only-group"}
	require.NoError(t, groupOnly.Insert())
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOwnedChannelBlockPropagatesToAnotherNode$", "-test.v")
	cmd.Env = append(os.Environ(), followerDB+"="+path)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	require.Eventually(t, func() bool { _, err := os.Stat(path + ".ready"); return err == nil }, 15*time.Second, 50*time.Millisecond)
	changed, err := model.SetPlatformChannelStatuses([]int{channel.Id}, common.ChannelStatusManuallyDisabled, "platform freeze")
	require.NoError(t, err)
	require.Equal(t, []int{channel.Id}, changed)
	err = cmd.Wait()
	require.NoError(t, err, output.String())
	t.Log(fmt.Sprintf("writer pid=%d", os.Getpid()), output.String())
}

func TestOwnedChannelPinRespectsAssignment(t *testing.T) {
	truncate(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Ability{}))
	partner := model.Channel{OwnerUserID: 12, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(1)), Name: "pinned-supplier", Models: "model-name", Key: "test", Status: common.ChannelStatusEnabled, Group: "assigned"}
	require.NoError(t, partner.Insert())
	cache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	t.Cleanup(func() {
		common.MemoryCacheEnabled = cache
		_ = model.DB.Where("channel_id = ?", partner.Id).Delete(&model.Ability{}).Error
	})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/v1/models", nil)
	GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: partner.Id, Source: dto.PinSourceToken, Rank: dto.PinRankToken})
	for _, tc := range []struct {
		group, model string
		allow        bool
	}{
		{"assigned", "model-name", true}, {"unassigned", "model-name", false}, {"assigned", "other-model", false},
	} {
		selected, _, problem := SelectChannelForRequest(c, tc.model, &RetryParam{Ctx: c, TokenGroup: tc.group, ModelName: tc.model})
		if tc.allow {
			require.Nil(t, problem)
			require.NotNil(t, selected)
		} else {
			require.NotNil(t, problem)
			require.Nil(t, selected)
		}
	}
	require.NoError(t, model.DB.Model(&partner).Update("weight", 0).Error)
	weightless, _, denied := SelectChannelForRequest(c, "model-name", &RetryParam{Ctx: c, TokenGroup: "assigned", ModelName: "model-name"})
	require.NotNil(t, denied)
	require.Nil(t, weightless)
	require.NoError(t, model.DB.Model(&partner).Update("weight", 1).Error)
	require.NoError(t, model.DB.Model(&partner).Update("group", "").Error)
	selected, _, problem := SelectChannelForRequest(c, "model-name", &RetryParam{Ctx: c, TokenGroup: "assigned", ModelName: "model-name"})
	require.NotNil(t, problem)
	require.Nil(t, selected)
}
