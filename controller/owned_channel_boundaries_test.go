package controller

import (
	"context"
	"errors"
	"math"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestOwnedLogTimeRangeBounds(t *testing.T) {
	for _, pair := range [][2]int64{{-1, 0}, {0, -1}, {math.MinInt64, 1}, {11, 10}, {math.MaxInt64, 0}} {
		_, err := limitLogTimeRange(pair[0], pair[1])
		require.Error(t, err)
	}
	now := common.GetTimestamp()
	for _, pair := range [][2]int64{{0, 0}, {0, now}, {now - 2, 0}, {now, now}} {
		_, err := limitLogTimeRange(pair[0], pair[1])
		require.NoError(t, err)
	}
}

func TestOwnedConsumptionProjectionAndBoundedCount(t *testing.T) {
	setupManageUserTestDB(t)
	ctx := t.Context()
	rows := []model.Log{
		{ChannelId: 73, Type: model.LogTypeConsume, CreatedAt: 50, ModelName: "m", Other: `{"cache_tokens":0,"cache_write_tokens":3,"frt":870,"reasoning_tokens":14,"root_info":{"cache_tokens":999},"cache_creation_tokens":2}`, IsStream: true, UseTime: 3, RequestId: "trace-1", UpstreamRequestId: "up-1"},
		{ChannelId: 73, Type: model.LogTypeConsume, CreatedAt: 49, ModelName: "m"},
		{ChannelId: 74, Type: model.LogTypeConsume, CreatedAt: 55, ModelName: "m"},
		{ChannelId: 73, Type: model.LogTypeRefund, CreatedAt: 55, ModelName: "m"},
	}
	require.NoError(t, model.LOG_DB.Create(&rows).Error)
	out, total, capped, err := model.OwnedChannelConsumption(ctx, 73, 0, 100, "m", 0, 20)
	require.NoError(t, err)
	require.Len(t, out, 2)
	assert.Equal(t, 2, total)
	assert.False(t, capped)
	require.NotNil(t, out[0].CacheReadTokens)
	assert.Zero(t, *out[0].CacheReadTokens)
	require.NotNil(t, out[0].CacheCreationTokens)
	assert.EqualValues(t, 3, *out[0].CacheCreationTokens)
	assert.Nil(t, out[1].CacheReadTokens)
	assert.Nil(t, out[1].UpstreamRequestID)
	assert.Nil(t, out[1].RequestID)
	assert.Nil(t, out[1].FirstResponseTime)
	assert.Nil(t, out[1].ReasoningTokens)
	assert.True(t, out[0].IsStream)
	assert.Equal(t, 3, out[0].UseTime)
	require.NotNil(t, out[0].RequestID)
	assert.Equal(t, "trace-1", *out[0].RequestID)
	require.NotNil(t, out[0].FirstResponseTime)
	assert.EqualValues(t, 870, *out[0].FirstResponseTime)
	require.NotNil(t, out[0].ReasoningTokens)
	assert.EqualValues(t, 14, *out[0].ReasoningTokens)
	// Malformed legacy metadata must not hide the remaining calls on the page.
	require.NoError(t, model.LOG_DB.Create(&model.Log{ChannelId: 73, Type: model.LogTypeConsume, CreatedAt: 48, ModelName: "m", Other: "malformed historical value"}).Error)
	out, _, _, err = model.OwnedChannelConsumption(ctx, 73, 0, 100, "m", 0, 20)
	require.NoError(t, err)
	require.Len(t, out, 3)
	require.NotNil(t, out[0].CacheReadTokens)
	assert.Nil(t, out[2].CacheReadTokens)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, _, _, err = model.OwnedChannelConsumption(canceled, 73, 0, 100, "m", 0, 20)
	require.ErrorIs(t, err, context.Canceled)
	bulk := make([]model.Log, 10004)
	for i := range bulk {
		bulk[i] = model.Log{ChannelId: 73, Type: model.LogTypeConsume, CreatedAt: 50, ModelName: "m"}
	}
	require.NoError(t, model.LOG_DB.CreateInBatches(&bulk, 40).Error)
	out, total, capped, err = model.OwnedChannelConsumption(ctx, 73, 0, 100, "m", 9999, 20)
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Equal(t, 10000, total)
	assert.True(t, capped)
	out, _, _, err = model.OwnedChannelConsumption(ctx, 73, 0, 100, "m", 10000, 100)
	require.NoError(t, err)
	assert.Empty(t, out)
}

func TestChannelAdminLifecycleAndWallet(t *testing.T) {
	db := setupManageUserTestDB(t)
	owner := model.User{Username: "owner-lifecycle", Password: "fixture", Role: common.RoleChannelAdminUser, Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&owner).Error)
	assert.ErrorIs(t, model.CreateUserAccessToken(owner.Id, &model.UserAccessToken{TokenHash: "fixture"}, 10), model.ErrAccessTokenAccountForbidden)
	ch := model.Channel{OwnerUserID: owner.Id, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(1)), Name: "owned", Models: "m", Group: "demo", Key: "fixture", Status: common.ChannelStatusEnabled}
	require.NoError(t, db.Create(&ch).Error)
	require.NoError(t, ch.AddAbilities(db))
	_, err := model.AdjustUserQuota(owner.Id, common.RoleAdminUser, "add", 1)
	assert.ErrorIs(t, err, model.ErrUserQuotaPermission)
	_, err = model.HardDeleteUserById(owner.Id)
	require.Error(t, err)
	err = owner.Update(false)
	require.NoError(t, err)
	owner.Status = common.UserStatusDisabled
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/api/user/manage", nil)
	c.Set("id", 9999)
	c.Set("username", "root-operator")
	c.Set("role", common.RoleRootUser)
	record := recordOwnedPlatformChange(c, "channel.update", "owner_account_disable")
	expectedErr := errors.New("injected channel audit failure")
	err = owner.Update(false, func(tx *gorm.DB, before, after *model.Channel) error {
		if err := record(tx, before, after); err != nil {
			return err
		}
		return expectedErr
	})
	require.ErrorIs(t, err, expectedErr)
	var current model.User
	require.NoError(t, db.First(&current, owner.Id).Error)
	assert.Equal(t, common.UserStatusEnabled, current.Status)
	require.NoError(t, db.First(&ch, ch.Id).Error)
	assert.False(t, ch.PlatformBlocked)
	var active int64
	require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ? AND enabled = ?", ch.Id, true).Count(&active).Error)
	assert.EqualValues(t, 1, active)
	require.NoError(t, owner.Update(false, record))
	history, _, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: ch.Id}, 0, 10, common.RoleRootUser)
	require.NoError(t, err)
	require.Len(t, history, 1)
	action, err := common.Marshal(history[0].Other.Op.Params["action"])
	require.NoError(t, err)
	assert.JSONEq(t, `"owner_account_disable"`, string(action))
	require.NoError(t, db.First(&ch, ch.Id).Error)
	require.True(t, ch.PlatformBlocked)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, ch.Status)
	var enabled int64
	require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ? AND enabled = ?", ch.Id, true).Count(&enabled).Error)
	assert.Zero(t, enabled)
	token := model.Token{UserId: owner.Id, Key: "fixture-life", ExpiredTime: time.Now().Add(time.Hour).Unix(), UnlimitedQuota: true}
	require.NoError(t, db.Create(&token).Error)
	require.NoError(t, db.Create(&model.UserAccessToken{UserId: owner.Id, TokenHash: model.AccessTokenFingerprint("fixture-pat")}).Error)
	owner.Status = common.UserStatusEnabled
	owner.Role = common.RoleCommonUser
	require.NoError(t, owner.Update(false))
	_, err = model.GetTokenById(token.Id)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	pat, err := model.FindUserAccessTokenByHash(model.AccessTokenFingerprint("fixture-pat"))
	require.NoError(t, err)
	assert.Nil(t, pat)
	_, err = model.HardDeleteUserById(owner.Id)
	require.Error(t, err)
}

