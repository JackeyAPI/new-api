package controller

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
)

func TestOwnedOperatorCapacityAndSupplierActivity(t *testing.T) {
	db := setupManageUserTestDB(t)
	ctx := t.Context()
	for _, r := range []model.Ability{
		{Group: "customer", Model: "healthy", ChannelId: 10, Enabled: true},
		{Group: "customer", Model: "lost", ChannelId: 11, Enabled: false},
		{Group: "different", Model: "lost", ChannelId: 12, Enabled: true},
	} {
		require.NoError(t, db.Create(&r).Error)
	}
	missing, err := model.MissingOwnedRoutes(ctx, "customer", "healthy,lost")
	require.NoError(t, err)
	require.Equal(t, []string{"customer / lost"}, missing)
	for _, row := range []model.Log{
		{ChannelId: 11, Type: model.LogTypeConsume, CreatedAt: 90},
		{ChannelId: 11, Type: model.LogTypeError, CreatedAt: 101},
		{ChannelId: 11, Type: model.LogTypeConsume, CreatedAt: 107, Content: "Model test", TokenName: "Model test"},
		{ChannelId: 11, Type: model.LogTypeRefund, CreatedAt: 188},
		{ChannelId: 12, Type: model.LogTypeConsume, CreatedAt: 114, Content: "Model test", TokenName: "Model test", TokenId: 17},
		{ChannelId: 13, Type: model.LogTypeError, CreatedAt: 200},
	} {
		require.NoError(t, model.LOG_DB.Create(&row).Error)
	}
	times, err := model.LatestOwnedChannelCalls(ctx, []int{10, 11, 12})
	require.NoError(t, err)
	require.Equal(t, map[int]int64{11: 101, 12: 114}, times)
	counts, err := model.OwnedChangeErrorCounts(ctx, 11, 100)
	require.NoError(t, err)
	require.Equal(t, model.OwnedWindowCounts{BeforeOK: 1, AfterError: 1}, counts)
}

func TestOwnedSupplierStateAndSafeReasons(t *testing.T) {
	ch := model.Channel{OwnerUserID: 14, Status: common.ChannelStatusEnabled, Models: "m", Group: "g", Weight: common.GetPointer(uint(3)), ModelMapping: common.GetPointer(`{"m":"a","a":"upstream","secret-other":"hidden"}`)}
	row := summarizeOwned(&ch)
	require.Equal(t, "pending", row.ServiceState)
	ch.OwnedApprovedAt = 10
	row = summarizeOwned(&ch)
	require.Equal(t, "ready", row.ServiceState)
	require.Equal(t, map[string]string{"m": "upstream"}, row.ModelMapping)
	ch.Status = common.ChannelStatusAutoDisabled
	ch.SetOtherInfo(map[string]any{"status_reason": "status_code=429, private credential", "status_time": 100})
	row = summarizeOwned(&ch)
	require.Equal(t, "automatic", row.ServiceState)
	require.Equal(t, "rate_limit", row.DisableReason)
	require.EqualValues(t, 100, row.StatusAt)
	data, err := common.Marshal(row)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private credential")
	require.NotContains(t, string(data), "secret-other")
	ch.PlatformBlocked = true
	require.Equal(t, "blocked", summarizeOwned(&ch).ServiceState)
	ch.PlatformBlocked = false
	ch.Status = common.ChannelStatusManuallyDisabled
	require.Equal(t, "paused", summarizeOwned(&ch).ServiceState)
}
