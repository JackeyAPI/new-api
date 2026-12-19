package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service/authz"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func adminBoundaryRequest(t *testing.T, role int, pat bool, method, route, body string, id int, callback gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(method, route, strings.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	ctx.Set("role", role)
	ctx.Set("id", 2)
	if pat {
		ctx.Set("use_access_token", true)
		ctx.Set("access_token_scopes", []string{"channel:sensitive_write", "user:read", "option:write"})
	}
	ctx.Params = gin.Params{{Key: "id", Value: strconv.Itoa(id)}}
	callback(ctx)
	return w
}

func TestAdminUserDirectoryBoundary(t *testing.T) {
	db := setupManageUserTestDB(t)
	require.NoError(t, authz.Init(db))
	for i, role := range []int{common.RoleRootUser, common.RoleAdminUser, common.RoleChannelAdminUser, common.RoleCommonUser} {
		user := &model.User{Id: i + 1, Username: fmt.Sprintf("account%d", i+1), Role: role, AffCode: fmt.Sprintf("aff%d", i), Setting: `{"webhook_secret":"secret1","bark_url":"secret2","gotify_token":"secret3"}`}
		require.NoError(t, db.Create(user).Error)
	}
	for _, pat := range []bool{false, true} {
		for _, tc := range []struct {
			role  int
			fn    gin.HandlerFunc
			route string
			total int
		}{
			{common.RoleAdminUser, GetAllUsers, "/api/user/?page_size=1&sort_by=id&sort_order=asc", 1},
			{common.RoleAdminUser, SearchUsers, "/api/user/search?keyword=account", 1},
			{common.RoleAdminUser, SearchUsers, "/api/user/search?keyword=1", 0},
			{common.RoleAdminUser, SearchUsers, fmt.Sprintf("/api/user/search?role=%d", common.RoleChannelAdminUser), 0},
			{common.RoleRootUser, GetAllUsers, "/api/user/", 4},
			{common.RoleRootUser, SearchUsers, "/api/user/search?keyword=account", 4},
		} {
			w := adminBoundaryRequest(t, tc.role, pat, "GET", tc.route, "", 0, tc.fn)
			var result struct {
				Success bool
				Data    struct {
					Total int
					Items []model.User
				}
			}
			require.NoError(t, common.Unmarshal(w.Body.Bytes(), &result))
			require.True(t, result.Success)
			require.Equal(t, tc.total, result.Data.Total)
			require.Len(t, result.Data.Items, tc.total)
			if tc.total == 1 {
				require.Equal(t, "account4", result.Data.Items[0].Username)
			}
			for _, credential := range []string{"secret1", "secret2", "secret3"} {
				require.NotContains(t, w.Body.String(), credential)
			}
		}
		for _, role := range []int{common.RoleAdminUser, common.RoleRootUser} {
			w := adminBoundaryRequest(t, role, pat, "GET", "/api/user/4", "", 4, GetUser)
			require.Contains(t, w.Body.String(), `"success":true`)
			for _, credential := range []string{"secret1", "secret2", "secret3"} {
				require.NotContains(t, w.Body.String(), credential)
			}
		}
	}
	var saved model.User
	require.NoError(t, db.First(&saved, 4).Error)
	require.Contains(t, saved.Setting, "secret1")
}

func TestAdminPlatformCredentialBoundary(t *testing.T) {
	db := setupManageUserTestDB(t)
	require.NoError(t, authz.Init(db))
	require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionSensitiveWrite: true, authz.ActionWrite: true}}))
	require.True(t, authz.Can(2, common.RoleAdminUser, authz.ChannelSensitiveWrite))
	for i, fields := range []map[string]any{
		{"base_url": "https://new.example"},
		{"base_url": "https://new.example", "key": "additional", "key_mode": "append"},
		{"setting": `{"proxy":"https://proxy.example"}`},
		{"setting": `{"tls_insecure_skip_verify":true}`},
		{"header_override": `{"X-Example":"changed"}`},
		{"type": constant.ChannelTypeAzure},
		{"BASE_URL": "https://new.example"},
		{"base_url": "https://new.example", "setting": `{"tls_insecure_skip_verify":true}`},
	} {
		c := &model.Channel{Name: "origin", Type: constant.ChannelTypeOpenAI, Key: "first\nsecond", BaseURL: common.GetPointer("https://old.example"), Models: "x", Group: "default", ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2}}
		require.NoError(t, db.Create(c).Error)
		fields["id"] = c.Id
		data, err := common.Marshal(fields)
		require.NoError(t, err)
		for _, actor := range []struct {
			role int
			pat  bool
		}{{common.RoleAdminUser, false}, {common.RoleAdminUser, true}, {common.RoleRootUser, true}} {
			// The positive admin cases use separate rows below. A limited Root
			// token must still be denied even on the two endpoint-only edits.
			if actor.role == common.RoleAdminUser && (i == 0 || i == 2) {
				continue
			}
			w := adminBoundaryRequest(t, actor.role, actor.pat, "PUT", "/api/channel/", string(data), c.Id, UpdateChannel)
			require.Contains(t, w.Body.String(), `"success":false`, "case %d: %s", i, w.Body.String())
			require.NotContains(t, w.Body.String(), "first")
		}
		saved, err := model.GetChannelById(c.Id, true)
		require.NoError(t, err)
		require.Equal(t, c.Key, saved.Key)
		require.Equal(t, c.GetBaseURL(), saved.GetBaseURL())
	}
}

