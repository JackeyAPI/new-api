package router

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/internal/testutil"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type matrixProbeTransport struct{}

func (matrixProbeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body := `{"choices":[{"message":{"role":"assistant","content":"Hi"}}]}`
	if req.Method == http.MethodGet && req.URL.Path == "/v1/models" {
		body = `{"data":[{"id":"supplier-inventory-model"}]}`
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type matrixSession struct {
	name, token string
	refresh     *http.Cookie
}

type matrixResult struct {
	Success bool
	Code    string
	Message string
	Data    json.RawMessage
}

type sessionMatrix struct {
	t   *testing.T
	api *gin.Engine
}

func (m sessionMatrix) call(s *matrixSession, method, path, body, proof string, status int, success bool) json.RawMessage {
	m.t.Helper()
	req := httptest.NewRequest(method, "https://example.com"+path, strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), controller.OwnedProbeTransportKey{}, matrixProbeTransport{}))
	req.Header.Set("Origin", "https://example.com")
	req.Header.Set("Content-Type", "application/json")
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	if s.refresh != nil {
		req.AddCookie(s.refresh)
	}
	if proof != "" {
		req.Header.Set("X-Security-Proof", proof)
	}
	rec := httptest.NewRecorder()
	m.api.ServeHTTP(rec, req)
	var result matrixResult
	require.NoError(m.t, json.Unmarshal(rec.Body.Bytes(), &result), "%s %s %s", s.name, method, path)
	require.Equal(m.t, status, rec.Code, "%s %s %s [%s] %s", s.name, method, path, result.Code, result.Message)
	require.Equal(m.t, success, result.Success, "%s %s %s [%s] %s", s.name, method, path, result.Code, result.Message)
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == service.RefreshCookieName {
			s.refresh = cookie
		}
	}
	m.t.Logf("%s  %s %s  HTTP %d  success=%t", s.name, method, path, status, success)
	return result.Data
}

func sessionDataField(t *testing.T, data json.RawMessage, name string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	var value string
	require.NoError(t, json.Unmarshal(fields[name], &value), name)
	require.NotEmpty(t, value, name)
	return value
}

const matrixPassword = "Matrix-only-fixture-473!"

func (m sessionMatrix) login(name, password string) *matrixSession {
	m.t.Helper()
	s := &matrixSession{name: name}
	body, err := json.Marshal(map[string]string{"username": name, "password": password})
	require.NoError(m.t, err)
	data := m.call(s, "POST", "/api/user/login", string(body), "", 200, true)
	s.token = sessionDataField(m.t, data, "access_token")
	require.NotNil(m.t, s.refresh)
	return s
}

func (m sessionMatrix) proof(s *matrixSession, input service.VerificationInput) string {
	m.t.Helper()
	body, err := json.Marshal(input)
	require.NoError(m.t, err)
	return sessionDataField(m.t, m.call(s, "POST", "/api/verify", string(body), "", 200, true), "proof_token")
}

func (m sessionMatrix) enrollTOTP(s *matrixSession, password string) string {
	m.t.Helper()
	proof := m.proof(s, service.VerificationInput{Scope: service.VerificationScopeTwoFASetup, Method: "password", Password: password})
	var setup service.TwoFASetup
	require.NoError(m.t, json.Unmarshal(m.call(s, "POST", "/api/user/2fa/setup", "{}", proof, 200, true), &setup))
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	require.NoError(m.t, err)
	body, err := json.Marshal(map[string]string{"flow_token": setup.FlowToken, "code": code})
	require.NoError(m.t, err)
	s.token = sessionDataField(m.t, m.call(s, "POST", "/api/user/2fa/enable", string(body), "", 200, true), "access_token")
	require.NotEmpty(m.t, setup.BackupCodes)
	return setup.BackupCodes[0]
}

func TestOwnedChannelRealSessionMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousDB, previousLog := model.DB, model.LOG_DB
	previousMaster, previousRedis, previousPath := common.IsMasterNode, common.RedisEnabled, common.SQLitePath
	previousMainType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	common.IsMasterNode, common.RedisEnabled = true, false
	common.SQLitePath = filepath.Join(t.TempDir(), "matrix.db")
	t.Setenv("SQL_DSN", "local")
	t.Setenv("LOG_SQL_DSN", "")
	t.Cleanup(func() {
		if model.DB != nil && model.DB != previousDB {
			if sqlDB, err := model.DB.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
		model.DB, model.LOG_DB = previousDB, previousLog
		common.IsMasterNode, common.RedisEnabled, common.SQLitePath = previousMaster, previousRedis, previousPath
		common.SetDatabaseTypes(previousMainType, previousLogType)
	})
	require.NoError(t, model.InitDB())
	require.NoError(t, model.InitLogDB())
	previousPasskey := *system_setting.GetPasskeySettings()
	*system_setting.GetPasskeySettings() = system_setting.PasskeySettings{Enabled: true, RPID: "example.com", Origins: "https://example.com", RPDisplayName: "New API"}
	t.Cleanup(func() { *system_setting.GetPasskeySettings() = previousPasskey })
	require.NoError(t, authz.Init(model.DB))
	require.NoError(t, model.EnsureLegacyAccessTokenRetireAt(time.Now().Unix()))
	hash, err := common.Password2Hash(matrixPassword)
	require.NoError(t, err)
	actors := []struct {
		name string
		role int
	}{
		{"supplier-a", common.RoleChannelAdminUser}, {"supplier-b", common.RoleChannelAdminUser}, {"site-admin", common.RoleAdminUser}, {"site-root", common.RoleRootUser}, {"actor-transition", common.RoleCommonUser},
	}
	users := map[string]*model.User{}
	for _, actor := range actors {
		u := &model.User{Username: actor.name, Password: hash, AffCode: actor.name, Role: actor.role, Group: "default", Status: common.UserStatusEnabled, AuthVersion: 1}
		require.NoError(t, model.DB.Create(u).Error)
		users[actor.name] = u
	}
	engine := gin.New()
	SetApiRouter(engine)
	SetRelayRouter(engine)
	SetTaskPluginProtocolRouter(engine)
	SetVideoRouter(engine)
	SetTaskRouter(engine)
	m := sessionMatrix{t, engine}
	a, b := m.login("supplier-a", matrixPassword), m.login("supplier-b", matrixPassword)
	admin, root := m.login("site-admin", matrixPassword), m.login("site-root", matrixPassword)
	create := func(s *matrixSession, name, key string) int {
		t.Helper()
		data := m.call(s, "POST", "/api/owned-channel/", fmt.Sprintf(`{"name":%q,"keys":%q,"models":"alpha","base_url":"https://1.1.1.1","group":"default","priority":0,"weight":80}`, name, key), "", 200, true)
		var result struct{ ID int }
		require.NoError(t, json.Unmarshal(data, &result))
		require.Positive(t, result.ID)
		ch, err := model.GetChannelById(result.ID, false)
		require.NoError(t, err)
		require.Empty(t, ch.Group)
		require.EqualValues(t, 0, ch.GetPriority())
		require.EqualValues(t, 0, ch.GetWeight())
		return result.ID
	}
	const keyA = "private-fixture-for-owner-a-A111"
	const keyB = "private-fixture-for-owner-b-B222"
	ca, cb := create(a, "only-a", keyA), create(b, "only-b", keyB)
	owners := string(m.call(root, "GET", "/api/channel/owners", "", "", 200, true))
	require.Contains(t, owners, "supplier-a")
	require.Contains(t, owners, "supplier-b")
	require.NotContains(t, owners, "site-admin")
	for _, actor := range []*matrixSession{a, admin} {
		m.call(actor, "GET", "/api/channel/owners", "", "", 403, false)
		m.call(actor, "GET", "/api/channel/?owner_user_id=0", "", "", 403, false)
	}
	prefix := func(id int) string { return "/api/owned-channel/" + strconv.Itoa(id) }
	previewModel := func(id int) string {
		return fmt.Sprintf(`{"channel_id":%d,"type":1,"base_url":"https://1.1.1.1"}`, id)
	}
	for _, scenario := range []struct {
		s            *matrixSession
		own, other   int
		mine, theirs string
	}{{a, ca, cb, "only-a", "only-b"}, {b, cb, ca, "only-b", "only-a"}} {
		s := scenario.s
		list := m.call(s, "GET", "/api/owned-channel/", "", "", 200, true)
		require.Contains(t, string(list), scenario.mine)
		require.NotContains(t, string(list), scenario.theirs)
		search := m.call(s, "GET", "/api/owned-channel/?name="+scenario.theirs, "", "", 200, true)
		require.Contains(t, string(search), `"total":0`)
		require.Contains(t, string(m.call(s, "GET", "/api/owned-channel/?name="+scenario.mine, "", "", 200, true)), scenario.mine)
		without := []string{fmt.Sprint(scenario.other) + "&type=1", fmt.Sprint(scenario.own) + "&type=14", fmt.Sprint(scenario.own) + "&model=%25", fmt.Sprint(scenario.own) + "&status=enabled"}
		for _, query := range without {
			result := m.call(s, "GET", "/api/owned-channel/?name="+query, "", "", 200, true)
			require.Contains(t, string(result), `"total":0`)
		}
		filtered := m.call(s, "GET", fmt.Sprintf("/api/owned-channel/?name=%d&type=1&model=alpha&status=disabled", scenario.own), "", "", 200, true)
		require.Contains(t, string(filtered), scenario.mine)
		require.NotContains(t, string(filtered), scenario.theirs)
		defaults := m.call(s, "GET", "/api/owned-channel/default_base_urls", "", "", 200, true)
		require.Contains(t, string(defaults), "https://api.openai.com")
		require.NotContains(t, string(defaults), "localhost")
		inventory := m.call(s, "POST", "/api/owned-channel/fetch_models", previewModel(scenario.own), "", 200, true)
		require.JSONEq(t, `["supplier-inventory-model"]`, string(inventory))
		m.call(s, "POST", "/api/owned-channel/fetch_models", previewModel(scenario.other), "", 404, false)
		m.call(s, "POST", prefix(scenario.own)+"/test", "{}", "", 200, true)
		for _, op := range []struct{ method, suffix, body string }{{"POST", "/test", "{}"}, {"GET", "/keys", ""}, {"GET", "/consumption", ""}, {"PATCH", "", "{\"name\":\"cross\"}"}, {"POST", "/status", `{"status":1}`}, {"POST", "/pause", "{}"}, {"PATCH", "/keys", `{"action":"replace","keys":"cross-key","expected_base_url":"https://1.1.1.1","expected_type":1}`}} {
			m.call(s, op.method, prefix(scenario.other)+op.suffix, op.body, "", 404, false)
		}
		m.call(s, "GET", "/api/channel/"+strconv.Itoa(scenario.own), "", "", 403, false)
		m.call(s, "POST", "/api/channel/"+strconv.Itoa(scenario.other)+"/key", "{}", "", 403, false)
		keyPath := prefix(scenario.own) + "/keys"
		before := m.call(s, "GET", keyPath, "", "", 200, true)
		require.NotContains(t, string(before), "private-fixture")
		m.call(s, "PATCH", keyPath, `{"action":"append","keys":"new-matrix-secret-C333","expected_base_url":"https://1.1.1.1","expected_type":1}`, "", 200, true)
		var details struct {
			Keys []struct {
				ID   string
				Hint string
			}
		}
		require.NoError(t, json.Unmarshal(m.call(s, "GET", keyPath, "", "", 200, true), &details))
		require.Len(t, details.Keys, 2)
		for _, action := range []string{"disable", "enable"} {
			m.call(s, "PATCH", keyPath, fmt.Sprintf(`{"action":%q,"key_id":%q}`, action, details.Keys[1].ID), "", 200, true)
		}
		m.call(s, "PATCH", keyPath, `{"action":"strategy","strategy":"polling"}`, "", 200, true)
		m.call(s, "PATCH", keyPath, fmt.Sprintf(`{"action":"delete","key_id":%q}`, details.Keys[1].ID), "", 200, true)
		m.call(s, "PATCH", keyPath, fmt.Sprintf(`{"action":"delete","key_id":%q}`, details.Keys[0].ID), "", 200, false)
		m.call(s, "POST", prefix(scenario.own)+"/status", `{"status":1}`, "", 200, false)
		m.call(s, "POST", prefix(scenario.own)+"/pause", "{}", "", 200, true)
	}
	m.call(a, "PATCH", prefix(ca), `{"base_url":"https://8.8.8.8","type":1,"keys":"rotated-A-only-R444","models":"billing-model","remark":"new endpoint"}`, "", 200, true)
	for _, row := range []model.Log{
		{UserId: 101, ChannelId: ca, ModelName: "usage-a-one"}, {UserId: 102, ChannelId: ca, ModelName: "usage-a-two"}, {UserId: 101, ChannelId: cb, ModelName: "usage-b-only"},
	} {
		row.Type = model.LogTypeConsume
		row.CreatedAt = time.Now().Unix()
		row.Quota = 90219
		row.Username = "end-customer-secret"
		row.Other = `{"cache_tokens":0,"frt":310,"reasoning_tokens":8,"root_info":{"price":"root-only-rate"}}`
		row.IsStream = true
		row.UseTime = 2
		row.RequestId = "platform-trace-" + row.ModelName
		row.Content = "customer-prompt-secret"
		row.TokenName = "customer-token-secret"
		row.Group = "customer-group-secret"
		row.Ip = "customer-ip-secret"
		require.NoError(t, model.DB.Create(&row).Error)
	}
	statementPath := "/statement?month=" + time.Now().UTC().Format("2006-01")
	for _, actor := range []struct {
		s      *matrixSession
		id     int
		path   string
		want   string
		hidden string
	}{{a, ca, "/api/owned-channel/", "usage-a-one", "usage-b-only"}, {b, cb, "/api/owned-channel/", "usage-b-only", "usage-a-one"}, {admin, cb, "/api/channel/", "usage-b-only", "usage-a-one"}, {root, ca, "/api/channel/", "usage-a-one", "usage-b-only"}} {
		value := string(m.call(actor.s, "GET", actor.path+strconv.Itoa(actor.id)+statementPath, "", "", 200, true))
		require.Contains(t, value, actor.want)
		for _, hidden := range []string{actor.hidden, "quota", "90219", "end-customer-secret"} {
			require.NotContains(t, value, hidden)
		}
	}
	m.call(a, "GET", prefix(cb)+statementPath, "", "", 404, false)
	m.call(b, "GET", prefix(ca)+statementPath, "", "", 404, false)
	m.call(a, "GET", "/api/channel/"+strconv.Itoa(cb)+statementPath, "", "", 403, false)
	usage := string(m.call(a, "GET", prefix(ca)+"/consumption", "", "", 200, true))
	for _, field := range []string{"usage-a-one", "usage-a-two", `"cache_read_tokens":0`, `"cache_creation_tokens":null`, `"is_stream":true`, `"use_time":2`, `"frt":310`, `"reasoning_tokens":8`, "platform-trace-usage-a-one"} {
		require.Contains(t, usage, field)
	}
	for _, field := range []string{"usage-b-only", "quota", "end-customer-secret", "90219", "customer-prompt-secret", "customer-token-secret", "customer-group-secret", "customer-ip-secret", "root-only-rate", `"content"`, `"other"`} {
		require.NotContains(t, usage, field)
	}
	require.Contains(t, string(m.call(b, "GET", prefix(cb)+"/consumption", "", "", 200, true)), "usage-b-only")
	selfAudit := string(m.call(a, "GET", "/api/audit/self?category=operation&username=supplier-b", "", "", 200, true))
	require.Contains(t, selfAudit, `"action":"channel.create"`)
	require.Contains(t, selfAudit, `"username":"supplier-a"`)
	require.NotContains(t, selfAudit, "supplier-b")
	require.NotContains(t, selfAudit, "root_info")
	require.NotContains(t, selfAudit, "rotated-A-only-R444")
	m.verifySupplierDashboard(a, b, admin, ca, cb)
	m.call(a, "GET", "/api/audit", "", "", 403, false)
	m.call(a, "GET", "/api/audit/self?channel_id="+strconv.Itoa(cb), "", "", 200, false)
	for _, s := range []*matrixSession{admin, root} {
		m.call(s, "GET", "/api/owned-channel/", "", "", 403, false)
		m.call(s, "GET", "/api/owned-channel/default_base_urls", "", "", 403, false)
		m.call(s, "POST", "/api/owned-channel/fetch_models", previewModel(ca), "", 403, false)
		for _, id := range []int{ca, cb} {
			path := "/api/channel/" + strconv.Itoa(id)
			data := string(m.call(s, "GET", path, "", "", 200, true))
			require.NotContains(t, data, "private-fixture")
			m.call(s, "POST", path+"/status", `{"status":2}`, "", 200, true)
			supplier := a
			if id == cb {
				supplier = b
			}
			m.call(supplier, "POST", prefix(id)+"/status", `{"status":1}`, "", 200, false)
			if s == admin {
				m.call(admin, "POST", path+"/status", `{"status":1}`, "", 200, false)
			}
			m.call(root, "POST", path+"/status", `{"status":1}`, "", 200, true)
		}
	}
	batch := fmt.Sprintf(`{"ids":[%d,%d],"tag":"reviewed"}`, ca, cb)
	m.call(admin, "POST", "/api/channel/batch/tag", batch, "", 200, true)
	m.call(admin, "PUT", "/api/channel/tag", `{"tag":"reviewed","groups":"review-group"}`, "", 200, true)
	require.False(t, model.IsChannelEnabledForGroupModel("review-group", "billing-model", ca))
	require.False(t, model.IsChannelEnabledForGroupModel("review-group", "alpha", cb))
	m.call(root, "PUT", "/api/channel/tag", `{"tag":"reviewed","models":"shared-reviewed-model","groups":"review-group","weight":20}`, "", 200, false)
	for _, pair := range []struct {
		id    int
		owner *matrixSession
	}{{ca, a}, {cb, b}} {
		m.call(admin, "PUT", "/api/channel/", fmt.Sprintf(`{"id":%d,"group":"review-group","models":"shared-reviewed-model","weight":20}`, pair.id), "", 200, true)
		m.call(pair.owner, "PATCH", prefix(pair.id), `{"models":"unreviewed"}`, "", 200, false)
		preview := previewModel(pair.id)
		if pair.id == ca {
			m.call(pair.owner, "POST", "/api/owned-channel/fetch_models", preview, "", 200, false)
			preview = strings.Replace(preview, "1.1.1.1", "8.8.8.8", 1)
		}
		m.call(pair.owner, "POST", "/api/owned-channel/fetch_models", preview, "", 200, true)
		m.call(pair.owner, "POST", prefix(pair.id)+"/pause", "{}", "", 200, true)
		m.call(pair.owner, "PATCH", prefix(pair.id), `{"name":"unlock-after-pause"}`, "", 200, true)
		m.call(pair.owner, "POST", prefix(pair.id)+"/status", `{"status":1}`, "", 200, true)
	}
	require.True(t, model.IsChannelEnabledForGroupModel("review-group", "shared-reviewed-model", ca))
	require.True(t, model.IsChannelEnabledForGroupModel("review-group", "shared-reviewed-model", cb))
	m.verifyBatchWeightAccess(root, admin, a, users["site-root"].Id, ca, cb)
	m.call(admin, "POST", "/api/channel/tag/disabled", `{"tag":"reviewed"}`, "", 200, true)
	m.call(admin, "POST", "/api/channel/tag/enabled", `{"tag":"reviewed"}`, "", 200, false)
	m.call(admin, "POST", "/api/channel/status/batch", fmt.Sprintf(`{"ids":[%d,%d],"status":1}`, ca, cb), "", 200, false)
	require.False(t, model.IsChannelEnabledForGroupModel("review-group", "shared-reviewed-model", ca))
	require.False(t, model.IsChannelEnabledForGroupModel("review-group", "shared-reviewed-model", cb))
	m.call(root, "POST", "/api/channel/tag/enabled", `{"tag":"reviewed"}`, "", 200, true)
	require.True(t, model.IsChannelEnabledForGroupModel("review-group", "shared-reviewed-model", ca))
	m.call(admin, "POST", "/api/channel/status/batch", fmt.Sprintf(`{"ids":[%d,%d],"status":2}`, ca, cb), "", 200, true)
	pathA := "/api/channel/" + strconv.Itoa(ca) + "/key"
	m.call(admin, "POST", pathA, "{}", "", 403, false)
	m.call(root, "POST", pathA, "{}", "", 403, false)
	previousRoot := *root
	backup := m.enrollTOTP(root, matrixPassword)
	m.call(&previousRoot, "GET", "/api/channel/weights", "", "", 401, false)
	proof := m.proof(root, service.VerificationInput{Method: "2fa", Scope: service.VerificationScopeChannelKeyRead, Code: backup, Context: json.RawMessage(fmt.Sprintf(`{"channel_id":%d}`, ca))})
	reveal := m.call(root, "POST", pathA, "{}", proof, 200, true)
	require.Equal(t, "rotated-A-only-R444", sessionDataField(t, reveal, "key"))
	m.call(root, "POST", pathA, "{}", proof, 403, false)
	history := string(m.call(root, "GET", "/api/audit?page_size=100&channel_id="+strconv.Itoa(ca), "", "", 200, true))
	for _, value := range []string{"channel.key_view", "https://1.1.1.1", "https://8.8.8.8", "billing-model", "before", "after", "status", "supplier-a", "shared-reviewed-model", "channel.tag_edit", "channel.tag_disable", "channel.tag_enable", "channel.tag_batch_set", "channel.status_update_batch"} {
		require.Contains(t, history, value)
	}
	for _, value := range []string{keyA, keyB, "new-matrix-secret-C333", "rotated-A-only-R444", "supplier-b"} {
		require.NotContains(t, history, value)
	}
	require.Contains(t, string(m.call(root, "GET", "/api/audit?page_size=100&channel_id="+strconv.Itoa(cb), "", "", 200, true)), "supplier-b")
	for _, op := range []struct{ method, path string }{{"POST", "/api/token/"}, {"GET", "/api/token/"}, {"POST", "/api/user/topup"}, {"POST", "/api/subscription/balance/pay"}, {"POST", "/api/user/checkin"}, {"DELETE", "/api/user/access_tokens/legacy"}, {"DELETE", "/api/user/self"}, {"POST", "/pg/chat/completions"}} {
		m.call(a, op.method, op.path, "{}", "", 403, false)
	}
	m.verifySupplierAuth(a, b, root, users["supplier-a"].Id, ca, cb)
	m.verifyMainHostChannelAdmin(admin, users["site-admin"].Id, ca)
	m.verifyRoleTransition(users["actor-transition"])
	m.verifyAccountSecurity(a, b)
}

