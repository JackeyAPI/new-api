package controller

import (
	"fmt"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSupplierLogs(t *testing.T) {
	t.Setenv("TEST_MANAGE_USER_SEPARATE_LOG_DB", "1")
	db := supplierWriteDB(t)
	grant := supplierGrantFixture()
	require.NoError(t, db.Create(&grant).Error)
	owner := grant.OwnerUserID
	for id, uid := range map[int]int{41: owner, 42: owner, 43: owner + 1, 44: 0} {
		require.NoError(t, db.Create(&model.Channel{Id: id, OwnerUserID: uid, Key: "private-key"}).Error)
	}
	now := common.GetTimestamp()
	rows := []model.Log{
		{ChannelId: 41, Type: model.LogTypeConsume, ModelName: "m", PromptTokens: 5, CompletionTokens: 3,
			CreatedAt: now - 3, RequestId: "r1", UpstreamRequestId: "A_%", Username: "private-user", TokenName: "private-token", TokenId: 123,
			UserId: 8123, Ip: "private-ip", Content: "private-content", Group: "default", Quota: 4321,
			Other: `{"cache_tokens":0,"cache_write_tokens":2,"frt":12,"reasoning_tokens":1,"admin_info":{"private":true},"group_ratio":1.4}`},
		{ChannelId: 42, Type: model.LogTypeError, ModelName: "m", CreatedAt: now - 4, RequestId: "r2", Content: "private-error", PromptTokens: 100},
		{ChannelId: 41, Type: model.LogTypeConsume, ModelName: "other", CreatedAt: now - 90, RequestId: "r3", UpstreamRequestId: "a_%", PromptTokens: 2, CompletionTokens: 3, Other: "malformed"},
		{ChannelId: 43, Type: model.LogTypeConsume, CreatedAt: now - 4, RequestId: "private-foreign", PromptTokens: 300},
		{ChannelId: 44, Type: model.LogTypeConsume, CreatedAt: now - 4, RequestId: "private-platform", PromptTokens: 500},
		{ChannelId: 41, Type: model.LogTypeManage, CreatedAt: now - 4, RequestId: "private-operation"},
		{ChannelId: 41, Type: model.LogTypeConsume, CreatedAt: now - 4, RequestId: "private-test", TokenName: "Model test", Content: "Model test"},
	}
	require.NoError(t, model.LOG_DB.Create(&rows).Error)
	was := operation_setting.GetLogSetting().UserExportEnabled
	operation_setting.GetLogSetting().UserExportEnabled = true
	t.Cleanup(func() { operation_setting.GetLogSetting().UserExportEnabled = was })
	call := func(handler gin.HandlerFunc, query string) []map[string]any {
		t.Helper()
		lines := callLogHandler(t, handler, owner, common.RoleChannelAdminUser, query)
		data, err := common.Marshal(lines)
		require.NoError(t, err)
		for _, field := range []string{"private", "admin_info", "group_ratio", "user_id", "username", "token_name", "token_id", "quota", "content", `"ip"`, `"group"`, `"other":`} {
			assert.NotContains(t, string(data), field)
		}
		return lines
	}
	page := call(SupplierLogs, "page_size=1")[0]["data"].(map[string]any)
	assert.EqualValues(t, 3, page["total"])
	first := page["items"].([]any)[0].(map[string]any)
	assert.EqualValues(t, 41, first["channel"])
	assert.EqualValues(t, 0, first["cache_read_tokens"])
	assert.EqualValues(t, 2, first["cache_creation_tokens"])
	assert.EqualValues(t, 1, first["reasoning_tokens"])
	assert.EqualValues(t, 12, first["frt"])
	assert.Equal(t, "A_%", first["upstream_request_id"])
	exports := call(ExportSupplierLogs, "")
	require.Len(t, exports, 4)
	assert.Equal(t, first, exports[0])
	assert.Equal(t, []any{"r1", "r2", "r3"}, exportedRequestIds(exports))
	assert.Nil(t, exports[2]["cache_read_tokens"])
	assert.EqualValues(t, 3, exports[3]["data"].(map[string]any)["count"])
	stats := call(SupplierLogsStat, "")[0]["data"].(map[string]any)
	for field, n := range map[string]int{"total": 3, "errors": 1, "prompt_tokens": 7, "completion_tokens": 6, "rpm": 1, "tpm": 8} {
		assert.EqualValues(t, n, stats[field], field)
	}
	for _, filter := range []string{"channel=41&type=2&group=default&model_name=m", "request_id=r1", "upstream_request_id=A_%25", fmt.Sprintf("start_timestamp=%d&end_timestamp=%d", now-3, now-3)} {
		assert.Equal(t, []any{"r1"}, exportedRequestIds(call(ExportSupplierLogs, filter)))
	}
	assert.Equal(t, []any{"r2"}, exportedRequestIds(call(ExportSupplierLogs, "type=5")))
	for _, h := range []gin.HandlerFunc{SupplierLogs, SupplierLogsStat, ExportSupplierLogs} {
		for _, filter := range []string{"channel=43", "channel=44", "channel=missing", "channel_id=43", "channel=41&channel_id=42", "group=foreign", "type=3", "user_id=8123", "username=abc", "owner_user_id=1721", "token_name=c", "ip=xyz", "start_timestamp=-1"} {
			lines := call(h, filter)
			require.Len(t, lines, 1)
			assert.Equal(t, false, lines[0]["success"], filter)
		}
		assert.Equal(t, false, callLogHandler(t, h, 0, common.RoleChannelAdminUser, "")[0]["success"])
		assert.Equal(t, false, callLogHandler(t, h, owner, common.RoleAdminUser, "")[0]["success"])
	}
	require.NoError(t, db.Delete(&model.Channel{}, 41).Error)
	assert.Equal(t, []any{"r2"}, exportedRequestIds(call(ExportSupplierLogs, "")))
	require.NoError(t, db.Delete(&model.Channel{}, 42).Error)
	assert.EqualValues(t, 0, call(SupplierLogs, "")[0]["data"].(map[string]any)["total"])
	assert.EqualValues(t, 0, call(SupplierLogsStat, "")[0]["data"].(map[string]any)["total"])
	assert.EqualValues(t, 0, call(ExportSupplierLogs, "")[0]["data"].(map[string]any)["count"])
	release, ok, err := service.AcquireLogExportLock(owner)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, false, call(ExportSupplierLogs, "")[0]["success"])
	release()
	operation_setting.GetLogSetting().UserExportEnabled = false
	assert.Equal(t, false, call(ExportSupplierLogs, "")[0]["success"])
}