func TestAdminEndpointEditKeepsCredential(t *testing.T) {
	db := setupManageUserTestDB(t)
	require.NoError(t, authz.Init(db))
	require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionSensitiveWrite: true, authz.ActionWrite: true}}))
	for _, pat := range []bool{false, true} {
		for _, multi := range []bool{false, true} {
			ch := model.Channel{Name: "endpoint", Type: constant.ChannelTypeOpenAI, Key: "stored-first", BaseURL: common.GetPointer("https://old.example"), Models: "x", Group: "default"}
			if multi {
				ch.Key += "\nstored-second"
				ch.ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2}
			}
			require.NoError(t, db.Create(&ch).Error)
			for _, tc := range []struct{ fields, url, proxy string }{
				{`"base_url":"https://new.example"`, "https://new.example", ""},
				{`"setting":"{\"proxy\":\"https://proxy.example\"}","key":""`, "https://new.example", "https://proxy.example"},
				{`"base_url":"https://third.example"`, "https://third.example", "https://proxy.example"},
				{`"base_url":"https://next.example","setting":"{\"proxy\":\"\"}"`, "https://next.example", ""},
			} {
				body := fmt.Sprintf(`{"id":%d,%s}`, ch.Id, tc.fields)
				w := adminBoundaryRequest(t, common.RoleAdminUser, pat, "PUT", "/api/channel/", body, ch.Id, UpdateChannel)
				require.Contains(t, w.Body.String(), `"success":true`)
				require.NotContains(t, w.Body.String(), "stored-")
				saved, err := model.GetChannelById(ch.Id, true)
				require.NoError(t, err)
				require.Equal(t, ch.Key, saved.Key)
				require.Equal(t, tc.url, saved.GetBaseURL())
				require.Equal(t, tc.proxy, saved.GetSetting().Proxy)
			}
			body := fmt.Sprintf(`{"id":%d,"base_url":"https://denied.example"}`, ch.Id)
			if !pat {
				require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionWrite: true}}))
			}
			w := adminBoundaryRequest(t, common.RoleAdminUser, pat, "PUT", "/api/channel/", body, ch.Id, func(c *gin.Context) {
				if pat {
					c.Set("access_token_scopes", []string{"channel:write"})
				}
				UpdateChannel(c)
			})
			require.Contains(t, w.Body.String(), `"success":false`)
			saved, err := model.GetChannelById(ch.Id, true)
			require.NoError(t, err)
			require.Equal(t, "https://next.example", saved.GetBaseURL())
			require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionSensitiveWrite: true, authz.ActionWrite: true}}))
		}
	}
}

