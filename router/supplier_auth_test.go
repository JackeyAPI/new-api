package router

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Part of TestOwnedChannelRealSessionMatrix. Use the actual logged-in
// dashboard sessions and password proofs, not pre-populated Gin contexts.
func (m sessionMatrix) verifySupplierAuth(a, b, root *matrixSession, ownerID, own, other int) {
	t := m.t
	t.Helper()
	const tokens = "/api/user/access_tokens"
	m.call(a, "GET", tokens, "", "", 200, true)
	m.call(a, "POST", tokens, "{}", "", 400, false)
	catalog := string(m.call(a, "GET", tokens+"/catalog", "", "", 200, true))
	require.Contains(t, catalog, `"resource":"owned_channel"`)
	require.NotContains(t, catalog, `"resource":"channel"`)
	end := common.GetTimestamp() + 3600*2
	body := fmt.Sprintf(`{"name":"loader","scopes":["owned_channel:read"],"expires_at":%d}`, end)
	m.call(a, "POST", tokens, body, "", 403, false)
	m.call(root, "POST", tokens, body, "", 400, false)
	proof := func(scope string, op any) string {
		t.Helper()
		ctx, err := common.Marshal(op)
		require.NoError(t, err)
		return m.proof(a, service.VerificationInput{Method: "password", Scope: scope, Password: matrixPassword, Context: ctx})
	}
	issue := proof(service.VerificationScopeAccessTokenGenerate, service.AccessTokenGenerateContext{
		Scopes: []string{model.SupplierReadScope}, ExpiresAt: end,
	})
	result := m.call(a, "POST", tokens, body, issue, 200, true)
	raw := sessionDataField(t, result, "token")
	var created struct{ Item struct{ ID int } }
	require.NoError(t, common.Unmarshal(result, &created))
	id := created.Item.ID
	require.Positive(t, id)
	item := tokens + "/" + strconv.Itoa(id)
	require.NotContains(t, string(m.call(a, "GET", tokens, "", "", 200, true)), raw)
	m.call(b, "DELETE", item, "", "", 404, false)
	pat := &matrixSession{name: "supplier-PAT", token: raw}
	for _, path := range []string{tokens, "/api/user/self", "/api/channel/", "/api/owned-channel/", "/v1/models"} {
		m.call(pat, "GET", path, "", "", 401, false)
	}
	handler, err := WithSupplierAPI(m.api)
	require.NoError(t, err)
	request := func(credential, method, path string, headerID, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, "https://supplier.jackey.ai"+path, nil)
		req.Header.Set("Authorization", "Bearer "+credential)
		if headerID > 0 {
			req.Header.Set("New-Api-User", strconv.Itoa(headerID))
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		require.Equal(t, status, w.Code, "%s %s", method, path)
		require.NotContains(t, w.Body.String(), credential)
		return w.Body.String()
	}
	const path = "/api/channel/"
	request(a.token, "GET", path, 0, 401)
	request(root.token, "GET", path, 0, 401)
	request(raw, "GET", path, ownerID+1, 403)
	require.Contains(t, request(raw, "GET", path+strconv.Itoa(own), ownerID, 200), `"success":true`)
	request(raw, "GET", path+strconv.Itoa(other), 0, 404)
	request(raw, "POST", path, 0, 403)
	request(raw, "PUT", path+"tag", 0, 403)
	for _, suffix := range []string{"batch/tag", "tag/enabled", "tag/disabled", "copy/" + strconv.Itoa(own)} {
		request(raw, "POST", path+suffix, 0, 403)
	}
	for _, suffix := range []string{"test", "update_balance", "update_balance/" + strconv.Itoa(own)} {
		request(raw, "GET", path+suffix, 0, 403)
	}
	self := request(raw, "GET", "/api/user/self", 0, 200)
	require.Contains(t, self, `"username":"supplier-a"`)
	require.NotContains(t, self, `"group"`)
	require.NotContains(t, self, `"quota"`)
	require.Contains(t, request(raw, "GET", "/api/group/", 0, 200), `"data":[]`)
	require.Contains(t, request(raw, "GET", "/api/user/groups", 0, 200), `"data":{}`)
	request(raw, "GET", "/api/status", 0, 200)
	request(raw, "GET", "/api/user/access_tokens", 0, 404)
	scopes := []string{model.SupplierReadScope, model.SupplierWriteScope}
	edit := proof(service.VerificationScopeAccessTokenUpdate, service.AccessTokenUpdateContext{TokenID: id, Scopes: scopes})
	m.call(a, "PATCH", item, `{"name":"loader","scopes":["owned_channel:read","owned_channel:write"]}`, edit, 200, true)
	request(raw, "GET", path, 0, 200)
	request(raw, "DELETE", path+strconv.Itoa(other), 0, 404)
	verifySupplierUploader(t, handler, raw, ownerID, other)
	revoke := proof(service.VerificationScopeAccessTokenRevoke, service.AccessTokenRevokeContext{TokenID: id})
	m.call(a, "DELETE", item, "", revoke, 200, true)
	request(raw, "GET", path, 0, 401)
}

