package controller

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func supplierTagFixture(t *testing.T, db *gorm.DB, owner int, label, models string) *model.Channel {
	t.Helper()
	ch := &model.Channel{
		OwnerUserID: owner, Type: 1, Name: "tagged", Key: "secret-fixture-key", BaseURL: new("https://1.1.1.1"),
		Tag: &label, Models: models, Status: common.ChannelStatusEnabled, OwnedApprovedAt: 123,
		Group: "default", Weight: new(uint(21)), Priority: new(int64(1)), OtherInfo: `{"supplier_config_version":"7","internal":"keep"}`,
	}
	require.NoError(t, db.Create(ch).Error)
	require.NoError(t, ch.AddAbilities(db))
	return ch
}

func TestSupplierTagModels(t *testing.T) {
	db, user := setupSupplierDirect(t)
	supplierTagFixture(t, db, user.UserID, "same", "a-longer-single-model-name")
	supplierTagFixture(t, db, user.UserID, "same", "a,b")
	supplierTagFixture(t, db, user.UserID, "same", "c,d")
	low := supplierTagFixture(t, db, user.UserID, "same", "e,f")
	require.NoError(t, db.Model(low).Update("priority", 0).Error)
	hidden := supplierTagFixture(t, db, user.UserID, "same", "g,h")
	require.NoError(t, db.Model(hidden).Updates(map[string]any{"priority": 99, "group": "not-granted"}).Error)
	supplierTagFixture(t, db, user.UserID, "SAME", "case,collision,hidden")
	supplierTagFixture(t, db, 1721, "same", "other,owner,hidden")
	supplierTagFixture(t, db, 0, "same", "platform,models,also,hidden")
	supplierTagFixture(t, db, 1721, "foreign", "private")
	supplierTagFixture(t, db, user.UserID, "empty", "")
	for _, tc := range []struct {
		query string
		code  int
		data  string
	}{
		{"tag=%20same%20", 200, "c,d"}, {"tag=empty", 200, ""},
		{"tag=missing", 404, ""}, {"tag=foreign", 404, ""},
		{"", 400, ""}, {"tag=%20", 400, ""}, {"tag=bad%00value", 400, ""}, {"tag=same&tag=other", 400, ""},
		{"tag=same&tag[]=other", 400, ""}, {"tag=same%0A", 400, ""}, {"tag=%FF", 400, ""},
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/channel/tag/models?"+tc.query, nil)
		c.Set("id", user.UserID)
		SupplierTagModels(c)
		require.Equal(t, tc.code, rec.Code, tc.query)
		if tc.code == 200 {
			assert.JSONEq(t, `{"success":true,"message":"","data":"`+tc.data+`"}`, rec.Body.String())
		} else {
			assert.Contains(t, rec.Body.String(), `"success":false`)
			assert.NotContains(t, rec.Body.String(), "private")
		}
	}
}

