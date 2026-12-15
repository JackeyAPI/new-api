package controller

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func supplierOpsFixture(t *testing.T, db *gorm.DB, owner int) *model.Channel {
	t.Helper()
	ch := &model.Channel{Name: "fixture", OwnerUserID: owner, Type: constant.ChannelTypeOpenAI, Models: "gpt-5.2", BaseURL: common.GetPointer("https://1.1.1.1"), Key: "secret-" + strconv.Itoa(owner), Status: common.ChannelStatusEnabled, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(100)), Group: "default"}
	require.NoError(t, db.Create(ch).Error)
	return ch
}

func TestSupplierOpsCopy(t *testing.T) {
	db, identity := setupSupplierDirect(t)
	src := supplierOpsFixture(t, db, identity.UserID)
	peer := supplierOpsFixture(t, db, 1721)
	require.NoError(t, db.Model(src).Updates(map[string]any{"test_time": 45, "used_quota": 81, "balance": 99, "param_override": `{"k":"secret-param"}`, "other_info": `{"internal":"secret-server"}`, "model_mapping": `{"gpt-5.2":"safe-alias"}`}).Error)
	copyChannel := func(id int) *httptest.ResponseRecorder {
		return supplierSessionCall(t.Context(), identity, common.RoleChannelAdminUser, SupplierCopyChannel, "POST", id, "", "")
	}
	require.Equal(t, 404, copyChannel(peer.Id).Code)
	id := supplierWriteResult(t, copyChannel(src.Id), true).Data.ID
	require.Positive(t, id)
	var dst model.Channel
	require.NoError(t, db.First(&dst, id).Error)
	assert.Equal(t, src.OwnerUserID, dst.OwnerUserID)
	assert.Equal(t, src.Key, dst.Key)
	assert.Equal(t, "fixture_copy", dst.Name)
	assert.JSONEq(t, `{"gpt-5.2":"safe-alias"}`, dst.GetModelMapping())
	assert.Equal(t, common.ChannelStatusManuallyDisabled, dst.Status)
	assert.Zero(t, dst.GetWeight())
	assert.Empty(t, dst.Group)
	assert.Zero(t, dst.OwnedApprovedAt)
	assert.Zero(t, dst.UsedQuota)
	assert.Zero(t, dst.TestTime)
	assert.Zero(t, dst.Balance)
	assert.Nil(t, dst.ParamOverride)
	assert.NotContains(t, dst.OtherInfo, "secret-server")
	var n int64
	require.NoError(t, db.Table("abilities").Where("channel_id = ?", id).Count(&n).Error)
	require.Zero(t, n)
	require.NoError(t, db.Model(src).Update("platform_blocked", true).Error)
	rejected := copyChannel(src.Id)
	supplierWriteResult(t, rejected, false)
	require.Contains(t, rejected.Body.String(), supplierPlatformBlocked)
}