func verifySupplierUploader(t *testing.T, handler http.Handler, raw string, owner, foreign int) {
	t.Helper()
	const path = "/api/channel/"
	const body = `{"mode":"single","channel":{"name":"import-check","type":1,"key":"private-fixture-only","base_url":"https://1.1.1.1","models":"gpt-6.2-astra","owner_user_id":999999,"status":1,"priority":0,"weight":98,"group":"other-sku"}}`
	call := func(method, uri, body string, status int, ok bool) string {
		t.Helper()
		r := httptest.NewRequest(method, "https://Supplier.Jackey.AI:443"+uri, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), controller.OwnedProbeTransportKey{}, matrixProbeTransport{}))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+raw)
		r.Header.Set("New-Api-User", strconv.Itoa(owner))
		r.Header.Set("X-Forwarded-Host", "jackey.ai")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var result matrixResult
		require.NoError(t, common.Unmarshal(w.Body.Bytes(), &result))
		require.Equal(t, status, w.Code, uri)
		require.Equal(t, ok, result.Success, "%s %s %s", method, uri, result.Message)
		for _, hidden := range []string{raw, "private-fixture-only", "other-sku", "review-group", "shared-reviewed-model"} {
			require.NotContains(t, w.Body.String(), hidden)
		}
		return string(result.Data)
	}
	var item struct{ ID int }
	require.NoError(t, common.UnmarshalJsonStr(call("POST", path, body, 200, true), &item))
	require.Positive(t, item.ID)
	id := strconv.Itoa(item.ID)
	require.Contains(t, call("POST", "/api/channel", body, 200, true), `"id":`+id)
	require.Contains(t, call("GET", path+"search?keyword=import-check", "", 200, true), `"total":1`)
	require.Contains(t, call("GET", path+id, "", 200, true), `"name":"import-check"`)
	require.Contains(t, call("GET", path+"fetch_models/"+id, "", 200, true), "supplier-inventory-model")
	call("GET", path+"test/"+id+"?model=gpt-6.2-astra&endpoint_type=openai", "", 200, true)
	update := `{"id":` + id + `,"name":"import-renamed","priority":0,"group":"other-sku","weight":999,"owner_user_id":1000}`
	require.Contains(t, call("PUT", path, update, 200, true), "import-renamed")
	row, err := model.GetChannelById(item.ID, false)
	require.NoError(t, err)
	require.Equal(t, owner, row.OwnerUserID)
	require.Empty(t, row.Group)
	require.Zero(t, row.GetWeight())
	require.Zero(t, row.GetPriority())
	require.Zero(t, row.OwnedApprovedAt)
	require.Equal(t, common.ChannelStatusManuallyDisabled, row.Status)
	call("PUT", path, fmt.Sprintf(`{"id":%d,"name":"wrong-owner"}`, foreign), 404, false)
	call("POST", path+"batch", fmt.Sprintf(`{"ids":[%d,%d]}`, item.ID, foreign), 404, false)
	call("GET", path+id, "", 200, true)
	call("POST", path+id+"/key", "{}", 404, false)
	call("POST", path+"weights/apply", "{}", 404, false)
	call("POST", path+"priority/reorder", "{}", 404, false)
	call("GET", "/api/log/?channel="+id, "", 200, true)
	call("GET", "/api/log/?channel="+strconv.Itoa(foreign), "", 404, false)
	call("DELETE", "/api/log/", "", 404, false)
	call("POST", path+"copy/"+strconv.Itoa(foreign), "{}", 404, false)
	call("POST", path+"batch/tag", `{"ids":[`+id+`],"tag":"imported"}`, 200, true)
	require.Contains(t, call("GET", path+id, "", 200, true), `"tag":"imported"`)
	require.Contains(t, call("GET", path+"tag/models?tag=imported", "", 200, true), "gpt-6.2-astra")
	call("PUT", path+"tag", `{"tag":"imported","new_tag":"renamed"}`, 200, true)
	require.Contains(t, call("GET", path+id, "", 200, true), `"tag":"renamed"`)
	call("PUT", path+"tag", `{"tag":"renamed","new_tag":"imported"}`, 200, true)
	call("POST", path+"tag/disabled", `{"tag":"imported"}`, 200, true)
	call("POST", path+"tag/enabled", `{"tag":"imported"}`, 200, false)
	call("GET", "/api/log/stat?channel="+id, "", 200, true)
	call("GET", "/api/log/search?channel="+id, "", 200, true)
	// This uploader has no admission grant. Advanced fields must never
	// implicitly activate a draft or return credentials through the read API.
	call("PUT", path, `{"id":`+id+`,"header_override":"{\"X-Provider\":\"private-fixture-only\"}","proxy":"socks5://1.1.1.1:1080","base_url":"https://8.8.8.8"}`, 200, true)
	require.Contains(t, call("GET", path+id, "", 200, true), `"has_proxy":true`)
	var clone struct{ ID int }
	require.NoError(t, common.UnmarshalJsonStr(call("POST", path+"copy/"+id, "{}", 200, true), &clone))
	require.Positive(t, clone.ID)
	require.NotEqual(t, item.ID, clone.ID)
	call("DELETE", path+strconv.Itoa(clone.ID), "", 200, true)
	call("POST", "/v1/chat/completions", "{}", 404, false)
	call("DELETE", path+id, "", 200, true)
	call("GET", path+id, "", 404, false)
}