func TestSupplierTagEditLiveAndPaused(t *testing.T) {
	db, user := setupSupplierDirect(t)
	prevCache, oldGroups, oldModels := common.MemoryCacheEnabled, ratio_setting.GroupRatio2JSONString(), ratio_setting.ModelRatio2JSONString()
	t.Cleanup(func() {
		common.MemoryCacheEnabled = prevCache
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(oldGroups))
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(oldModels))
	})
	common.MemoryCacheEnabled = true
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1}`))
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"gpt-4o":2.5}`))
	require.NoError(t, db.Model(&model.SupplierGrant{}).Where("owner_user_id = ?", user.UserID).Update("allowed_groups", `["default","vip"]`).Error)
	a := supplierTagFixture(t, db, user.UserID, "old", "gpt-6.2-astra,gpt-4o")
	b := supplierTagFixture(t, db, user.UserID, "old", "gpt-6.2-astra")
	foreign := supplierTagFixture(t, db, 1721, "old", "foreign")
	platform := supplierTagFixture(t, db, 0, "old", "platform")
	other := supplierTagFixture(t, db, user.UserID, "OLD", "case-variant")
	require.NoError(t, db.Model(a).Updates(map[string]any{
		"model_mapping": `{"gpt-6.2-astra":"deployment"}`, "test_model": "gpt-6.2-astra", "used_quota": 81,
		"other_info": `{"supplier_config_version":"7","automation_state":"trial","sku_429_recovery_lease":"lease","cooldown_until":"999","internal":"keep"}`,
	}).Error)
	require.NoError(t, db.Model(b).Updates(map[string]any{"status": common.ChannelStatusManuallyDisabled, "platform_blocked": true}).Error)
	require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", b.Id).Update("enabled", false).Error)
	model.InitChannelCache()
	ctx, probes := supplierFakeStreams(t, "")
	put := func(body string) {
		t.Helper()
		rec := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierEditTagChannels, http.MethodPut, 0, body, "")
		require.Equal(t, 200, rec.Code)
		require.JSONEq(t, `{"success":true,"message":""}`, rec.Body.String())
	}
	load := func(id int) *model.Channel {
		t.Helper()
		var row model.Channel
		require.NoError(t, db.Take(&row, id).Error)
		return &row
	}
	put(`{"tag":" old ","new_tag":" batch ","priority":0,"weight":null}`)
	first := load(a.Id)
	require.Equal(t, "batch", first.GetTag())
	assert.Equal(t, a.Models, first.Models)
	assert.Equal(t, b.Models, load(b.Id).Models)
	assert.Equal(t, 21, first.GetWeight())
	assert.Zero(t, first.GetPriority())
	assert.Equal(t, `{"gpt-6.2-astra":"deployment"}`, first.GetModelMapping())
	assert.Equal(t, "gpt-6.2-astra", *first.TestModel)
	assert.Equal(t, "8", first.GetOtherInfo()["supplier_config_version"])
	for _, key := range []string{"automation_state", "cooldown_until", model.SKU429RecoveryLeaseKey} {
		assert.NotContains(t, first.GetOtherInfo(), key)
	}
	put(`{"tag":"batch","models":" gpt-4o,gpt-4o ","groups":"vip","priority":1,"weight":44,"header_override":"{\"X-Provider\":\"secret-header\"}","param_override":"{\"temperature\":0.5}"}`)
	for _, src := range []*model.Channel{a, b} {
		row := load(src.Id)
		active := src.Id == a.Id
		assert.Equal(t, active, row.Status == common.ChannelStatusEnabled)
		assert.Equal(t, !active, row.PlatformBlocked)
		assert.Equal(t, int64(123), row.OwnedApprovedAt)
		assert.Equal(t, "gpt-4o", row.Models)
		assert.Empty(t, row.GetModelMapping())
		assert.Nil(t, row.TestModel)
		assert.Equal(t, "vip", row.Group)
		assert.Equal(t, "keep", row.GetOtherInfo()["internal"])
		assert.Equal(t, "9", row.GetOtherInfo()["supplier_config_version"])
		assert.True(t, supplierProvided(row, supplierHeaderProof, row.HeaderOverride))
		assert.True(t, supplierProvided(row, supplierParamProof, row.ParamOverride))
		assert.False(t, model.IsChannelEnabledForGroupModel("default", "gpt-6.2-astra", src.Id))
		assert.Equal(t, active, model.IsChannelEnabledForGroupModel("vip", "gpt-4o", src.Id))
		cached, err := model.CacheGetChannel(src.Id)
		require.NoError(t, err)
		assert.Equal(t, 44, cached.GetWeight())
		var abilities []model.Ability
		require.NoError(t, db.Where("channel_id = ?", src.Id).Find(&abilities).Error)
		require.Len(t, abilities, 1)
		ab := abilities[0]
		assert.Equal(t, "vip", ab.Group)
		assert.Equal(t, "gpt-4o", ab.Model)
		assert.Equal(t, active, ab.Enabled)
		assert.EqualValues(t, 44, ab.Weight)
		assert.EqualValues(t, 1, *ab.Priority)
		assert.Equal(t, "batch", *ab.Tag)
	}
	assert.EqualValues(t, 81, load(a.Id).UsedQuota)
	assert.NotEmpty(t, load(a.Id).GetOtherInfo()["share_alert_at"])
	put(`{"tag":"batch","model_mapping":"{\"gpt-4o\":\"alias\"}"}`)
	assert.JSONEq(t, `{"gpt-4o":"alias"}`, load(b.Id).GetModelMapping())
	put(`{"tag":"batch","weight":44}`) // No-op retries cannot create new events.
	put(`{"tag":"batch","new_tag":"","header_override":"","param_override":"{}","model_mapping":""}`)
	for _, id := range []int{a.Id, b.Id} {
		row := load(id)
		assert.Empty(t, row.GetTag())
		assert.Empty(t, row.GetModelMapping())
		assert.Nil(t, row.HeaderOverride)
		assert.Nil(t, row.ParamOverride)
		assert.Equal(t, "11", row.GetOtherInfo()["supplier_config_version"])
	}
	for _, original := range []*model.Channel{foreign, platform, other} {
		row := load(original.Id)
		assert.Equal(t, original.GetTag(), row.GetTag())
		assert.Equal(t, original.Models, row.Models)
		assert.Equal(t, original.OtherInfo, row.OtherInfo)
	}
	var audits []model.AuditLog
	require.NoError(t, db.Where("action = ?", "channel.update").Find(&audits).Error)
	require.Len(t, audits, 8)
	raw, err := common.Marshal(audits)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "secret-")
	var tasks int64
	require.NoError(t, db.Model(&model.SystemTask{}).Where("type = ?", model.SyncTaskType(model.SyncTopicChannels)).Count(&tasks).Error)
	assert.EqualValues(t, 4, tasks)
	assert.Zero(t, probes.Load())
}