func TestVertexRegionCredentialBinding(t *testing.T) {
	db := setupManageUserTestDB(t)
	require.NoError(t, authz.Init(db))
	require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionSensitiveWrite: true, authz.ActionWrite: true}}))
	const original = `{"default":"global","demo":"us-central1"}`
	draft := model.Channel{Type: constant.ChannelTypeVertexAi, Models: "demo", Group: "default", Key: "fixture", Other: original}
	require.NoError(t, validateChannel(&draft, true))
	draft.Other = `{"default":"global","not-yet-enabled":"invalid.region"}`
	require.Error(t, validateChannel(&draft, true))

	const changed = `{"default":"global","demo":"eu"}`
	for _, tc := range []struct {
		name, other                 string
		root, token, replace, allow bool
	}{
		{"admin changes override", changed, false, false, false, false},
		{"scoped root token changes default", `{"default":"eu"}`, true, true, false, false},
		{"root changes region", changed, true, false, false, true},
		{"admin supplies replacement", changed, false, false, true, true},
		{"reordered JSON", `{"demo":"us-central1", "default":"global"}`, false, false, false, true},
		{"invalid default", `{"default":"not.a.region"}`, true, false, false, false},
		{"invalid override", `{"default":"global","demo":"bad/region"}`, false, false, true, false},
		{"non string override", `{"default":"us","demo":42}`, true, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := &model.Channel{Name: "vertex", Type: constant.ChannelTypeVertexAi, Other: original, Key: "stored-credential", Models: "demo", Group: "default"}
			require.NoError(t, db.Create(ch).Error)
			// A partial edit need not include the channel type.
			fields := map[string]any{"id": ch.Id, "other": tc.other}
			if tc.replace {
				fields["key"] = "replacement"
			}
			role := common.RoleAdminUser
			if tc.root {
				role = common.RoleRootUser
			}
			data, err := common.Marshal(fields)
			require.NoError(t, err)
			w := adminBoundaryRequest(t, role, tc.token, "PUT", "/api/channel/", string(data), ch.Id, UpdateChannel)
			require.Contains(t, w.Body.String(), fmt.Sprintf(`"success":%t`, tc.allow))
			require.NotContains(t, w.Body.String(), ch.Key)
			saved, err := model.GetChannelById(ch.Id, true)
			require.NoError(t, err)
			wantOther, wantKey := original, ch.Key
			if tc.allow {
				wantOther = tc.other
				if tc.replace {
					wantKey = "replacement"
				}
			}
			require.Equal(t, wantOther, saved.Other)
			require.Equal(t, wantKey, saved.Key)
		})
	}

	azure := &model.Channel{Name: "azure", Type: constant.ChannelTypeAzure, Key: "azure-key", Other: "v1", Group: "default", Models: "demo"}
	require.NoError(t, db.Create(azure).Error)
	w := adminBoundaryRequest(t, common.RoleAdminUser, false, "PUT", "/api/channel/", fmt.Sprintf(`{"id":%d,"other":"2024-10-21"}`, azure.Id), azure.Id, UpdateChannel)
	require.Contains(t, w.Body.String(), `"success":true`)
	saved, err := model.GetChannelById(azure.Id, true)
	require.NoError(t, err)
	require.Equal(t, "2024-10-21", saved.Other)
	require.Equal(t, azure.Key, saved.Key)
}

func TestAdminPlatformCopyRequiresCredentials(t *testing.T) {
	db := setupManageUserTestDB(t)
	original := &model.Channel{Name: "copy-source", Type: constant.ChannelTypeOpenAI, Key: "fixture", BaseURL: common.GetPointer("https://stored.example"), Setting: common.GetPointer(`{"proxy":"https://example.org"}`), HeaderOverride: common.GetPointer(`{"Authorization":"secret"}`), ParamOverride: common.GetPointer(`{"auth":"token"}`), Models: "example", Group: "default"}
	require.NoError(t, db.Create(original).Error)
	for _, actor := range []struct {
		role         int
		pat, omitted bool
	}{{common.RoleAdminUser, false, true}, {common.RoleAdminUser, true, true}, {common.RoleRootUser, true, true}, {common.RoleRootUser, false, false}} {
		w := adminBoundaryRequest(t, actor.role, actor.pat, "POST", "/api/channel/copy/1", "", original.Id, CopyChannel)
		var result struct {
			Success bool
			Data    struct {
				ID       int
				Requires bool `json:"requires_credentials"`
			}
		}
		require.NoError(t, common.Unmarshal(w.Body.Bytes(), &result))
		require.True(t, result.Success, w.Body.String())
		require.Equal(t, actor.omitted, result.Data.Requires)
		copy, err := model.GetChannelById(result.Data.ID, true)
		require.NoError(t, err)
		if !actor.omitted {
			require.Equal(t, original.Key, copy.Key)
			continue
		}
		require.Empty(t, copy.Key)
		require.Empty(t, copy.GetSetting().Proxy)
		require.Nil(t, copy.HeaderOverride)
		require.Nil(t, copy.ParamOverride)
		require.Equal(t, common.ChannelStatusManuallyDisabled, copy.Status)
		w = adminBoundaryRequest(t, common.RoleRootUser, false, "POST", fmt.Sprintf("/api/channel/%d/status", copy.Id), `{"status":1}`, copy.Id, UpdateChannelStatus)
		require.Contains(t, w.Body.String(), `"success":false`)
		require.Contains(t, w.Body.String(), fmt.Sprintf("Channel #%d", copy.Id))
		var enabled int64
		require.NoError(t, db.Model(&model.Ability{}).Where("channel_id=? AND enabled=?", copy.Id, true).Count(&enabled).Error)
		require.Zero(t, enabled)
	}
}