func (m sessionMatrix) verifyBatchWeightAccess(root, admin, supplier *matrixSession, rootID, ca, cb int) {
	t := m.t
	t.Helper()
	const path = "/api/channel/weights"
	suffix, err := common.GenerateRandomCharsKey(43)
	require.NoError(t, err)
	raw := model.AccessTokenPrefix + suffix
	pat := &model.UserAccessToken{Name: "routing", TokenHash: model.AccessTokenFingerprint(raw), TokenHint: model.AccessTokenHint(raw)}
	require.NoError(t, pat.SetScopes([]string{"channel:read", "channel:write"}))
	require.NoError(t, model.CreateUserAccessToken(rootID, pat, 10))
	delegated := &matrixSession{name: "root-PAT", token: raw}
	legacy := &matrixSession{name: "root-legacy", token: suffix[:32]}
	require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", rootID).Update("access_token", legacy.token).Error)
	m.call(delegated, "GET", "/api/channel/priority/order", "", "", 200, true)
	// Check the actual scoped access-token route; no fleet coverage means
	// incomplete minutes even when there are no CloudWatch events.
	t.Setenv("JACKEY_V7_COUNTER_REPLICAS", "0")
	countsPath := fmt.Sprintf("/api/channel/sku-5648/automation/counts?end=%d", time.Now().Unix()/60*60)
	rawCounts := m.call(delegated, "GET", countsPath, "", "", 200, true)
	var window struct {
		Minutes []struct {
			Complete bool `json:"complete"`
		} `json:"minutes"`
	}
	require.NoError(t, common.Unmarshal(rawCounts, &window))
	require.Len(t, window.Minutes, 5)
	for _, minute := range window.Minutes {
		require.False(t, minute.Complete)
	}
	m.call(supplier, "GET", countsPath, "", "", 403, false)

	m.call(legacy, "GET", "/api/channel/priority/order", "", "", 200, true)
	for _, s := range []*matrixSession{admin, supplier, legacy} {
		m.call(s, "GET", path, "", "", 403, false)
		m.call(s, "POST", path+"/preview", "{}", "", 403, false)
		m.call(s, "POST", path+"/apply", "{}", "", 403, false)
		m.call(s, "GET", "/api/channel/supplier-grants/1", "", "", 403, false)
		m.call(s, "PUT", "/api/channel/supplier-grants/1", "{}", "", 403, false)
		m.call(s, "POST", "/api/channel/sku-5648/automation-clear/1", "{}", "", 403, false)
	}
	// The tag editor remains available to authorized ordinary administrators.
	m.call(supplier, "PUT", "/api/channel/tag", `{"tag":"reviewed","weight":0}`, "", 403, false)
	for _, s := range []*matrixSession{admin, delegated, legacy} {
		m.call(s, "PUT", "/api/channel/tag", `{"tag":"reviewed","weight":20}`, "", 200, true)
	}
	m.call(admin, "PUT", "/api/channel/tag", `{"tag":"reviewed","weight":99,"header_override":"{}"}`, "", 200, false)
	m.call(&matrixSession{name: "anonymous"}, "GET", path, "", "", 401, false)
	m.call(root, "POST", path+"/apply", "{} {}", "", 400, false)
	snapshot := m.call(delegated, "GET", path, "", "", 200, true)
	assert.NotContains(t, string(snapshot), "rotated-A-only-R444")
	revision := sessionDataField(t, snapshot, "revision")
	changes := fmt.Sprintf(`"revision":%q,"ids":[%d,%d],"operation":"multiply","value":"10"`, revision, ca, cb)
	m.call(root, "POST", path+"/apply", "{"+changes+"}", "", 409, false)
	preview := m.call(root, "POST", path+"/preview", "{"+changes+"}", "", 200, true)
	assertWeight := func(want int) {
		t.Helper()
		for _, id := range []int{ca, cb} {
			channel, err := model.GetChannelById(id, false)
			require.NoError(t, err)
			assert.Equal(t, want, channel.GetWeight())
		}
	}
	assertWeight(20)
	apply := fmt.Sprintf(`{%s,"preview_token":%q}`, changes, sessionDataField(t, preview, "preview_token"))
	m.call(admin, "POST", path+"/apply", apply, "", 403, false)
	result := m.call(root, "POST", path+"/apply", apply, "", 200, true)
	eventID := sessionDataField(t, result, "event_id")
	assertWeight(200)
	m.call(root, "POST", path+"/apply", apply, "", 409, false)
	assertWeight(200)
	history := m.call(root, "GET", path, "", "", 200, true)
	assert.Contains(t, string(history), eventID)
	assert.NotContains(t, string(history), "rotated-A-only-R444")
	var audits []model.AuditLog
	require.NoError(t, model.DB.Where("route IN ? AND success = ?", []string{path + "/preview", path + "/apply"}, true).Find(&audits).Error)
	require.Len(t, audits, 1)
	assert.Equal(t, eventID, audits[0].EventId)
	assert.Equal(t, rootID, audits[0].UserId)
	m.call(root, "PUT", "/api/channel/tag", `{"tag":"reviewed","weight":20}`, "", 200, true)
	assertWeight(20)
}