func TestSupplierTagEditRejectedAndAtomic(t *testing.T) {
	db, user := setupSupplierDirect(t)
	a := supplierTagFixture(t, db, user.UserID, "old", "gpt-6.2-astra")
	b := supplierTagFixture(t, db, user.UserID, "old", "gpt-6.2-astra")
	supplierTagFixture(t, db, 1721, "foreign", "gpt-6.2-astra")
	put := func(body string) *httptest.ResponseRecorder {
		return supplierSessionCall(t.Context(), user, common.RoleChannelAdminUser, SupplierEditTagChannels, http.MethodPut, 0, body, "")
	}
	require.Equal(t, 404, put(`{"tag":"foreign","weight":10}`).Code)
	require.NoError(t, db.Model(b).Update("header_override", `{"X-Protected":"secret-platform"}`).Error)
	rejected := put(`{"tag":"old","new_tag":"new","header_override":""}`)
	require.Contains(t, rejected.Body.String(), `"success":false`)
	assert.NotContains(t, rejected.Body.String(), "secret-platform")
	var unchanged model.Channel
	require.NoError(t, db.Take(&unchanged, a.Id).Error)
	require.Equal(t, "old", unchanged.GetTag())
	require.NoError(t, db.Model(b).Update("header_override", nil).Error)
	for _, body := range []string{
		`{"tag":"old"}`, `{"tag":" ","weight":10}`, `{"tag":"old","weight":10} {}`,
		`{"tag":"old","tag":"old","weight":10}`, `{"tag":"old","new_tag":"bad\nname"}`,
		`{"tag":"old","weight":null}`, `{"tag":"old","weight":0}`, `{"tag":"old","weight":301}`,
		`{"tag":"old","priority":null,"weight":10}`, `{"tag":"old","priority":2}`, `{"tag":"old","priority":0.5}`,
		`{"tag":"old","groups":"other"}`, `{"tag":"old","groups":"default,default"}`, `{"tag":"old","groups":""}`,
		`{"tag":"old","models":" , "}`, `{"tag":"old","models":"unpriced-model"}`,
		`{"tag":"old","model_mapping":"{\"missing\":\"alias\"}"}`,
		`{"tag":"old","header_override":"{\"Host\":\"bad\"}"}`, `{"tag":"old","param_override":"{\"messages\":[]}" }`,
		`{"tag":"old","owner_user_id":1721,"weight":10}`, `{"tag":"old","status":1,"weight":10}`,
	} {
		require.Contains(t, put(body).Body.String(), `"success":false`, body)
	}
	for _, change := range []map[string]any{
		{"base_url": "https://8.8.8.8", "status": common.ChannelStatusManuallyDisabled},
		{"base_url": "https://1.1.1.1", "platform_blocked": true, "status": common.ChannelStatusEnabled},
	} {
		require.NoError(t, db.Model(b).Updates(change).Error)
		body := put(`{"tag":"old","new_tag":"new","priority":0,"weight":27}`).Body.String()
		require.Contains(t, body, `"success":false`)
		if change["platform_blocked"] == true {
			assert.Contains(t, body, supplierPlatformBlocked)
		}
	}
	require.NoError(t, db.Model(b).Update("platform_blocked", false).Error)
	require.NoError(t, db.Model(&model.SupplierGrant{}).Where("owner_user_id = ?", user.UserID).Update("enabled", false).Error)
	require.Contains(t, put(`{"tag":"old","weight":27}`).Body.String(), `"success":false`)
	require.NoError(t, db.Model(&model.SupplierGrant{}).Where("owner_user_id = ?", user.UserID).Update("enabled", true).Error)
	// Fail the final sync insert after all channel, ability and audit writes.
	syncAttempted := false
	err := db.Callback().Create().Before("gorm:create").Register("test:tag_sync_failure", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*model.SystemTask); ok {
			syncAttempted = true
			tx.AddError(errors.New("secret-database-error"))
		}
	})
	require.NoError(t, err)
	result := put(`{"tag":"old","new_tag":"new","priority":0,"weight":27}`).Body.String()
	require.True(t, syncAttempted)
	require.Contains(t, result, `"success":false`)
	assert.NotContains(t, result, "secret-")
	for _, original := range []*model.Channel{a, b} {
		var current model.Channel
		require.NoError(t, db.Take(&current, original.Id).Error)
		assert.Equal(t, original.OtherInfo, current.OtherInfo)
		assert.Equal(t, original.GetTag(), current.GetTag())
		assert.Equal(t, original.GetWeight(), current.GetWeight())
		var ab model.Ability
		require.NoError(t, db.Where("channel_id = ?", original.Id).Take(&ab).Error)
		assert.Equal(t, "old", *ab.Tag)
		assert.EqualValues(t, 21, ab.Weight)
	}
	for _, table := range []any{&model.AuditLog{}, &model.SupplierShareGain{}, &model.SystemTask{}} {
		var n int64
		require.NoError(t, db.Model(table).Count(&n).Error)
		assert.Zero(t, n)
	}
}

