package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type admissionTestTransport func(*http.Request) (*http.Response, error)

func (rt admissionTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

func ownedConfigFixture(t *testing.T, probe ...http.RoundTripper) (*gorm.DB, *gin.Engine) {
	t.Helper()
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.AuditLog{}, &model.SystemTask{}))
	for _, owner := range []int{21, 22} {
		require.NoError(t, db.Create(&model.User{Id: owner, AffCode: strconv.Itoa(owner), Username: fmt.Sprintf("channel-owner-%d", owner), Role: common.RoleChannelAdminUser, Status: common.UserStatusEnabled}).Error)
	}
	router := gin.New()
	var upstream http.RoundTripper = admissionTestTransport(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"role":"assistant","content":"Hi"}}]}`))}, nil
	})
	if len(probe) > 0 {
		upstream = probe[0]
	}
	router.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), OwnedProbeTransportKey{}, upstream))
		id, _ := strconv.Atoi(c.GetHeader("test-owner"))
		c.Set("id", id)
		c.Set("role", common.RoleChannelAdminUser)
		c.Set("username", fmt.Sprintf("channel-owner-%d", id))
		c.Next()
	})
	router.POST("/", CreateOwnedChannel)
	router.GET("/", GetOwnedChannels)
	router.PATCH("/:id", UpdateOwnedChannel)
	router.POST("/:id/status", SetOwnedChannelStatus)
	router.PATCH("/:id/keys", UpdateOwnedChannelKeys)
	return db, router
}

func ownedConfigRequest(router *gin.Engine, method, path string, owner int, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("test-owner", strconv.Itoa(owner))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec
}

func TestOwnedChannelConfigAndAudit(t *testing.T) {
	db, router := ownedConfigFixture(t)
	const create = `{"name":"owner%one","base_url":"https://1.1.1.1","keys":"private-sentinel-key","models":"alpha, beta,alpha","group":"default","priority":99,"weight":99}`
	created := ownedConfigRequest(router, "POST", "/", 21, create)
	require.Contains(t, created.Body.String(), `"success":true`)
	var channel model.Channel
	require.NoError(t, db.Where("owner_user_id = ?", 21).Take(&channel).Error)
	assert.Empty(t, channel.Group)
	assert.Equal(t, 0, channel.GetWeight())
	assert.Equal(t, int64(0), channel.GetPriority())
	assert.Equal(t, "alpha,beta", channel.Models)
	path := "/" + strconv.Itoa(channel.Id)
	enable := ownedConfigRequest(router, "POST", path+"/status", 21, `{"status":1}`)
	require.Contains(t, enable.Body.String(), `"success":true`)
	var count int64
	require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", channel.Id).Count(&count).Error)
	assert.Zero(t, count)
	assert.Contains(t, ownedConfigRequest(router, "GET", "/?name=%25one", 21, "").Body.String(), "owner%one")
	assert.NotContains(t, ownedConfigRequest(router, "GET", "/?name=%25one", 22, "").Body.String(), "owner%one")
	assert.Equal(t, 404, ownedConfigRequest(router, "PATCH", path, 22, `{"name":"not yours"}`).Code)
	assert.Contains(t, ownedConfigRequest(router, "PATCH", path, 21, `{"base_url":"https://8.8.8.8"}`).Body.String(), `"success":false`)
	assert.Contains(t, ownedConfigRequest(router, "PATCH", path, 21, `{"base_url":"https://8.8.8.8","type":1,"keys":"private-sentinel-key"}`).Body.String(), `"success":false`)
	require.NoError(t, db.Model(&channel).UpdateColumn("header_override", `{"Authorization":"platform-private"}`).Error)
	change := `{"base_url":"https://8.8.8.8","type":1,"keys":"replacement-secret-key","models":"gamma","name":"new"}`
	assert.Contains(t, ownedConfigRequest(router, "PATCH", path, 21, change).Body.String(), `"success":false`)
	require.NoError(t, db.Model(&channel).UpdateColumn("header_override", nil).Error)
	assert.Contains(t, ownedConfigRequest(router, "PATCH", path, 21, change).Body.String(), `"success":true`)
	stale := ownedConfigRequest(router, "PATCH", path+"/keys", 21, `{"action":"append","keys":"fresh-extra-key","expected_base_url":"https://1.1.1.1","expected_type":1}`)
	assert.Contains(t, stale.Body.String(), `"success":false`)
	missing := ownedConfigRequest(router, "PATCH", path+"/keys", 21, `{"action":"append","keys":"fresh-extra-key"}`)
	assert.Contains(t, missing.Body.String(), `"success":false`)
	require.NoError(t, db.Model(&channel).Updates(map[string]any{"platform_blocked": true, "status": common.ChannelStatusManuallyDisabled}).Error)
	assert.Contains(t, ownedConfigRequest(router, "POST", path+"/status", 21, `{"status":1}`).Body.String(), `"success":false`)
	history, total, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: channel.Id}, 0, 20, common.RoleRootUser)
	require.NoError(t, err)
	require.EqualValues(t, 3, total)
	data, err := common.Marshal(history[0].Other.RootInfo)
	require.NoError(t, err)
	assert.Contains(t, string(data), "https://8.8.8.8")
	assert.Contains(t, string(data), "https://1.1.1.1")
	assert.NotContains(t, string(data), "private-sentinel-key")
	assert.NotContains(t, string(data), "replacement-secret-key")
	assert.NotContains(t, string(data), "platform-private")
	_, _, err = model.GetAuditLogs(model.AuditLogFilter{ChannelID: channel.Id}, 0, 10, common.RoleAdminUser)
	assert.Error(t, err)
}

func TestOwnedChannelLimitAndConcurrency(t *testing.T) {
	t.Setenv("OWNED_CHANNEL_LIMIT", "2")
	db, router := ownedConfigFixture(t)
	var wg sync.WaitGroup
	results := make(chan string, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- ownedConfigRequest(router, "POST", "/", 21, fmt.Sprintf(`{"name":"c%d","keys":"test-key","models":"alpha","base_url":"https://1.1.1.1"}`, i)).Body.String()
		}()
	}
	wg.Wait()
	close(results)
	successful := 0
	for result := range results {
		if strings.Contains(result, `"success":true`) {
			successful++
		}
	}
	assert.Equal(t, 2, successful)
	var count int64
	require.NoError(t, db.Model(&model.Channel{}).Where("owner_user_id = ?", 21).Count(&count).Error)
	assert.EqualValues(t, 2, count)
	_, err := parseOwnedChannelKeys(strings.Repeat("x", 513))
	assert.Error(t, err)
	names := make([]string, 101)
	for i := range names {
		names[i] = fmt.Sprintf("m%d", i)
	}
	_, err = model.NormalizeOwnedChannelModels(strings.Join(names, ","))
	assert.Error(t, err)
	assert.Contains(t, ownedConfigRequest(router, "POST", "/", 22, `{"name":"other","keys":"test-key","base_url":"https://1.1.1.1"}`).Body.String(), `"success":true`)
}

func TestOwnedChannelAuditFailureRollsBack(t *testing.T) {
	for _, separate := range []string{"0", "1"} {
		t.Run("independent="+separate, func(t *testing.T) {
			t.Setenv("TEST_MANAGE_USER_SEPARATE_LOG_DB", separate)
			db, router := ownedConfigFixture(t)
			const create = `{"name":"owned","base_url":"https://1.1.1.1","keys":"test-key","models":"alpha"}`
			require.Contains(t, ownedConfigRequest(router, "POST", "/", 21, create).Body.String(), `"success":true`)
			var channel model.Channel
			require.NoError(t, db.Where("owner_user_id = ?", 21).Take(&channel).Error)
			const callback = "owned:test:fail:audit"
			require.NoError(t, model.LOG_DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "audit_logs" {
					tx.AddError(errors.New("injected audit database failure"))
				}
			}))
			t.Cleanup(func() { model.LOG_DB.Callback().Create().Remove(callback) })
			res := ownedConfigRequest(router, "PATCH", "/"+strconv.Itoa(channel.Id), 21, `{"base_url":"https://8.8.8.8","type":1,"keys":"other-key","models":"beta"}`)
			require.Contains(t, res.Body.String(), `"success":false`)
			var current model.Channel
			require.NoError(t, db.Take(&current, channel.Id).Error)
			assert.Equal(t, "https://1.1.1.1", *current.BaseURL)
			assert.Equal(t, "test-key", current.Key)
			assert.Equal(t, "alpha", current.Models)
			history, total, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: channel.Id}, 0, 5, common.RoleRootUser)
			require.NoError(t, err)
			require.EqualValues(t, 1, total)
			assert.Equal(t, "channel.create", history[0].Action)
		})
	}
}

func TestOwnedChannelIndependentReceiptIsNotACommittedMutation(t *testing.T) {
	t.Setenv("TEST_MANAGE_USER_SEPARATE_LOG_DB", "1")
	db, _ := ownedConfigFixture(t)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("PATCH", "/owned", nil)
	c.Set("id", 21)
	c.Set("username", "owner")
	c.Set("role", common.RoleChannelAdminUser)
	injected := errors.New("late main transaction failure")
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := writeOwnedAudit(c, tx, &model.Channel{Id: 999, OwnerUserID: 21}, "channel.update", "edit", nil, model.AuditFields{"name": "proposed"}); err != nil {
			return err
		}
		return injected
	})
	require.ErrorIs(t, err, injected)
	_, total, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: 999}, 0, 10, common.RoleRootUser)
	require.NoError(t, err)
	assert.Zero(t, total)
	var receipt model.AuditLog
	require.NoError(t, model.LOG_DB.Where("channel_id = ?", 999).First(&receipt).Error)
	assert.Equal(t, "channel.audit_receipt", receipt.Action)
}

func TestOwnedPlatformCredentialAndRoutingCommitTogether(t *testing.T) {
	db, router := ownedConfigFixture(t)
	router.PUT("/platform", func(c *gin.Context) {
		c.Set("role", common.RoleRootUser)
		UpdateChannel(c)
	})
	const initial = `{"name":"owned","base_url":"https://1.1.1.1","keys":"initial-private-key","models":"alpha"}`
	require.Contains(t, ownedConfigRequest(router, "POST", "/", 21, initial).Body.String(), `"success":true`)
	var channel model.Channel
	require.NoError(t, db.Where("owner_user_id = ?", 21).Take(&channel).Error)
	unsetDestination := fmt.Sprintf(`{"id":%d,"base_url":null}`, channel.Id)
	require.Contains(t, ownedConfigRequest(router, "PUT", "/platform", 21, unsetDestination).Body.String(), `"success":false`)
	require.Contains(t, ownedConfigRequest(router, "POST", "/"+strconv.Itoa(channel.Id)+"/status", 21, `{"status":1}`).Body.String(), `"success":true`)
	groupOnly := fmt.Sprintf(`{"id":%d,"group":"assigned"}`, channel.Id)
	require.Contains(t, ownedConfigRequest(router, "PUT", "/platform", 21, groupOnly).Body.String(), `"success":true`)
	var active int64
	require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ? AND enabled = ?", channel.Id, true).Count(&active).Error)
	assert.Zero(t, active)
	body := fmt.Sprintf(`{"id":%d,"group":"approved","weight":8,"models":"beta","base_url":"https://8.8.8.8","key":"replacement-private-key"}`, channel.Id)
	const hook = "owned:test:fail:ability"
	injected := errors.New("injected ability error")
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register(hook, func(tx *gorm.DB) {
		if tx.Statement.Table == "abilities" {
			tx.AddError(injected)
		}
	}))
	require.Contains(t, ownedConfigRequest(router, "PUT", "/platform", 21, body).Body.String(), `"success":false`)
	require.NoError(t, db.Callback().Create().Remove(hook))
	var stored model.Channel
	require.NoError(t, db.Take(&stored, channel.Id).Error)
	assert.Equal(t, channel.Key, stored.Key)
	assert.Equal(t, channel.GetBaseURL(), stored.GetBaseURL())
	assert.Equal(t, "assigned", stored.Group)
	assert.Zero(t, stored.GetWeight())
	assert.Equal(t, "alpha", stored.Models)
	require.Contains(t, ownedConfigRequest(router, "PUT", "/platform", 21, body).Body.String(), `"success":true`)
	require.NoError(t, db.Take(&stored, channel.Id).Error)
	assert.Equal(t, "replacement-private-key", stored.Key)
	assert.Equal(t, "https://8.8.8.8", stored.GetBaseURL())
	assert.Equal(t, "approved", stored.Group)
	assert.Equal(t, 8, stored.GetWeight())
	assert.Equal(t, "beta", stored.Models)
	require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ? AND enabled = ?", channel.Id, true).Count(&active).Error)
	assert.EqualValues(t, 1, active)
	history, _, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: channel.Id}, 0, 1, common.RoleRootUser)
	require.NoError(t, err)
	require.Len(t, history, 1)
	snapshot, err := common.Marshal(history[0].Other.RootInfo)
	require.NoError(t, err)
	assert.Contains(t, string(snapshot), `"weight":0`)
	assert.Contains(t, string(snapshot), `"weight":8`)
}

func TestOwnedRootKeyReadIsFailClosed(t *testing.T) {
	t.Setenv("TEST_MANAGE_USER_SEPARATE_LOG_DB", "1")
	db, router := ownedConfigFixture(t)
	router.POST("/:id/emergency-key", func(c *gin.Context) { c.Set("role", common.RoleRootUser); GetChannelKey(c) })
	require.Contains(t, ownedConfigRequest(router, "POST", "/", 21, `{"name":"owned","base_url":"https://1.1.1.1","keys":"emergency-secret","models":"alpha"}`).Body.String(), `"success":true`)
	var ch model.Channel
	require.NoError(t, db.Take(&ch).Error)
	path := "/" + strconv.Itoa(ch.Id) + "/emergency-key"
	require.Contains(t, ownedConfigRequest(router, "POST", path, 21, "").Body.String(), "emergency-secret")
	logs, _, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: ch.Id}, 0, 10, common.RoleRootUser)
	require.NoError(t, err)
	require.Equal(t, "channel.key_view", logs[0].Action)
	raw, err := common.Marshal(logs)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "emergency-secret")
	const hook = "owned:test:fail:keyread:audit"
	require.NoError(t, model.LOG_DB.Callback().Create().Before("gorm:create").Register(hook, func(tx *gorm.DB) {
		if tx.Statement.Table == "audit_logs" {
			tx.AddError(errors.New("injected receipt failure"))
		}
	}))
	t.Cleanup(func() { model.LOG_DB.Callback().Create().Remove(hook) })
	response := ownedConfigRequest(router, "POST", path, 21, "")
	assert.Contains(t, response.Body.String(), `"success":false`)
	assert.NotContains(t, response.Body.String(), "emergency-secret")
	logs, _, err = model.GetAuditLogs(model.AuditLogFilter{ChannelID: ch.Id}, 0, 10, common.RoleRootUser)
	require.NoError(t, err)
	assert.Len(t, logs, 2)
}

func TestOwnedChannelRedactsLegacyURLCredentials(t *testing.T) {
	db, router := ownedConfigFixture(t)
	raw := "https://legacy:private-sentinel@supplied.example/path?token=private"
	existing := model.Channel{OwnerUserID: 21, Name: "legacy", Type: 1, Status: 2, BaseURL: &raw, Key: "legacy-key-for-test", Models: "m"}
	require.NoError(t, db.Create(&existing).Error)
	response := ownedConfigRequest(router, "GET", "/", 21, "")
	require.Contains(t, response.Body.String(), `"success":true`)
	assert.NotContains(t, response.Body.String(), "private-sentinel")
	assert.NotContains(t, response.Body.String(), "token=private")
	blocked := ownedConfigRequest(router, "POST", "/"+strconv.Itoa(existing.Id)+"/status", 21, `{"status":1}`)
	require.Contains(t, blocked.Body.String(), `"success":false`)
	patch := ownedConfigRequest(router, "PATCH", "/"+strconv.Itoa(existing.Id), 21, `{"base_url":"https://1.1.1.1","type":1,"keys":"replacement-test-key"}`)
	require.Contains(t, patch.Body.String(), `"success":true`)
	history, _, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: existing.Id}, 0, 10, common.RoleRootUser)
	require.NoError(t, err)
	payload, err := common.Marshal(history[0].Other.RootInfo)
	require.NoError(t, err)
	assert.Contains(t, string(payload), "redacted legacy URL")
	assert.NotContains(t, string(payload), "private-sentinel")
}

func TestOwnedPlatformKeyWritesAreAudited(t *testing.T) {
	db, router := ownedConfigFixture(t)
	router.POST("/platformkeys", func(c *gin.Context) { c.Set("role", common.RoleRootUser); ManageMultiKeys(c) })
	require.Contains(t, ownedConfigRequest(router, "POST", "/", 21, `{"name":"platformkeys","base_url":"https://1.1.1.1","keys":"tiny-key\nsecond-fixture-key","models":"alpha"}`).Body.String(), `"success":true`)
	var channel model.Channel
	require.NoError(t, db.Take(&channel).Error)
	call := func(action string) string {
		return ownedConfigRequest(router, "POST", "/platformkeys", 21, fmt.Sprintf(`{"channel_id":%d,"action":%q,"key_index":0}`, channel.Id, action)).Body.String()
	}
	view := call("get_key_status")
	require.Contains(t, view, `"success":true`)
	require.NotContains(t, view, "tiny-key")
	require.NotContains(t, view, "second-fixt")
	require.Contains(t, call("disable_key"), `"success":true`)
	require.Contains(t, call("delete_key"), `"success":true`)
	require.Contains(t, call("delete_key"), `"success":false`)
	require.NoError(t, db.Take(&channel).Error)
	channel.ChannelInfo.MultiKeyStatusList = map[int]int{0: common.ChannelStatusAutoDisabled}
	require.NoError(t, db.Model(&channel).UpdateColumn("channel_info", channel.ChannelInfo).Error)
	require.Contains(t, call("delete_disabled_keys"), `"success":false`)
	history, total, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: channel.Id}, 0, 10, common.RoleRootUser)
	require.NoError(t, err)
	require.EqualValues(t, 3, total)
	assert.Equal(t, json.RawMessage(`"delete_key"`), history[0].Other.Op.Params["action"])
	assert.Equal(t, json.RawMessage(`"disable_key"`), history[1].Other.Op.Params["action"])
}

func TestOwnedPlatformDeleteRetainsTerminalAudit(t *testing.T) {
	t.Setenv("TEST_MANAGE_USER_SEPARATE_LOG_DB", "1")
	db, router := ownedConfigFixture(t)
	router.DELETE("/platform/:id", func(c *gin.Context) { c.Set("role", common.RoleRootUser); DeleteChannel(c) })
	router.POST("/platform/batch", func(c *gin.Context) { c.Set("role", common.RoleRootUser); DeleteChannelBatch(c) })
	create := func(name string) int {
		t.Helper()
		input := fmt.Sprintf(`{"name":%q,"base_url":"https://1.1.1.1","keys":"test-fixture-key","models":"alpha"}`, name)
		require.Contains(t, ownedConfigRequest(router, "POST", "/", 21, input).Body.String(), `"success":true`)
		var channel model.Channel
		require.NoError(t, db.Where("name = ?", name).Take(&channel).Error)
		return channel.Id
	}
	single := create("t1")
	first, second := create("t2"), create("t3")
	ids := fmt.Sprintf(`{"ids":[%d,%d]}`, second, first)
	hook := "owned:test:deny-second-delete-receipt"
	require.NoError(t, model.LOG_DB.Callback().Create().Before("gorm:create").Register(hook, func(tx *gorm.DB) {
		if receipt, ok := tx.Statement.Dest.(*model.AuditLog); ok && receipt.ChannelID == second && receipt.Action == "channel.audit_receipt" {
			tx.AddError(errors.New("injected delete audit failure"))
		}
	}))
	require.Contains(t, ownedConfigRequest(router, "POST", "/platform/batch", 21, ids).Body.String(), `"success":false`)
	require.NoError(t, model.LOG_DB.Callback().Create().Remove(hook))
	var count int64
	require.NoError(t, db.Model(&model.Channel{}).Where("id IN ?", []int{first, second}).Count(&count).Error)
	require.EqualValues(t, 2, count)
	for _, id := range []int{first, second} {
		_, total, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: id}, 0, 10, common.RoleRootUser)
		require.NoError(t, err)
		require.EqualValues(t, 1, total)
	}
	require.Contains(t, ownedConfigRequest(router, "DELETE", "/platform/"+strconv.Itoa(single), 21, "").Body.String(), `"success":true`)
	require.Contains(t, ownedConfigRequest(router, "POST", "/platform/batch", 21, ids).Body.String(), `"success":true`)
	for _, id := range []int{single, first, second} {
		require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", id).Count(&count).Error)
		require.Zero(t, count)
		history, total, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: id}, 0, 10, common.RoleRootUser)
		require.NoError(t, err)
		require.EqualValues(t, 2, total)
		assert.Equal(t, "channel.delete", history[0].Action)
		assert.Equal(t, json.RawMessage("null"), history[0].Other.RootInfo["after"])
		assert.NotEmpty(t, history[0].Other.RootInfo["before"])
	}
}

func TestOwnedAdmissionRejectsUnverifiedAndStaleCandidates(t *testing.T) {
	var duringProbe func()
	var upstreamStatus = http.StatusUnauthorized
	db, router := ownedConfigFixture(t, admissionTestTransport(func(req *http.Request) (*http.Response, error) {
		if duringProbe != nil {
			duringProbe()
		}
		return &http.Response{StatusCode: upstreamStatus, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"role":"assistant","content":"Hi"}}]}`))}, nil
	}))
	router.PUT("/platform", func(c *gin.Context) { c.Set("role", common.RoleRootUser); UpdateChannel(c) })
	require.Contains(t, ownedConfigRequest(router, "POST", "/", 21, `{"name":"draft","keys":"first","models":"model-a","base_url":"https://1.1.1.1"}`).Body.String(), `"success":true`)
	var ch model.Channel
	require.NoError(t, db.Where("name = ?", "draft").Take(&ch).Error)
	approve := fmt.Sprintf(`{"id":%d,"group":"production","weight":5}`, ch.Id)
	submit := func(body string, ok bool) {
		t.Helper()
		require.Contains(t, ownedConfigRequest(router, "PUT", "/platform", 21, body).Body.String(), fmt.Sprintf(`"success":%t`, ok))
	}
	submit(approve, false)
	upstreamStatus = http.StatusOK
	duringProbe = func() {
		require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", ch.Id).Update("key", "concurrent-rotation").Error)
	}
	submit(approve, false)
	require.NoError(t, db.Take(&ch, ch.Id).Error)
	assert.Zero(t, ch.OwnedApprovedAt)
	assert.Empty(t, ch.Group)
	assert.Equal(t, "concurrent-rotation", ch.Key)
	duringProbe = nil
	submit(approve, true)
	require.NoError(t, db.Take(&ch, ch.Id).Error)
	approvedAt := ch.OwnedApprovedAt
	require.Positive(t, approvedAt)
	submit(fmt.Sprintf(`{"id":%d,"group":"","weight":0}`, ch.Id), true)
	require.NoError(t, db.Take(&ch, ch.Id).Error)
	assert.Equal(t, approvedAt, ch.OwnedApprovedAt)
	path := "/" + strconv.Itoa(ch.Id)
	require.Contains(t, ownedConfigRequest(router, "PATCH", path, 21, `{"models":"not-approved"}`).Body.String(), `"success":false`)
	require.Contains(t, ownedConfigRequest(router, "PATCH", path, 21, `{"name":"also-locked"}`).Body.String(), `"success":false`)
}