func TestSupplierOpsBalance(t *testing.T) {
	db, identity := setupSupplierDirect(t)
	src := supplierOpsFixture(t, db, identity.UserID)
	peer := supplierOpsFixture(t, db, 1721)
	calls := 0
	stale := false
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "Bearer "+src.Key, req.Header.Get("Authorization"))
		require.Equal(t, "1.1.1.1", req.URL.Host)
		switch req.URL.Path {
		case "/v1/dashboard/billing/subscription":
			return probeTestReply(200, `{"hard_limit_usd":20}`), nil
		case "/v1/dashboard/billing/usage":
			if stale {
				require.NoError(t, db.Model(src).Update("balance", 77).Update("models", "changed").Error)
			}
			return probeTestReply(200, `{"total_usage":525}`), nil
		}
		t.Errorf("unexpected path %s", req.URL.Path)
		return probeTestReply(404, ""), nil
	}))
	get := func(ctx context.Context, id int) *httptest.ResponseRecorder {
		return supplierSessionCall(ctx, identity, common.RoleChannelAdminUser, SupplierUpdateChannelBalance, "GET", id, "", "")
	}
	require.Equal(t, 404, get(ctx, peer.Id).Code)
	require.Zero(t, calls)
	w := get(ctx, src.Id)
	supplierWriteResult(t, w, true)
	require.Contains(t, w.Body.String(), `"balance":14.75`)
	require.Equal(t, 2, calls)
	var got model.Channel
	require.NoError(t, db.First(&got, src.Id).Error)
	require.Equal(t, 14.75, got.Balance)
	require.Positive(t, got.BalanceUpdatedTime)
	require.NotNil(t, got.GetBalanceDetail())
	require.Equal(t, 14.75, *got.GetBalanceDetail().Amount)
	invalid := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		return probeTestReply(200, `{"error":"secret-upstream"}`), nil
	}))
	supplierWriteResult(t, get(invalid, src.Id), false)
	stale = true
	supplierWriteResult(t, get(ctx, src.Id), false)
	require.NoError(t, db.First(&got, src.Id).Error)
	require.Equal(t, 77.0, got.Balance)
	require.NoError(t, db.Model(src).Update("base_url", "https://127.0.0.1").Error)
	supplierWriteResult(t, get(ctx, src.Id), false)
	require.Equal(t, 4, calls)
	require.NoError(t, db.Model(src).Update("type", constant.ChannelTypeAzure).Error)
	supplierWriteResult(t, get(ctx, src.Id), false)
	require.Equal(t, 4, calls)
}