func TestSupplierTagEditConflicts(t *testing.T) {
	db, user := setupSupplierDirect(t)
	a := supplierTagFixture(t, db, user.UserID, "old", "gpt-6.2-astra")
	b := supplierTagFixture(t, db, user.UserID, "elsewhere", "gpt-6.2-astra")
	for _, change := range []func() error{
		func() error { return db.Model(b).Update("tag", "old").Error },
		func() error { return db.Model(b).Update("tag", "elsewhere").Error },
		func() error { return db.Model(a).Update("other_info", `{"supplier_config_version":"8"}`).Error },
		func() error {
			return db.Model(&model.SupplierGrant{}).Where("owner_user_id = ?", user.UserID).Update("revision", 2).Error
		},
	} {
		supplierSessionCall(t.Context(), user, common.RoleChannelAdminUser, func(c *gin.Context) {
			var edit supplierTagEdit
			require.NoError(t, edit.prepare(c))
			require.NoError(t, change())
			changed, err := edit.commit(c)
			require.ErrorIs(t, err, model.ErrChannelWeightConflict)
			assert.False(t, changed)
		}, http.MethodPut, 0, `{"tag":"old","weight":10}`, "")
	}
	require.NoError(t, db.Model(&model.UserSession{}).Where("sid = ?", user.SessionID).Update("expires_at", 1).Error)
	w := supplierSessionCall(t.Context(), user, common.RoleChannelAdminUser, SupplierEditTagChannels, http.MethodPut, 0, `{"tag":"old","weight":10}`, "")
	assert.Contains(t, w.Body.String(), `"success":false`)
	var row model.Channel
	require.NoError(t, db.Take(&row, a.Id).Error)
	assert.Equal(t, a.GetWeight(), row.GetWeight())
}

func TestSupplierTagEditUnassignedDraft(t *testing.T) {
	db, user := setupSupplierDirect(t)
	require.NoError(t, db.Where("owner_user_id = ?", user.UserID).Delete(&model.SupplierGrant{}).Error)
	draft := supplierTagFixture(t, db, user.UserID, "draft", "gpt-6.2-astra")
	require.NoError(t, db.Model(draft).Updates(map[string]any{"group": "", "weight": 0, "owned_approved_at": 0, "status": common.ChannelStatusManuallyDisabled}).Error)
	put := func(body string, success bool) {
		t.Helper()
		rec := supplierSessionCall(t.Context(), user, common.RoleChannelAdminUser, SupplierEditTagChannels, http.MethodPut, 0, body, "")
		supplierWriteResult(t, rec, success)
	}
	put(`{"tag":"draft","groups":"default","weight":1}`, false)
	put(`{"tag":"draft","groups":"default"}`, false)
	put(`{"tag":"draft","priority":0,"models":"new-model","new_tag":"paused"}`, true)
	var row model.Channel
	require.NoError(t, db.Take(&row, draft.Id).Error)
	assert.Equal(t, "paused", row.GetTag())
	assert.Equal(t, "new-model", row.Models)
	assert.Zero(t, row.GetPriority())
	assert.Empty(t, row.Group)
	assert.Zero(t, row.GetWeight())
	assert.Zero(t, row.OwnedApprovedAt)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, row.Status)
	var count int64
	require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", draft.Id).Count(&count).Error)
	assert.Zero(t, count)
}