// Compare the original dashboard handler and the production host dispatcher
// with the same ordinary admin and credentials, using an isolated local database.
func (m sessionMatrix) verifyMainHostChannelAdmin(admin *matrixSession, uid, ownedID int) {
	t := m.t
	t.Helper()
	wrapped, err := WithSupplierAPI(m.api)
	require.NoError(t, err)
	const root = "/api/channel/"
	const form = `{"mode":"single","channel":{"name":"main-admin-fixture","type":1,"base_url":"https://1.1.1.1","key":"fixture-main-only","models":"gpt-6.2-astra","group":"test-original","priority":3,"weight":16}}`
	request := func(h http.Handler, host, credential, method, path, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, "https://"+host+root+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+credential)
		req.Header.Set("New-Api-User", strconv.Itoa(uid))
		req.Header.Set("X-Forwarded-Host", supplierHost)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var res matrixResult
		require.NoError(t, common.Unmarshal(w.Body.Bytes(), &res))
		require.Equal(t, status, w.Code, "%s %s %s: %s", method, host, path, res.Message)
		require.Equal(t, status == 200, res.Success, "%s %s %s: %s", method, host, path, res.Message)
		require.NotContains(t, w.Body.String(), credential)
		require.NotContains(t, w.Body.String(), "fixture-main-only")
		return string(res.Data)
	}
	for _, h := range []http.Handler{m.api, wrapped} {
		request(h, "jackey.ai", admin.token, "POST", "", form, 403)
	}
	require.NoError(t, authz.SetUserPermissions(uid, authz.PermissionsMap{authz.ResourceChannel: {
		authz.ActionRead: true, authz.ActionOperate: true, authz.ActionWrite: true, authz.ActionSensitiveWrite: true,
	}}))
	defer func() { require.NoError(t, authz.ClearUserPermissions(uid)) }()
	issue := func(name string, scopes ...string) string {
		t.Helper()
		suffix, err := common.GenerateRandomCharsKey(43)
		require.NoError(t, err)
		raw := model.AccessTokenPrefix + suffix
		pat := &model.UserAccessToken{Name: name, TokenHash: model.AccessTokenFingerprint(raw), TokenHint: model.AccessTokenHint(raw)}
		require.NoError(t, pat.SetScopes(scopes))
		require.NoError(t, model.CreateUserAccessToken(uid, pat, 10))
		return raw
	}
	raw := issue("existing-admin", "channel:read", "channel:operate", "channel:write", "channel:sensitive_write")
	readOnly := issue("read-only", "channel:read")
	request(wrapped, "jackey.ai", readOnly, "GET", strconv.Itoa(ownedID), "", 200)
	request(wrapped, "jackey.ai", readOnly, "PUT", "tag", `{"tag":"reviewed","weight":7}`, 403)
	legacy, err := common.GenerateRandomCharsKey(32)
	require.NoError(t, err)
	require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", uid).Update("access_token", legacy).Error)
	request(wrapped, supplierHost, admin.token, "GET", "", "", 401)
	request(wrapped, supplierHost, raw, "GET", "", "", 403)
	request(wrapped, supplierHost, legacy, "GET", "", "", 401)
	for _, auth := range []struct{ name, token string }{{"session", admin.token}, {"PAT", raw}, {"legacy", legacy}} {
		for _, route := range []struct {
			name string
			h    http.Handler
		}{{"original", m.api}, {"wrapped", wrapped}} {
			t.Logf("jackey.ai ordinary admin %s %s", auth.name, route.name)
			call := func(method, path, body string, status int) string {
				t.Helper()
				return request(route.h, "jackey.ai", auth.token, method, path, body, status)
			}
			require.Contains(t, call("GET", strconv.Itoa(ownedID), "", 200), "shared-reviewed-model")
			var created struct{ ID int }
			require.NoError(t, common.UnmarshalJsonStr(call("POST", "", form, 200), &created))
			require.Positive(t, created.ID)
			id := strconv.Itoa(created.ID)
			require.Contains(t, call("GET", "", "", 200), "main-admin-fixture")
			require.Contains(t, call("GET", "search?keyword=main-admin-fixture", "", 200), `"total":1`)
			require.Contains(t, call("GET", id, "", 200), `"group":"test-original"`)
			call("PUT", "", `{"id":`+id+`,"group":"test-edited","priority":9,"weight":27}`, 200)
			call("POST", id+"/status", `{"status":2}`, 200)
			row, err := model.GetChannelById(created.ID, false)
			require.NoError(t, err)
			require.Zero(t, row.OwnerUserID)
			require.Equal(t, "test-edited", row.Group)
			require.EqualValues(t, 9, row.GetPriority())
			require.Equal(t, 27, row.GetWeight())
			require.Equal(t, common.ChannelStatusManuallyDisabled, row.Status)
			call("POST", id+"/status", `{"status":1}`, 200)
			require.Contains(t, call("GET", id, "", 200), `"status":1`)
			call("POST", id+"/key", "{}", 403)
			call("GET", "weights", "", 403)
			call("DELETE", id, "", 200)
			batch := strings.Replace(form, `"single"`, `"batch"`, 1)
			batch = strings.Replace(batch, "fixture-main-only", `fixture-main-only-A\nfixture-main-only-B`, 1)
			var imported struct{ IDs []int }
			require.NoError(t, common.UnmarshalJsonStr(call("POST", "", batch, 200), &imported))
			require.Len(t, imported.IDs, 2)
			require.NotEqual(t, imported.IDs[0], imported.IDs[1])
			call("POST", "batch/tag", fmt.Sprintf(`{"ids":[%d,%d],"tag":"main-admin-tag"}`, imported.IDs[0], imported.IDs[1]), 200)
			call("PUT", "tag", `{"tag":"main-admin-tag","weight":0,"priority":4}`, 200)
			call("PUT", "tag", `{"tag":"main-admin-tag","weight":null,"priority":5}`, 200)
			for _, channelID := range imported.IDs {
				updated, err := model.GetChannelById(channelID, false)
				require.NoError(t, err)
				assert.Zero(t, updated.GetWeight())
				assert.EqualValues(t, 5, updated.GetPriority())
			}
			call("POST", "batch", fmt.Sprintf(`{"ids":[%d,%d]}`, imported.IDs[0], imported.IDs[1]), 200)
			require.Contains(t, call("GET", "search?keyword=main-admin-fixture", "", 200), `"total":0`)
		}
	}
}

func TestSupplierHostDispatch(t *testing.T) {
	handler, err := WithSupplierAPI(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	require.NoError(t, err)
	for host, status := range map[string]int{"jackey.ai": 204, "api.jackey.ai": 204, "supplier.jackey.ai.invalid": 204, "SUPPLIER.jackey.ai.": 404, "supplier.jackey.ai:443": 404} {
		r := httptest.NewRequest("GET", "https://"+host+"/health", nil)
		r.Header.Set("X-Forwarded-Host", "supplier.jackey.ai")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		require.Equal(t, status, w.Code, host)
	}
}