func TestSupplierOpsTasks(t *testing.T) {
	db, identity := setupSupplierDirect(t)
	require.NoError(t, db.AutoMigrate(&model.SystemTaskLock{}))
	token := model.UserAccessToken{UserId: identity.UserID, Name: "supplier-ops", TokenHash: model.AccessTokenFingerprint("nap_ops"), ExpiresAt: common.GetTimestamp() + 3600}
	require.NoError(t, token.SetScopes([]string{model.SupplierReadScope, model.SupplierWriteScope}))
	require.NoError(t, db.Create(&token).Error)
	own := supplierOpsFixture(t, db, identity.UserID)
	other := supplierOpsFixture(t, db, 1721)
	disabled := supplierOpsFixture(t, db, identity.UserID)
	require.NoError(t, db.Model(disabled).Update("status", common.ChannelStatusManuallyDisabled).Error)
	blocked := supplierOpsFixture(t, db, identity.UserID)
	require.NoError(t, db.Model(blocked).Update("platform_blocked", true).Error)
	mux := gin.New()
	mux.Use(middleware.SupplierAuth(model.SupplierWriteScope))
	mux.GET("/test", SupplierTestAllChannels)
	mux.GET("/update_balance", SupplierUpdateAllChannelsBalance)
	mux.GET("/test/task/:task_id", SupplierGetChannelTestTask)
	mux.GET("/update_balance/task/:task_id", SupplierGetChannelBalanceTask)
	calls := 0
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		assert.Equal(t, "Bearer "+own.Key, req.Header.Get("Authorization"))
		switch req.URL.Path {
		case "/v1/dashboard/billing/subscription":
			return probeTestReply(200, `{"hard_limit_usd":50}`), nil
		case "/v1/dashboard/billing/usage":
			return probeTestReply(200, `{"total_usage":250}`), nil
		case "/v1/chat/completions":
			return probeTestSuccess(req)
		}
		t.Errorf("unexpected path %s", req.URL.Path)
		return probeTestReply(404, ""), nil
	}))
	request := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, "GET", "https://supplier.jackey.ai"+path, nil)
		req.Header.Set("Authorization", "Bearer nap_ops")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		for _, s := range []string{"secret-", "nap_ops", "token_id", "auth_version"} {
			require.NotContains(t, w.Body.String(), s)
		}
		return w
	}
	run := func(op supplierOperation, path string, revoke bool) {
		t.Helper()
		w := request(path)
		require.Contains(t, w.Body.String(), `"success":true`)
		var body struct {
			Data struct {
				TaskID string `json:"task_id"`
			}
		}
		require.NoError(t, common.Unmarshal(w.Body.Bytes(), &body))
		id := body.Data.TaskID
		require.NotEmpty(t, id)
		dup := request(path)
		require.Contains(t, dup.Body.String(), id)
		if op == supplierTests {
			require.Equal(t, 409, dup.Code)
		} else {
			require.Contains(t, dup.Body.String(), `"started":false`)
		}
		task, err := model.GetSystemTaskByTaskID(id)
		require.NoError(t, err)
		require.NotNil(t, task)
		require.NotContains(t, task.Payload, "nap_ops")
		foreign := supplierSessionCall(ctx, model.AuthSessionIdentity{UserID: other.OwnerUserID}, common.RoleChannelAdminUser, func(c *gin.Context) { c.AddParam("task_id", id); op.progress(c) }, "GET", 0, "", "")
		require.Equal(t, 404, foreign.Code)
		if revoke {
			require.NoError(t, db.Delete(&token).Error)
		}
		task, claimed, err := model.ClaimSystemTask(task.ID, task.Type, "supplier-fixture", common.GetTimestamp()+60)
		require.NoError(t, err)
		require.True(t, claimed)
		op.Run(ctx, task, "supplier-fixture")
		if revoke {
			finished, err := model.GetSystemTaskByTaskID(id)
			require.NoError(t, err)
			require.Equal(t, model.SystemTaskStatusFailed, finished.Status)
			return
		}
		result := request(path + "/task/" + id)
		require.Contains(t, result.Body.String(), `"status":"succeeded"`)
		require.Contains(t, result.Body.String(), `"queried":1`)
		require.Contains(t, result.Body.String(), `"failed":0`)
		require.Contains(t, result.Body.String(), `"processed":1`)
		otherPath := "/test"
		if strings.Contains(path, "test") {
			otherPath = "/update_balance"
		}
		require.Equal(t, 404, request(otherPath+"/task/"+id).Code)
	}
	run(supplierTests, "/test", false)
	run(supplierBalances, "/update_balance", false)
	run(supplierTests, "/test", true)
	require.Equal(t, 3, calls)
	var got model.Channel
	require.NoError(t, db.First(&got, own.Id).Error)
	require.Positive(t, got.TestTime)
	require.Equal(t, 47.5, got.Balance)
	require.Equal(t, common.ChannelStatusEnabled, got.Status)
	var n int64
	require.NoError(t, db.Model(&model.Channel{}).Where("id <> ? AND (test_time > 0 OR balance_updated_time > 0)", own.Id).Count(&n).Error)
	require.Zero(t, n)
}

func TestSupplierOpsCopyPreservesOnlyProvenValues(t *testing.T) {
	previous := common.CryptoSecret
	common.CryptoSecret = "supplier-local-test"
	t.Cleanup(func() { common.CryptoSecret = previous })
	src := &model.Channel{OwnerUserID: 1720, Type: constant.ChannelTypeAzure, Name: "Azure", Models: "gpt-5.2", Key: "key-from-supplier", BaseURL: common.GetPointer("https://1.1.1.1"), Other: "2025-04-01-preview", OtherSettings: `{"azure_responses_version":"v1","private":"admin"}`, HeaderOverride: common.GetPointer(`{"x-fixture":"supplier"}`), ParamOverride: common.GetPointer(`{"unknown":"platform"}`)}
	markSupplierValue(src, supplierKeyProof, &src.Key)
	markSupplierValue(src, supplierHeaderProof, src.HeaderOverride)
	dst, err := supplierCopyDraft(src, "-copy")
	require.NoError(t, err)
	require.True(t, supplierProvided(dst, supplierKeyProof, &dst.Key))
	require.True(t, supplierProvided(dst, supplierHeaderProof, dst.HeaderOverride))
	require.Nil(t, dst.ParamOverride)
	require.Equal(t, ownedCloudConfig(src), ownedCloudConfig(dst))
	require.NotContains(t, dst.OtherSettings, "private")
	src.Key = "platform-replacement"
	src.HeaderOverride = common.GetPointer(`{"authorization":"platform"}`)
	dst, err = supplierCopyDraft(src, "-copy")
	require.NoError(t, err)
	require.False(t, supplierProvided(dst, supplierKeyProof, &dst.Key))
	require.Nil(t, dst.HeaderOverride)
}