func (m sessionMatrix) verifyRoleTransition(u *model.User) {
	t := m.t
	t.Helper()
	session := m.login(u.Username, matrixPassword)
	suffix, err := common.GenerateRandomCharsKey(43)
	require.NoError(t, err)
	raw := model.AccessTokenPrefix + suffix
	pat := &model.UserAccessToken{Name: "transition", TokenHash: model.AccessTokenFingerprint(raw), TokenHint: model.AccessTokenHint(raw)}
	require.NoError(t, pat.SetScopes([]string{"profile:read"}))
	require.NoError(t, model.CreateUserAccessToken(u.Id, pat, 10))
	oldPAT := &matrixSession{name: "transition-PAT", token: raw}
	oldToken := &matrixSession{name: "transition-relay", token: "sk-" + strings.Repeat("a", 48)}
	require.NoError(t, model.DB.Create(&model.Token{UserId: u.Id, Key: strings.TrimPrefix(oldToken.token, "sk-"), UnlimitedQuota: true, ExpiredTime: -1}).Error)
	m.call(session, "GET", "/api/user/self", "", "", 200, true)
	m.call(oldPAT, "GET", "/api/user/self", "", "", 200, true)
	// Verify the pre-transition credential actually authorizes a relay read.
	require.NotNil(t, m.call(oldToken, "GET", "/v1/models", "", "", 200, true))
	u.Role = common.RoleChannelAdminUser
	require.NoError(t, u.Update(false))
	m.call(session, "GET", "/api/user/self", "", "", 401, false)
	m.call(session, "POST", "/api/user/auth/refresh", "{}", "", 401, false)
	m.call(oldPAT, "GET", "/api/user/self", "", "", 401, false)
	m.call(oldToken, "GET", "/v1/models", "", "", 401, false)
	after := m.login(u.Username, matrixPassword)
	m.call(after, "GET", "/api/owned-channel/", "", "", 200, true)
	// A still-present pre-migration token also fails based on the owner's current role.
	legacy := &matrixSession{name: "role-5-retained-relay", token: "sk-" + strings.Repeat("b", 48)}
	require.NoError(t, model.DB.Create(&model.Token{UserId: u.Id, Key: strings.TrimPrefix(legacy.token, "sk-"), UnlimitedQuota: true, ExpiredTime: -1}).Error)
	for _, op := range []struct{ method, path string }{{"GET", "/v1/models"}, {"POST", "/v1/chat/completions"}, {"POST", "/v1/responses"}, {"GET", "/v1beta/models"}, {"POST", "/v1beta/models/gemini-pro:generateContent"}, {"POST", "/v1/tasks/sample"}, {"GET", "/v1/tasks/sample"}, {"POST", "/v1/video/generations"}} {
		m.call(legacy, op.method, op.path, "{}", "", 403, false)
	}
}

