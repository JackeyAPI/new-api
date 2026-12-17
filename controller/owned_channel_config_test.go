package controller

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/vertex"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type admissionTestTransport func(*http.Request) (*http.Response, error)

func (rt admissionTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

type ownedFixtureDNS struct{}

func (ownedFixtureDNS) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	switch host {
	case "bedrock-runtime.us-east-1.amazonaws.com", "bedrock-mantle.us-east-1.api.aws", "aiplatform.googleapis.com":
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	default:
		return net.DefaultResolver.LookupIPAddr(ctx, host)
	}
}

func ownedConfigFixture(t *testing.T, probe ...http.RoundTripper) (*gorm.DB, *gin.Engine) {
	t.Helper()
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.AuditLog{}, &model.SystemTask{}))
	for _, owner := range []int{21, 22} {
		require.NoError(t, db.Create(&model.User{Id: owner, AffCode: strconv.Itoa(owner), Username: fmt.Sprintf("channel-owner-%d", owner), Role: common.RoleChannelAdminUser, Status: common.UserStatusEnabled}).Error)
		seedSupplierSession(t, db, owner)
	}
	router := gin.New()
	var upstream http.RoundTripper = admissionTestTransport(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"role":"assistant","content":"Hi"}}]}`))}, nil
	})
	if len(probe) > 0 {
		upstream = probe[0]
	}
	router.Use(func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), OwnedProbeTransportKey{}, upstream)
		c.Request = c.Request.WithContext(service.WithOwnedChannelTestDNS(ctx, ownedFixtureDNS{}))
		id, _ := strconv.Atoi(c.GetHeader("test-owner"))
		c.Set("id", id)
		setSupplierSession(c, id)
		c.Set("role", common.RoleChannelAdminUser)
		c.Set("username", fmt.Sprintf("channel-owner-%d", id))
		c.Next()
	})
	router.POST("/", CreateOwnedChannel)
	router.GET("/", GetOwnedChannels)
	router.GET("/api/audit/self", GetAuditLogs)
	router.POST("/fetch_models", FetchOwnedChannelModels)
	router.POST("/:id/test", TestOwnedChannelConnectivity)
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
	const create = `{"name":"owner%one","base_url":"https://1.1.1.1","keys":"private-sentinel-key","models":"alpha, beta,alpha","group":"default","priority":0,"weight":99}`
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
	require.Contains(t, enable.Body.String(), `"success":false`)
	var count int64
	require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", channel.Id).Count(&count).Error)
	assert.Zero(t, count)
	assert.Contains(t, ownedConfigRequest(router, "GET", "/?name=%25one", 21, "").Body.String(), "owner%one")
	assert.NotContains(t, ownedConfigRequest(router, "GET", "/?name=%25one", 22, "").Body.String(), "owner%one")
	assert.Equal(t, 404, ownedConfigRequest(router, "PATCH", path, 22, `{"name":"not yours"}`).Code)
	// An unproven legacy key cannot be redirected; retyping the key constitutes a replacement.
	require.NoError(t, db.Model(&channel).UpdateColumn("other_info", "{}").Error)
	assert.Contains(t, ownedConfigRequest(router, "PATCH", path, 21, `{"base_url":"https://8.8.8.8"}`).Body.String(), `"success":false`)
	assert.Contains(t, ownedConfigRequest(router, "PATCH", path, 21, `{"base_url":"https://8.8.8.8","type":1,"keys":"private-sentinel-key","key_mode":"append"}`).Body.String(), `"success":false`)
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
	require.EqualValues(t, 2, total)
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

func TestOwnedChannelConcurrentCreateWithoutOwnerLimit(t *testing.T) {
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
	assert.Equal(t, 8, successful)
	var count int64
	require.NoError(t, db.Model(&model.Channel{}).Where("owner_user_id = ?", 21).Count(&count).Error)
	assert.EqualValues(t, 8, count)
	_, err := parseOwnedChannelKeys(strings.Repeat("x", 513))
	assert.Error(t, err)
	names := make([]string, 101)
	for i := range names {
		names[i] = fmt.Sprintf("m%d", i)
	}
	_, err = model.NormalizeOwnedChannelModels(strings.Join(names, ","))
	assert.NoError(t, err)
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
	// Old platform-assigned drafts may carry enabled status without an assignment.
	require.NoError(t, db.Model(&channel).Update("status", common.ChannelStatusEnabled).Error)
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
	for _, org := range []string{"org-platform", "org-updated", ""} {
		payload := fmt.Sprintf(`{"id":%d,"openai_organization":%q}`, channel.Id, org)
		reply := ownedConfigRequest(router, "PUT", "/platform", 21, payload)
		require.Contains(t, reply.Body.String(), `"success":true`)
		var got model.Channel
		require.NoError(t, db.Take(&got, channel.Id).Error)
		require.NotNil(t, got.OpenAIOrganization)
		assert.Equal(t, org, *got.OpenAIOrganization)
		history, _, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: channel.Id}, 0, 1, common.RoleRootUser)
		require.NoError(t, err)
		require.Len(t, history, 1)
		raw, err := common.Marshal(history[0].Other.RootInfo)
		require.NoError(t, err)
		assert.Contains(t, string(raw), "openai_organization_ref")
		if org != "" {
			assert.Contains(t, string(raw), supplierProof(&got, "audit_org", org))
			assert.NotContains(t, string(raw), org)
		}
	}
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
	require.Contains(t, ownedConfigRequest(router, "PATCH", path, 21, `{"name":"renamed-only"}`).Body.String(), `"success":true`)
}

func TestOwnedChannelBatchDraftCreation(t *testing.T) {
	db, router := ownedConfigFixture(t)
	t.Setenv("OWNED_CHANNEL_LIMIT", "3")
	create := func(owner int, mode, strategy, keys string) string {
		body := fmt.Sprintf(`{"name":"Supplier batch","mode":%q,"key_strategy":%q,"keys":%q,"models":"alpha","base_url":"https://1.1.1.1"}`, mode, strategy, keys)
		return ownedConfigRequest(router, "POST", "/", owner, body).Body.String()
	}
	assert.Contains(t, create(21, "batch", "", "first-credential\nsecond-credential"), `"success":true`)
	assert.Contains(t, create(21, "batch", "", "third-credential\nfourth-credential"), `"success":true`)
	assert.Contains(t, create(22, "multi_to_single", "polling", "first-credential\nsecond-credential"), `"success":true`)
	var rows []model.Channel
	require.NoError(t, db.Order("id").Find(&rows).Error)
	require.Len(t, rows, 5)
	assert.Equal(t, "Supplier batch (1)", rows[0].Name)
	assert.Equal(t, "Supplier batch (2)", rows[1].Name)
	assert.Equal(t, []string{"first-credential"}, rows[0].GetKeys())
	assert.Equal(t, []string{"second-credential"}, rows[1].GetKeys())
	assert.Equal(t, []string{"first-credential", "second-credential"}, rows[4].GetKeys())
	assert.Equal(t, constant.MultiKeyModePolling, rows[4].ChannelInfo.MultiKeyMode)
	var abilities int64
	require.NoError(t, db.Model(&model.Ability{}).Count(&abilities).Error)
	assert.Zero(t, abilities)
	for _, row := range rows {
		assert.Empty(t, row.Group)
		assert.Zero(t, row.GetWeight())
		assert.Equal(t, common.ChannelStatusManuallyDisabled, row.Status)
		var event model.AuditLog
		require.NoError(t, db.Where("channel_id = ? AND action = ?", row.Id, "channel.create").Take(&event).Error)
		encoded, err := common.Marshal(event)
		require.NoError(t, err)
		assert.NotContains(t, string(encoded), "first-credential")
		assert.NotContains(t, string(encoded), "second-credential")
	}
}

func TestOwnedAdvancedCustomDiscoveryAndRotation(t *testing.T) {
	upstream := admissionTestTransport(func(request *http.Request) (*http.Response, error) {
		status := http.StatusOK
		var item string
		switch request.Method + " " + request.URL.Path {
		case "GET /catalog/models":
			item = `{"data":[{"id":"chat-model"},{"id":"embedding-model"}]}`
		case "POST /relay/chat":
			item = `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`
		case "POST /relay/embeddings":
			item = `{"data":[{"embedding":[0.1]}]}`
		default:
			t.Errorf("unexpected upstream request path %s", request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer initial-fixture-key" && request.Header.Get("Authorization") != "Bearer valid-fixture-key" {
			status = http.StatusUnauthorized
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(item))}, nil
	})
	db, router := ownedConfigFixture(t, upstream)
	const routes = `{"advanced_routes":[{"incoming_path":"/v1/chat/completions","upstream_path":"/relay/chat","models":["chat-model"]},{"incoming_path":"/v1/embeddings","upstream_path":"/relay/embeddings","models":["embedding-model"]},{"incoming_path":"/v1/models","upstream_path":"/catalog/models"}]}`
	const malformed = `{"advanced_routes":[{"incoming_path":"/v1/chat/completions","upstream_path":"/relay/chat","auth":{"type":"header","name":"Authorization","value":"a literal credential"}}]}`
	create := func(config string) string {
		body := `{"name":"Custom supplier","type":58,"keys":"initial-fixture-key","models":"chat-model,embedding-model","base_url":"https://1.1.1.1","advanced_custom":` + config + `}`
		return ownedConfigRequest(router, "POST", "/", 21, body).Body.String()
	}
	invalid := create(malformed)
	assert.Contains(t, invalid, ownedAdvancedRouteError)
	assert.NotContains(t, invalid, "a literal credential")
	assert.Contains(t, create(routes), `"success":true`)
	var channel model.Channel
	require.NoError(t, db.Where("owner_user_id = ?", 21).Take(&channel).Error)
	dest := "/" + strconv.Itoa(channel.Id)
	fetch := fmt.Sprintf(`{"type":58,"base_url":"https://1.1.1.1","channel_id":%d,"advanced_custom":%s}`, channel.Id, routes)
	result := ownedConfigRequest(router, "POST", "/fetch_models", 21, fetch).Body.String()
	assert.Contains(t, result, `"data":["chat-model","embedding-model"]`)
	moved := strings.Replace(fetch, "/catalog/models", "/catalog/revised", 1)
	assert.Contains(t, ownedConfigRequest(router, "POST", "/fetch_models", 21, moved).Body.String(), "Changing upstream requires new credentials")
	manualTest := ownedConfigRequest(router, "POST", dest+"/test", 21, `{"models":["chat-model","embedding-model"]}`).Body.String()
	assert.Contains(t, manualTest, `"success":true`)
	assert.Contains(t, manualTest, `"model":"chat-model"`)
	assert.Contains(t, manualTest, `"model":"embedding-model"`)
	assert.NotContains(t, manualTest, `"error":`)
	assert.Contains(t, ownedConfigRequest(router, "POST", dest+"/test", 21, `{"models":["unconfigured-model"]}`).Body.String(), `"success":false`)
	assert.Equal(t, http.StatusNotFound, ownedConfigRequest(router, "POST", dest+"/test", 22, `{"models":["chat-model"]}`).Code)

	require.NoError(t, db.Model(&channel).Update("owned_approved_at", 123).Error)
	rotate := func(key string) string {
		body := fmt.Sprintf(`{"action":"replace","keys":%q,"expected_base_url":"https://1.1.1.1","expected_type":58}`, key)
		return ownedConfigRequest(router, "PATCH", dest+"/keys", 21, body).Body.String()
	}
	assert.Contains(t, rotate("invalid-fixture-key"), `"success":true`)
	require.NoError(t, db.Take(&channel, channel.Id).Error)
	assert.Equal(t, "invalid-fixture-key", channel.Key)
	assert.Contains(t, rotate("valid-fixture-key"), `"success":true`)
	require.NoError(t, db.Take(&channel, channel.Id).Error)
	assert.Equal(t, "valid-fixture-key", channel.Key)
	assert.Contains(t, ownedConfigRequest(router, "PATCH", dest, 21, `{"models":"a-new-model"}`).Body.String(), "requires platform approval")
}

func TestOwnedCloudProviderConnectivity(t *testing.T) {
	const oauthToken = "fixture-oauth-token"
	upstream := admissionTestTransport(func(request *http.Request) (*http.Response, error) {
		status := http.StatusOK
		var result string
		switch request.URL.Host {
		case "1.1.1.1":
			assert.Equal(t, "azure-demo-key", request.Header.Get("api-key"))
			if request.Method == http.MethodGet {
				assert.Equal(t, "/openai/v1/models", request.URL.Path)
				result = `{"data":[{"id":"deployment.v1"}]}`
			} else {
				assert.Equal(t, "/openai/deployments/deployment.v1/chat/completions", request.URL.Path)
				assert.Equal(t, "2025-04-01-preview", request.URL.Query().Get("api-version"))
				result = `{"choices":[{"message":{"role":"assistant","content":"Hi"}}]}`
			}
		case "bedrock-runtime.us-east-1.amazonaws.com", "bedrock-mantle.us-east-1.api.aws":
			if strings.Contains(request.URL.Host, "mantle") {
				assert.Equal(t, "/anthropic/v1/messages", request.URL.Path)
				assert.True(t, strings.HasPrefix(request.Header.Get("Authorization"), "AWS4-HMAC-SHA256"))
			} else {
				assert.True(t, strings.HasSuffix(request.URL.Path, "/invoke"))
				assert.Equal(t, "Bearer bedrock-demo-key", request.Header.Get("Authorization"))
			}
			result = `{"type":"message","role":"assistant","content":[{"text":"Hi"}]}`
		case "www.googleapis.com":
			assert.Equal(t, "/oauth2/v4/token", request.URL.Path)
			assert.NoError(t, request.ParseForm())
			assert.Equal(t, "urn:ietf:params:oauth:grant-type:jwt-bearer", request.Form.Get("grant_type"))
			assert.Len(t, strings.Split(request.Form.Get("assertion"), "."), 3)
			result = `{"access_token":"` + oauthToken + `","expires_in":3600}`
		case "aiplatform.googleapis.com":
			assert.Contains(t, request.URL.Path, "/projects/demo-project/locations/global/publishers/google/models/")
			assert.Empty(t, request.URL.Query().Get("key"))
			if strings.Contains(request.URL.Path, "/v1beta1/") {
				assert.Equal(t, "vertex-demo-key", request.Header.Get("x-goog-api-key"))
			} else {
				assert.Equal(t, "Bearer "+oauthToken, request.Header.Get("Authorization"))
			}
			result = `{"candidates":[{"content":{"parts":[{"text":"Hi"}]}}]}`
		default:
			t.Errorf("unexpected provider host %s", request.URL.Host)
			status = http.StatusBadRequest
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(result)), Request: request}, nil
	})
	db, router := ownedConfigFixture(t, upstream)
	const ownerID = 9239
	require.NoError(t, db.Create(&model.User{Id: ownerID, AffCode: "cloud-fixture", Username: "cloud-fixture-owner", Role: common.RoleChannelAdminUser, Status: common.UserStatusEnabled}).Error)
	seedSupplierSession(t, db, ownerID)
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	encodedKey, err := x509.MarshalPKCS8PrivateKey(privateKey)
	require.NoError(t, err)
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encodedKey})
	account, err := json.Marshal(vertex.Credentials{
		ProjectID: "demo-project", PrivateKeyID: "vertex-demo-key-id",
		ClientEmail: "fixture@demo-project.iam.gserviceaccount.com", PrivateKey: string(privatePEM),
	})
	require.NoError(t, err)
	for _, test := range []struct {
		name, host, model, key, settings string
		channelType                      int
	}{
		{"Azure", "https://1.1.1.1", "deployment.v1", "azure-demo-key", `{"azure_version":"2025-04-01-preview","azure_responses_version":"preview"}`, constant.ChannelTypeAzure},
		{"Bedrock InvokeModel", "", "claude-sonnet-4-6", "bedrock-demo-key|us-east-1", `{"aws_key_type":"api_key","aws_api_type":"invoke_model"}`, constant.ChannelTypeAws},
		{"Bedrock Mantle", "", "claude-sonnet-4-6", "AKIA-DEMO-KEY|demo-secret-key|us-east-1", `{"aws_key_type":"ak_sk","aws_api_type":"mantle"}`, constant.ChannelTypeAws},
		{"Vertex API key", "", "gemini-demo", "vertex-demo-key", `{"vertex_key_type":"api_key","vertex_api_version":"v1beta1","vertex_project_id":"demo-project","vertex_region":"global"}`, constant.ChannelTypeVertexAi},
		{"Vertex service account", "", "gemini-demo", string(account), `{"vertex_key_type":"json","vertex_api_version":"v1","vertex_region":"global"}`, constant.ChannelTypeVertexAi},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Marshal the credentials separately so multiline and JSON keys are
			// encoded exactly as the dashboard sends them.
			key, err := json.Marshal(test.key)
			require.NoError(t, err)
			request := fmt.Sprintf(`{"name":%q,"type":%d,"base_url":%q,"models":%q,"keys":%s,"cloud":%s,"mode":"single"}`,
				test.name, test.channelType, test.host, test.model, key, test.settings)
			response := ownedConfigRequest(router, "POST", "/", ownerID, request)
			require.Contains(t, response.Body.String(), `"success":true`)
			var channel model.Channel
			require.NoError(t, db.Where("name = ?", test.name).Take(&channel).Error)
			assert.Equal(t, test.channelType, channel.Type)
			assert.Empty(t, channel.Group)
			require.NotEmpty(t, channel.GetBaseURL())
			dest := "/" + strconv.Itoa(channel.Id)
			probe := ownedConfigRequest(router, "POST", dest+"/test", ownerID, fmt.Sprintf(`{"models":[%q]}`, test.model)).Body.String()
			assert.Contains(t, probe, `"success":true`)
			assert.NotContains(t, probe, `"error":`)
			if test.channelType == constant.ChannelTypeAzure {
				result := ownedConfigRequest(router, "POST", "/fetch_models", ownerID, fmt.Sprintf(`{"channel_id":%d,"type":%d,"base_url":%q}`, channel.Id, test.channelType, channel.GetBaseURL())).Body.String()
				assert.Contains(t, result, `"data":["deployment.v1"]`)
			}
			var event model.AuditLog
			require.NoError(t, db.Where("channel_id = ? AND action = ?", channel.Id, "channel.create").Take(&event).Error)
			record, err := common.Marshal(event)
			require.NoError(t, err)
			assert.Contains(t, string(record), `"cloud"`)
			assert.NotContains(t, string(record), "PRIVATE KEY")
			assert.NotContains(t, string(record), "demo-secret-key")
			assert.NotContains(t, string(record), "fixture-oauth-token")
			if test.channelType == constant.ChannelTypeAws {
				body := fmt.Sprintf(`{"action":"replace","keys":"new-fixture-key|eu-west-1","expected_base_url":%q,"expected_type":%d}`, channel.GetBaseURL(), channel.Type)
				assert.Contains(t, ownedConfigRequest(router, "PATCH", dest+"/keys", ownerID, body).Body.String(), `"success":false`)
			}
		})
	}
}

func TestOwnedSupplierRevokedWrites(t *testing.T) {
	db, router := ownedConfigFixture(t)
	const payload = `{"name":"fixture","keys":"test-key","models":"alpha","base_url":"https://1.1.1.1"}`
	require.Contains(t, ownedConfigRequest(router, "POST", "/", 21, payload).Body.String(), `"success":true`)
	var ch model.Channel
	require.NoError(t, db.Take(&ch).Error)
	path := "/" + strconv.Itoa(ch.Id)
	router.DELETE("/:id", SupplierDeleteChannel)
	require.NoError(t, db.Model(&model.UserSession{}).Where("user_id = ?", 21).Update("status", model.UserSessionStatusRevoked).Error)
	for _, req := range []struct{ method, path, body string }{
		{"POST", "/", payload}, {"PATCH", path, `{"name":"changed"}`}, {"DELETE", path, ""},
	} {
		response := ownedConfigRequest(router, req.method, req.path, 21, req.body)
		require.Contains(t, response.Body.String(), `"success":false`)
	}
	var remaining []model.Channel
	require.NoError(t, db.Find(&remaining).Error)
	require.Len(t, remaining, 1)
	assert.Equal(t, "fixture", remaining[0].Name)
}

func TestOwnedDraftCannotStartFromStatusOrKey(t *testing.T) {
	db, router := ownedConfigFixture(t)
	ch := model.Channel{
		OwnerUserID: 21, Name: "legacy", Type: constant.ChannelTypeOpenAI, Key: "fixture",
		Status: common.ChannelStatusManuallyDisabled, Group: "default", Weight: new(uint(10)),
		Models: "alpha", BaseURL: new("https://1.1.1.1"),
	}
	require.True(t, ch.HasOwnedRouteAssignment())
	require.NoError(t, db.Create(&ch).Error)
	for _, row := range []map[string]any{
		{"owned_approved_at": 0},
		{"owned_approved_at": 1, "base_url": "https://127.0.0.1"},
		{"base_url": "https://1.1.1.1", "platform_blocked": true},
	} {
		require.NoError(t, db.Model(&ch).Updates(row).Error)
		result := ownedConfigRequest(router, "PATCH", "/"+strconv.Itoa(ch.Id), 21, `{"status":1}`)
		require.Contains(t, result.Body.String(), `"success":false`)
		var saved model.Channel
		require.NoError(t, db.Take(&saved, ch.Id).Error)
		assert.Equal(t, common.ChannelStatusManuallyDisabled, saved.Status)
	}

	ch.ChannelInfo.IsMultiKey = true
	ch.SetOtherInfo(map[string]any{"status_reason": model.ChannelStatusReasonAllKeysDisabled})
	for _, tc := range []struct {
		approved int64
		weight   uint
		blocked  bool
		want     int
	}{
		{0, 10, false, common.ChannelStatusManuallyDisabled},
		{1, 0, false, common.ChannelStatusManuallyDisabled},
		{1, 10, true, common.ChannelStatusManuallyDisabled},
		{1, 10, false, common.ChannelStatusEnabled},
	} {
		ch.OwnedApprovedAt = tc.approved
		ch.Weight = &tc.weight
		ch.PlatformBlocked = tc.blocked
		restoreMultiKeyChannelIfAvailable(&ch)
		require.Equal(t, tc.want, ch.Status)
	}
}

// OwnerUserID == 0 uses the native platform mutation, not the supplier path.
func TestR16PlatformAutoDisabledLastKey(t *testing.T) {
	db, router := ownedConfigFixture(t)
	router.POST("/nativekeys", func(c *gin.Context) { c.Set("role", common.RoleRootUser); ManageMultiKeys(c) })
	ch := model.Channel{Name: "native-auto-disabled", Type: 1, Status: common.ChannelStatusAutoDisabled, Key: "disabled-a\ndisabled-b", Models: "alpha", ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyStatusList: map[int]int{0: common.ChannelStatusAutoDisabled, 1: common.ChannelStatusAutoDisabled}}}
	require.NoError(t, db.Create(&ch).Error)
	call := func() string {
		return ownedConfigRequest(router, "POST", "/nativekeys", 21, fmt.Sprintf(`{"channel_id":%d,"action":"delete_disabled_keys"}`, ch.Id)).Body.String()
	}
	require.Contains(t, call(), `"success":false`)
	var after model.Channel
	require.NoError(t, db.First(&after, ch.Id).Error)
	require.Equal(t, ch.Key, after.Key)
	require.Equal(t, 2, after.ChannelInfo.MultiKeySize)
	delete(ch.ChannelInfo.MultiKeyStatusList, 1)
	require.NoError(t, db.Model(&ch).UpdateColumn("channel_info", ch.ChannelInfo).Error)
	require.Contains(t, call(), `"success":true`)
	require.NoError(t, db.First(&after, ch.Id).Error)
	require.Equal(t, "disabled-b", after.Key)
}