func TestOwnedSelfAuditIncludesCommittedChangesAcrossStores(t *testing.T) {
	t.Setenv("TEST_MANAGE_USER_SEPARATE_LOG_DB", "1")
	_, router := ownedConfigFixture(t)
	created := ownedConfigRequest(router, "POST", "/", 21, `{"name":"own-audit-draft","base_url":"https://1.1.1.1","models":"alpha","keys":"private-fixture-key"}`)
	require.Contains(t, created.Body.String(), `"success":true`)
	created = ownedConfigRequest(router, "POST", "/", 22, `{"name":"other-audit-draft","base_url":"https://1.1.1.1","models":"alpha","keys":"other-fixture-key"}`)
	require.Contains(t, created.Body.String(), `"success":true`)
	for _, row := range []model.AuditLog{
		{UserId: 21, ActorRole: common.RoleChannelAdminUser, EventId: "login-21", Category: model.AuditCategoryLogin, Action: "user.login", Content: "own login", CreatedAt: common.GetTimestamp() + 10},
		{UserId: 22, ActorRole: common.RoleChannelAdminUser, EventId: "login-22", Category: model.AuditCategoryLogin, Action: "user.login", Content: "other login", CreatedAt: common.GetTimestamp() + 10},
		{UserId: 21, ActorRole: common.RoleRootUser, EventId: "prior-privileged-21", Category: model.AuditCategoryLogin, Action: "user.login", Content: "prior platform role", CreatedAt: common.GetTimestamp() + 10},
	} {
		require.NoError(t, model.LOG_DB.Create(&row).Error)
	}
	read := func(query string) string {
		return ownedConfigRequest(router, "GET", "/api/audit/self"+query, 21, "").Body.String()
	}
	first := read("?p=1&page_size=1")
	assert.Contains(t, first, "own login")
	assert.Contains(t, first, `"total":2`)
	second := read("?p=2&page_size=1&username=someone-else")
	assert.Contains(t, second, "own-audit-draft")
	for _, secret := range []string{"channel.audit_receipt", "other-audit-draft", "other login", "prior platform role", "private-fixture-key", "root_info", "admin_info"} {
		assert.NotContains(t, first, secret)
		assert.NotContains(t, second, secret)
	}
}