func TestPlatformEnableRequiresStoredKey(t *testing.T) {
	db := setupManageUserTestDB(t)
	channels := []model.Channel{
		{Name: "valid", Key: "fixture"},
		{Name: "blank", Key: " \t\n"},
	}
	for i := range channels {
		ch := &channels[i]
		ch.Type, ch.Models, ch.Group = constant.ChannelTypeAzure, "demo", "default"
		ch.Tag, ch.Status = new("T6"), common.ChannelStatusManuallyDisabled
		require.NoError(t, ch.Insert())
	}
	batch := fmt.Sprintf(`{"ids":[%d,%d],"status":1}`, channels[0].Id, channels[1].Id)
	for _, tc := range []struct {
		path, body string
		handler    gin.HandlerFunc
	}{
		{"/api/channel/status/batch", batch, BatchUpdateChannelStatus},
		{"/api/channel/tag/enabled", `{"tag":"T6"}`, EnableTagChannels},
	} {
		w := adminBoundaryRequest(t, common.RoleRootUser, false, "POST", tc.path, tc.body, 0, tc.handler)
		require.Contains(t, w.Body.String(), `"success":false`)
		require.Contains(t, w.Body.String(), fmt.Sprintf("Channel #%d", channels[1].Id))
		var count int64
		require.NoError(t, db.Model(&model.Channel{}).Where("status = ?", common.ChannelStatusManuallyDisabled).Count(&count).Error)
		require.EqualValues(t, 2, count)
		require.NoError(t, db.Model(&model.Ability{}).Where("enabled = ?", true).Count(&count).Error)
		require.Zero(t, count)
	}
	require.NoError(t, db.Model(&channels[1]).Update("key", "replacement").Error)
	w := adminBoundaryRequest(t, common.RoleRootUser, false, "POST", "/api/channel/status/batch", batch, 0, BatchUpdateChannelStatus)
	require.Contains(t, w.Body.String(), `"success":true`)
	var enabled int64
	require.NoError(t, db.Model(&model.Ability{}).Where("enabled = ?", true).Count(&enabled).Error)
	require.EqualValues(t, 2, enabled)
}

func TestPlatformEnableAllowsKeylessLoginPlugin(t *testing.T) {
	setupProviderPluginControllerTest(t, "enable-login")
	require.NoError(t, model.DB.AutoMigrate(&model.SystemTask{}))
	ch := insertPluginChannel(t, "enable-login", "https://vendor.example", "", false)
	for _, status := range []int{common.ChannelStatusManuallyDisabled, common.ChannelStatusEnabled} {
		ids, err := model.SetPlatformChannelStatuses([]int{ch.Id}, status, "manual operation")
		require.NoError(t, err)
		require.Equal(t, []int{ch.Id}, ids)
	}
}

func TestAdminRatioSyncRejectsUntrustedSources(t *testing.T) {
	db := setupManageUserTestDB(t)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(403) }))
	defer server.Close()
	c := &model.Channel{Name: "local", Type: constant.ChannelTypeOpenAI, Key: "fixture", BaseURL: common.GetPointer(server.URL)}
	require.NoError(t, db.Create(c).Error)
	for _, endpoint := range []string{"openrouter", "/api/pricing", server.URL + "/endpoint"} {
		data, err := common.Marshal(map[string]any{"upstreams": []any{map[string]any{"id": c.Id, "base_url": server.URL, "endpoint": endpoint}}})
		require.NoError(t, err)
		w := adminBoundaryRequest(t, common.RoleRootUser, true, "POST", "/api/ratio_sync/fetch", string(data), 0, FetchUpstreamRatios)
		require.NotContains(t, w.Body.String(), "fixture")
		require.Zero(t, hits.Load())
	}
}