func (m sessionMatrix) verifyAccountSecurity(a, b *matrixSession) {
	t := m.t
	t.Helper()
	m.call(a, "GET", "/api/user/sessions", "", "", 200, true)
	m.call(a, "GET", "/api/user/passkey", "", "", 200, true)
	m.call(a, "POST", "/api/user/passkey/register/begin", "{}", "", 403, false)
	p := m.proof(a, service.VerificationInput{Scope: service.VerificationScopePasskeyRegister, Method: "password", Password: matrixPassword})
	registration := m.call(a, "POST", "/api/user/passkey/register/begin", "{}", p, 200, true)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	finishCeremony := func(begin json.RawMessage, register bool, count uint32) string {
		t.Helper()
		var data struct {
			FlowToken string `json:"flow_token"`
			Options   struct {
				PublicKey struct{ Challenge string } `json:"publicKey"`
			}
		}
		require.NoError(t, json.Unmarshal(begin, &data))
		require.NotEmpty(t, data.Options.PublicKey.Challenge)
		credential := testutil.PasskeyResponse(t, key, data.Options.PublicKey.Challenge, register, count)
		body, err := json.Marshal(map[string]any{"credential": credential, "flow_token": data.FlowToken})
		require.NoError(t, err)
		return string(body)
	}
	a.token = sessionDataField(t, m.call(a, "POST", "/api/user/passkey/register/finish", finishCeremony(registration, true, 0), "", 200, true), "access_token")
	begin := m.call(a, "POST", "/api/user/passkey/verify/begin", `{"scope":"passkey.delete"}`, "", 200, true)
	p = sessionDataField(t, m.call(a, "POST", "/api/user/passkey/verify/finish", finishCeremony(begin, false, 1), "", 200, true), "proof_token")
	a.token = sessionDataField(t, m.call(a, "DELETE", "/api/user/passkey", "", p, 200, true), "access_token")
	// Complete a password change through the same proof-bound endpoint used by the dashboard.
	const newPassword = "New-matrix-Fixture-472!"
	p = m.proof(a, service.VerificationInput{Scope: service.VerificationScopePasswordChange, Method: "password", Password: matrixPassword})
	body, err := json.Marshal(map[string]string{"username": a.name, "original_password": matrixPassword, "password": newPassword})
	require.NoError(t, err)
	rotated := m.call(a, "PUT", "/api/user/self", string(body), p, 200, true)
	a.token = sessionDataField(t, rotated, "access_token")
	fresh := m.login(a.name, newPassword)
	refreshed := m.call(fresh, "POST", "/api/user/auth/refresh", "{}", "", 200, true)
	fresh.token = sessionDataField(t, refreshed, "access_token")
	m.call(fresh, "POST", "/api/user/auth/logout", "{}", "", 200, true)
	m.call(fresh, "GET", "/api/user/sessions", "", "", 401, false)
	backup := m.enrollTOTP(b, matrixPassword)
	status := m.call(b, "GET", "/api/user/2fa/status", "", "", 200, true)
	require.Contains(t, string(status), `"enabled":true`)
	p = m.proof(b, service.VerificationInput{Scope: service.VerificationScopeTwoFADisable, Method: "2fa", Code: backup})
	b.token = sessionDataField(t, m.call(b, "POST", "/api/user/2fa/disable", "{}", p, 200, true), "access_token")
	require.Contains(t, string(m.call(b, "GET", "/api/user/2fa/status", "", "", 200, true)), `"enabled":false`)
}