func TestSupplierOpsBalanceAdapters(t *testing.T) {
	previous := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previous })
	for _, tc := range []struct {
		kind       int
		path, body string
		want       float64
		calls      int
	}{
		{constant.ChannelTypeNewAPI, "/api/usage/token/", `{"code":true,"data":{"total_available":100,"user_quota":{"total_available":70}}}`, 7, 2},
		{constant.ChannelTypeSub2API, "/v1/usage", `{"remaining":8.25,"isValid":true}`, 8.25, 1},
		{constant.ChannelTypeDeepSeek, "/user/balance", `{"balance_infos":[{"currency":"USD","total_balance":"0.25"}]}`, 0.25, 1},
	} {
		calls := 0
		ch := &model.Channel{OwnerUserID: 1720, Type: tc.kind, BaseURL: common.GetPointer("https://1.1.1.1"), Key: "secret-fixture"}
		ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			require.Equal(t, "1.1.1.1", req.URL.Host)
			if req.URL.Path == "/api/status" {
				require.Empty(t, req.Header.Get("Authorization"))
				return probeTestReply(200, `{"data":{"quota_per_unit":10}}`), nil
			}
			require.Equal(t, tc.path, req.URL.Path)
			require.Equal(t, "Bearer "+ch.Key, req.Header.Get("Authorization"))
			return probeTestReply(200, tc.body), nil
		}))
		amount, err := querySupplierBalance(ctx, ch)
		require.NoError(t, err)
		require.Equal(t, tc.want, amount)
		ch.ChannelInfo.IsMultiKey = true
		_, err = querySupplierBalance(ctx, ch)
		require.Error(t, err)
		require.Equal(t, tc.calls, calls)
	}
}

func TestSupplierOpsCopyRevalidatesProxy(t *testing.T) {
	db, identity := setupSupplierDirect(t)
	src := supplierOpsFixture(t, db, identity.UserID)
	src.Setting = new(`{"system_prompt":"private","tls_insecure_skip_verify":true}`)
	proxy := "https://user:secret-proxy@proxy.example:3128"
	require.NoError(t, applySupplierBindings(src, nil, &proxy))
	require.NoError(t, db.Model(src).Updates(map[string]any{"setting": src.Setting, "other_info": src.OtherInfo}).Error)
	dns := &supplierProxyDNS{ips: []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}}
	ctx := service.WithOwnedChannelTestDNS(t.Context(), dns)
	copyChannel := func(ok bool) int {
		w := supplierSessionCall(ctx, identity, common.RoleChannelAdminUser, SupplierCopyChannel, "POST", src.Id, "", "")
		return supplierWriteResult(t, w, ok).Data.ID
	}
	var clone model.Channel
	id := copyChannel(true)
	require.NoError(t, db.First(&clone, id).Error)
	require.Equal(t, proxy, supplierProxy(&clone))
	require.True(t, supplierProvided(&clone, supplierProxyProof, &proxy))
	require.NotContains(t, *clone.Setting, "system_prompt")
	require.NotContains(t, *clone.Setting, "tls_insecure")
	dns.ips = append(dns.ips, net.IPAddr{IP: net.ParseIP("127.0.0.1")})
	copyChannel(false)
	require.Equal(t, []string{"proxy.example", "proxy.example"}, dns.hosts)
	require.NoError(t, db.Model(src).Update("setting", `{"proxy":"https://platform.example:3128"}`).Error)
	id = copyChannel(true)
	var stripped model.Channel
	require.NoError(t, db.First(&stripped, id).Error)
	require.Empty(t, supplierProxy(&stripped))
	require.NotContains(t, stripped.OtherInfo, supplierProxyProof)
	require.Len(t, dns.hosts, 2)
}