func TestAdminCredentialRoutingEditsAndTagProtection(t *testing.T) {
	db := setupManageUserTestDB(t)
	require.NoError(t, authz.Init(db))
	require.NoError(t, authz.SetUserPermissions(2, authz.PermissionsMap{authz.ResourceChannel: {authz.ActionSensitiveWrite: true, authz.ActionWrite: true}}))
	original := &model.Channel{Name: "test", Tag: common.GetPointer("team"), Type: constant.ChannelTypeOpenAI, Key: "fixture", BaseURL: common.GetPointer("https://stored.example"), Models: "example", Group: "default"}
	require.NoError(t, db.Create(original).Error)
	for _, tc := range []struct {
		role       int
		body, want string
	}{
		{common.RoleAdminUser, `"name":"updated","weight":21`, "fixture"},
		{common.RoleAdminUser, `"base_url":"https://changed.example","key":"replacement"`, "replacement"},
		{common.RoleRootUser, `"base_url":"https://root.example"`, "replacement"},
	} {
		w := adminBoundaryRequest(t, tc.role, false, "PUT", "/api/channel/", fmt.Sprintf(`{"id":%d,%s}`, original.Id, tc.body), original.Id, UpdateChannel)
		require.Contains(t, w.Body.String(), `"success":true`, w.Body.String())
		saved, err := model.GetChannelById(original.Id, true)
		require.NoError(t, err)
		require.Equal(t, tc.want, saved.Key)
	}
	w := adminBoundaryRequest(t, common.RoleAdminUser, false, "PUT", "/api/channel/tag", `{"tag":"team","header_override":"{\"X-Test\":\"test\"}"}`, original.Id, EditTagChannels)
	require.Contains(t, w.Body.String(), `"success":false`)
	saved, err := model.GetChannelById(original.Id, true)
	require.NoError(t, err)
	require.Nil(t, saved.HeaderOverride)
	require.Equal(t, "https://root.example", saved.GetBaseURL())
}

func TestRatioSyncChannelBindings(t *testing.T) {
	db := setupManageUserTestDB(t)
	type captured struct{ path, auth string }
	calls := make(chan captured, 3)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- captured{r.URL.Path, r.Header.Get("Authorization")}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	for i, kind := range []int{constant.ChannelTypeOpenRouter, constant.ChannelTypeOpenAI} {
		ch := &model.Channel{Id: i + 1, Name: fmt.Sprintf("saved%d", i), Type: kind, Key: "fixture", BaseURL: &server.URL}
		require.NoError(t, db.Create(ch).Error)
	}
	fetch := func(c *gin.Context) {
		fetchUpstreamRatios(c, func(_ context.Context, raw string, _ string) (*http.Client, error) {
			if !strings.HasPrefix(raw, server.URL+"/") {
				return nil, fmt.Errorf("unexpected origin")
			}
			return server.Client(), nil
		})
	}
	for _, tc := range []struct {
		id       int
		endpoint string
		want     *captured
	}{
		{1, "openrouter", &captured{"/v1/models", "Bearer fixture"}},
		{1, "/pricing", &captured{"/pricing", ""}},
		{2, "/pricing", &captured{"/pricing", ""}},
		{2, "openrouter", nil},
		{2, "https://unused.invalid/api/pricing", nil},
		{2, "//unused.invalid/path", nil},
		{0, "/pricing", nil},
		{3, "/pricing", nil},
	} {
		data, err := common.Marshal(map[string]any{"upstreams": []dto.UpstreamDTO{{ID: tc.id, Name: "edited", BaseURL: "https://unused.invalid", Endpoint: tc.endpoint}}})
		require.NoError(t, err)
		adminBoundaryRequest(t, common.RoleRootUser, true, "POST", "/api/ratio_sync/fetch", string(data), 0, fetch)
		if tc.want == nil {
			require.Empty(t, calls)
			continue
		}
		require.Len(t, calls, 1)
		require.Equal(t, *tc.want, <-calls)
	}
	for _, id := range []int{officialRatioPresetID, modelsDevPresetID} {
		u, channel, err := ratioSyncSource(t.Context(), dto.UpstreamDTO{ID: id, BaseURL: "https://unused.invalid", Endpoint: "openrouter"})
		require.NoError(t, err)
		require.Nil(t, channel)
		require.NotContains(t, u, "unused.invalid")
	}
	for _, body := range []any{map[string]any{"channel_ids": make([]int, 257)}, map[string]any{"channel_ids": []int{2}, "timeout": 31}} {
		data, err := common.Marshal(body)
		require.NoError(t, err)
		res := adminBoundaryRequest(t, common.RoleRootUser, true, "POST", "/api/ratio_sync/fetch", string(data), 0, fetch)
		require.Equal(t, http.StatusBadRequest, res.Code)
	}
}