func TestSupplierOpsTestPartialResults(t *testing.T) {
	db, identity := setupSupplierDirect(t)
	require.NoError(t, db.AutoMigrate(&model.SystemTaskLock{}))
	token := model.UserAccessToken{UserId: identity.UserID, Name: "test-partial", TokenHash: model.AccessTokenFingerprint("nap_partial"), ExpiresAt: common.GetTimestamp() + 3600}
	require.NoError(t, token.SetScopes([]string{model.SupplierReadScope, model.SupplierWriteScope}))
	require.NoError(t, db.Create(&token).Error)
	healthy := supplierOpsFixture(t, db, identity.UserID)
	limited := supplierOpsFixture(t, db, identity.UserID)
	skipped := supplierOpsFixture(t, db, identity.UserID)
	require.NoError(t, db.Model(limited).Update("key", "secret-limited").Error)
	require.NoError(t, db.Model(skipped).Update("key", "").Error)
	payload, err := common.Marshal(supplierOpsPayload{OwnerID: identity.UserID, TokenID: token.Id, AuthVersion: identity.UserAuthVersion})
	require.NoError(t, err)
	job := model.SystemTask{TaskID: "supplier-partial", Type: supplierTests.Type(), Status: model.SystemTaskStatusPending, Payload: string(payload)}
	require.NoError(t, db.Create(&job).Error)
	task, claimed, err := model.ClaimSystemTask(job.ID, job.Type, "supplier-fixture", common.GetTimestamp()+60)
	require.NoError(t, err)
	require.True(t, claimed)
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		deadline, ok := req.Context().Deadline()
		assert.True(t, ok)
		assert.InDelta(t, 15, time.Until(deadline).Seconds(), 1)
		if req.Header.Get("Authorization") == "Bearer secret-limited" {
			return probeTestReply(429, "secret-limited"), nil
		}
		return probeTestSuccess(req)
	}))
	supplierTests.Run(ctx, task, "supplier-fixture")
	finished, err := model.GetSystemTaskByTaskID(job.TaskID)
	require.NoError(t, err)
	require.Equal(t, model.SystemTaskStatusSucceeded, finished.Status)
	var result struct {
		Queried, Succeeded, Failed, Skipped int
		FailedIDs                           []int `json:"failed_ids"`
		SkippedIDs                          []int `json:"skipped_ids"`
		Reasons                             map[string]int
	}
	require.NoError(t, common.UnmarshalJsonStr(finished.Result, &result))
	assert.Equal(t, 2, result.Queried)
	assert.Equal(t, 1, result.Succeeded)
	assert.Equal(t, 1, result.Failed)
	assert.Equal(t, 1, result.Skipped)
	assert.Equal(t, []int{limited.Id}, result.FailedIDs)
	assert.Equal(t, []int{skipped.Id}, result.SkippedIDs)
	assert.Equal(t, map[string]int{"rate_limit": 1, "configuration": 1}, result.Reasons)
	assert.NotContains(t, finished.Result, "secret-")
	require.NoError(t, db.First(healthy, healthy.Id).Error)
	assert.Positive(t, healthy.TestTime)
	var changed int64
	require.NoError(t, db.Model(&model.Channel{}).Where("id IN ? AND test_time > 0", []int{limited.Id, skipped.Id}).Count(&changed).Error)
	assert.Zero(t, changed)
}
