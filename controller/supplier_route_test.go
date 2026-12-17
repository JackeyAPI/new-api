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
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const supplierResponseSSE = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
const supplierAstraBody = `{"mode":"single","channel":{"name":"alpha","type":3,"models":"gpt-6.2-astra","model_mapping":"{\"gpt-6.2-astra\":\"astra-deploy\"}","base_url":"https://1.1.1.1","other":"2025-04-01-preview","key":"secret-direct","group":"default","priority":1,"weight":300}}`

func supplierSessionCall(ctx context.Context, identity service.AuthIdentity, role int, handler gin.HandlerFunc, method string, id int, body, proof string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequestWithContext(ctx, method, "/api/channel/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("X-Security-Proof", proof)
	c.Set("id", identity.UserID)
	c.Set("role", role)
	c.Set("username", "supplier-test")
	c.Set("session_id", identity.SessionID)
	c.Set("auth_version", identity.UserAuthVersion)
	c.Set("session_version", identity.SessionVersion)
	if id > 0 {
		c.AddParam("id", strconv.Itoa(id))
	}
	handler(c)
	return w
}

func supplierGrantFixture() model.SupplierGrant {
	return model.SupplierGrant{OwnerUserID: 1720, Enabled: true, Groups: []string{"default"}, Hosts: []string{"1.1.1.1"}, MaxWeight: 300, Revision: 1}
}

func setupSupplierDirect(t *testing.T) (*gorm.DB, service.AuthIdentity) {
	t.Helper()
	db := supplierWriteDB(t)
	g := supplierGrantFixture()
	require.NoError(t, db.Create(&g).Error)
	require.NoError(t, model.PublishUserAuthCache(1720))
	bundle, err := service.CreateLoginSession(1720, "password", "127.0.0.1", "supplier-launch")
	require.NoError(t, err)
	identity, err := service.ParseAccessToken(bundle.AccessToken)
	require.NoError(t, err)
	return db, identity
}

func supplierPeer(t *testing.T, db *gorm.DB) {
	t.Helper()
	ch := &model.Channel{Name: "peer", Type: 1, Key: "peer-fixture", Status: common.ChannelStatusEnabled, Weight: common.GetPointer(uint(100)), Priority: common.GetPointer(int64(1)), Group: "default", Models: "gpt-6.2-astra"}
	require.NoError(t, db.Create(ch).Error)
	require.NoError(t, ch.AddAbilities(db))
}

func TestSupplierGrantBoundToRootSessionAndRevision(t *testing.T) {
	db := supplierWriteDB(t)
	g := supplierGrantFixture()
	g.Revision = 0
	raw, err := common.Marshal(g)
	require.NoError(t, err)
	identity, proof := manageUserProof(t, db, service.VerificationOperation{Scope: service.VerificationScopeSupplierGrant, Context: raw})
	save := func(role int, proof string, body string, ok bool) {
		w := supplierSessionCall(t.Context(), identity, role, PutSupplierGrant, "PUT", 1720, body, proof)
		require.Contains(t, w.Body.String(), fmt.Sprintf("\"success\":%t", ok))
	}
	save(common.RoleAdminUser, proof, string(raw), false)
	save(common.RoleRootUser, "", string(raw), false)
	save(common.RoleRootUser, proof, string(raw), true)
	save(common.RoleRootUser, proof, string(raw), false)
	got, err := model.ReadSupplierGrant(db, 1720)
	require.NoError(t, err)
	require.Equal(t, supplierGrantFixture(), got)
	require.ErrorIs(t, db.Transaction(func(tx *gorm.DB) error { _, err := model.SaveSupplierGrant(tx, &g, identity); return err }), model.ErrChannelWeightConflict)
	disabled := model.SupplierGrant{OwnerUserID: 1720, Groups: []string{}, Hosts: []string{}, Revision: got.Revision}
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { _, err := model.SaveSupplierGrant(tx, &disabled, identity); return err }))
	got, err = model.ReadSupplierGrant(db, 1720)
	require.NoError(t, err)
	require.Equal(t, disabled, got)
	for _, host := range []string{"localhost", "*.azure.com", "127.0.0.1", "169.254.169.254", "10.0.0.1", "https://example.com", "a.example.org/path", "abc.example.org:0", "user@abc.example.org"} {
		require.Empty(t, supplierAuthority(host), host)
	}
	require.Equal(t, "api.example.org:443", supplierAuthority("API.example.org"))
	require.Empty(t, supplierAuthority("100.64.1.1"))
}

func TestSupplierGrantClearedHostsRoundTripAndLaunch(t *testing.T) {
	db, user := setupSupplierDirect(t)
	supplierPeer(t, db)
	g := supplierGrantFixture()
	g.Hosts = []string{}
	raw, err := common.Marshal(g)
	require.NoError(t, err)
	root, proof := manageUserProof(t, db, service.VerificationOperation{Scope: service.VerificationScopeSupplierGrant, Context: raw})
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	saved := supplierSessionCall(ctx, root, common.RoleRootUser, PutSupplierGrant, "PUT", g.OwnerUserID, string(raw), proof)
	require.Contains(t, saved.Body.String(), `"success":true`)
	read := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, GetMySupplierGrant, "GET", 0, "", "")
	var reply struct {
		Data model.SupplierGrant `json:"data"`
	}
	require.NoError(t, common.Unmarshal(read.Body.Bytes(), &reply))
	g.Revision++
	require.Equal(t, g, reply.Data)
	ch := &model.Channel{OwnerUserID: g.OwnerUserID, Group: "default", BaseURL: common.GetPointer("https://api.example.org:8443/v1")}
	require.True(t, supplierRouteAuthorized(reply.Data, ch))

	result := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierAddChannel, "POST", 0, supplierAstraBody, "")
	require.Contains(t, result.Body.String(), `"state":"active"`)
	require.Zero(t, calls.Load())
}

func TestSupplierGrantEmptyHostsKeepsOtherRestrictions(t *testing.T) {
	g := supplierGrantFixture()
	ch := &model.Channel{OwnerUserID: g.OwnerUserID, Group: "default", BaseURL: common.GetPointer("https://api.example.org:8443/v1")}
	g.Hosts = []string{"api.example.org"}
	require.False(t, supplierRouteAuthorized(g, ch))
	g.Hosts = []string{"API.example.org:8443"}
	require.True(t, supplierRouteAuthorized(g, ch))
	for _, invalid := range [][]string{nil, {""}, {" "}, {"*"}} {
		g.Hosts = invalid
		require.Error(t, validateSupplierGrant(g))
		require.False(t, supplierRouteAuthorized(g, ch))
	}

	g.Hosts = []string{}
	require.NoError(t, validateSupplierGrant(g))
	for _, url := range []string{"http://api.example.org", "https://localhost", "https://internal", "https://127.0.0.1", "https://10.0.0.1", "https://[::1]", "https://169.254.169.254", "https://user@api.example.org"} {
		ch.BaseURL = &url
		require.False(t, supplierRouteAuthorized(g, ch), url)
	}
	ch.BaseURL = common.GetPointer("https://api.example.org")
	ch.OwnerUserID++
	require.False(t, supplierRouteAuthorized(g, ch))
	ch.OwnerUserID = g.OwnerUserID
	g.Groups = []string{}
	require.Error(t, validateSupplierGrant(g))
	require.False(t, supplierRouteAuthorized(g, ch))
	g.Groups = []string{"default"}
	g.Enabled = false
	require.False(t, supplierRouteAuthorized(g, ch))
}

func supplierFakeStreams(t *testing.T, reply string) (context.Context, *atomic.Int32) {
	calls := &atomic.Int32{}
	ctx := t.Context()
	return context.WithValue(ctx, OwnedProbeTransportKey{}, probeTestTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.Host != "1.1.1.1" || r.Method != "POST" {
			t.Errorf("wrong mock request target")
		}
		resp := probeTestReply(http.StatusOK, reply)
		resp.Header.Set("Content-Type", "text/event-stream")
		return resp, nil
	})), calls
}

func TestSupplierDirectAndReweight(t *testing.T) {
	db, user := setupSupplierDirect(t)
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	upload := func() *httptest.ResponseRecorder {
		return supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierAddChannel, "POST", 0, supplierAstraBody, "")
	}
	response := upload()
	id := supplierWriteResult(t, response, true).Data.ID
	require.Contains(t, response.Body.String(), `"state":"active"`)
	require.Zero(t, calls.Load())
	require.Equal(t, id, supplierWriteResult(t, upload(), true).Data.ID)
	read := func() *model.Channel {
		var out model.Channel
		require.NoError(t, db.Take(&out, id).Error)
		return &out
	}
	ch := read()
	require.Equal(t, 1, ch.Status)
	require.Equal(t, 300, ch.GetWeight())
	require.Equal(t, int64(1), ch.GetPriority())
	require.Equal(t, "default", ch.Group)
	require.Positive(t, ch.OwnedApprovedAt)
	info := ch.GetOtherInfo()
	require.NotEmpty(t, info["supplier_sync_id"])
	require.NotEmpty(t, info["share_alert_at"])
	require.Equal(t, ch.OwnedApprovedAt, automationNumber(info, "supplier_launch_at"))
	require.Greater(t, model.SupplierGuardUntil(db, ch), common.GetTimestamp())
	require.Empty(t, supplierChannelView(ch)["group"])
	require.Equal(t, "default", supplierChannelView(ch, supplierGrantFixture())["group"])
	patch := func(weight int, ok bool) {
		body := fmt.Sprintf(`{"id":%d,"weight":%d,"priority":1}`, id, weight)
		supplierWriteResult(t, supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierUpdateChannel, "PUT", id, body, ""), ok)
	}
	patch(301, false)
	patch(44, true)
	patch(88, true)
	patch(88, true)
	response = upload()
	require.Contains(t, response.Body.String(), `"state":"active"`)
	require.Equal(t, 300, read().GetWeight())
	patch(88, true)
	require.Equal(t, 88, read().GetWeight())
	require.Equal(t, int64(1), read().GetPriority())
	require.Zero(t, calls.Load())
	var ability model.Ability
	require.NoError(t, db.Where("channel_id = ?", id).Take(&ability).Error)
	require.Equal(t, uint(88), ability.Weight)
	require.True(t, ability.Enabled)
	require.Equal(t, int64(1), *ability.Priority)
	info["automation_state"] = "braked"
	ch.SetOtherInfo(info)
	require.NoError(t, db.Model(ch).Update("other_info", ch.OtherInfo).Error)
	patch(100, true)
	require.NotContains(t, read().GetOtherInfo(), "automation_state")
	patch(8, true)
	require.Equal(t, 8, read().GetWeight())
}

func TestSupplierDirectFailsClosed(t *testing.T) {
	db, user := setupSupplierDirect(t)
	supplierPeer(t, db)
	run := func(ctx context.Context, body, reason string) int {
		w := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierAddChannel, "POST", 0, body, "")
		id := supplierWriteResult(t, w, true).Data.ID
		require.Contains(t, w.Body.String(), reason)
		var ch model.Channel
		require.NoError(t, db.Take(&ch, id).Error)
		require.Equal(t, common.ChannelStatusManuallyDisabled, ch.Status)
		require.Zero(t, ch.GetWeight())
		require.Zero(t, ch.OwnedApprovedAt)
		var count int64
		require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ?", id).Count(&count).Error)
		require.Zero(t, count)
		return id
	}
	ctx, calls := supplierFakeStreams(t, "data: {\"type\":\"response.failed\"}\n\n")
	run(ctx, strings.ReplaceAll(supplierAstraBody, "1.1.1.1", "8.8.8.8"), "invalid_grant")
	run(ctx, strings.ReplaceAll(supplierAstraBody, "gpt-6.2-astra", "no-price-example"), "price_missing")
	require.Zero(t, calls.Load())
	// A policy change between validation and commit invalidates the pending write.
	draft := strings.Replace(supplierAstraBody, `"weight":300`, `"weight":0`, 1)
	id := supplierWriteResult(t, supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierAddChannel, "POST", 0, draft, ""), true).Data.ID
	var ch model.Channel
	require.NoError(t, db.Take(&ch, id).Error)
	plan := planSupplierRoute(ctx, ch, ch, supplierGrantFixture(), supplierRouteInput{Weight: new(10), Group: new("default")})
	require.Equal(t, "pending", plan.result.State)
	require.NoError(t, db.Model(&model.SupplierGrant{}).Where("owner_user_id = ?", 1720).Updates(map[string]any{"enabled": false, "revision": 2}).Error)
	supplierSessionCall(ctx, user, common.RoleChannelAdminUser, plan.commit, "POST", id, "", "")
	require.Equal(t, "invalid_grant", plan.result.Reason)
	require.NoError(t, db.Take(&ch, id).Error)
	require.Zero(t, ch.OwnedApprovedAt)
	require.Zero(t, calls.Load())
}

func TestSupplierVerifiedStreamStatusAndDispatch(t *testing.T) {
	supplierWriteDB(t)
	const chat = "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	for _, tc := range []struct {
		name, reply string
		status      int
		want        error
		success     bool
	}{
		{"gpt-4o-mini", chat, 200, nil, true},
		{"gpt-4o-mini", strings.Replace(chat, "stop", "length", 1), 200, nil, false},
		{"gpt-4o-mini", strings.Split(chat, "[DONE]")[0], 200, nil, false},
		{"gpt-6.2-astra", supplierResponseSSE, 200, nil, true},
		{"gpt-6.2-astra", "event: error\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"rate_limit_exceeded\"}}}\n\n", 200, errSupplierProbeLimited, false},
		{"gpt-6.2-astra", "event: error\n" + supplierResponseSSE, 200, nil, false},
		{"gpt-6.2-astra", `{"error":{"code":"DeploymentNotFound"}}`, 404, errSupplierProbeHard, false},
		{"gpt-6.2-astra", "", 404, nil, false},
		{"gpt-6.2-astra", "", 401, errSupplierProbeHard, false},
		{"gpt-6.2-astra", "", 429, errSupplierProbeLimited, false},
	} {
		ch := model.Channel{Type: 1, OwnerUserID: 0, Key: "probe-stub", BaseURL: common.GetPointer("https://1.1.1.1"), Models: tc.name}
		ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "Bearer probe-stub" || r.URL.Host != "1.1.1.1" {
				t.Error("incorrect upstream address or credential")
			}
			if tc.name == "gpt-6.2-astra" && !strings.HasSuffix(r.URL.Path, "/responses") {
				t.Error("expected Responses protocol")
			}
			resp := probeTestReply(tc.status, tc.reply)
			resp.Header.Set("Content-Type", "text/event-stream")
			return resp, nil
		}))
		err := probeSupplierStream(ctx, &ch)
		if tc.success {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
			}
		}
	}
}

func TestSupplierDirectPATAndAutomationHolds(t *testing.T) {
	db, user := setupSupplierDirect(t)
	supplierPeer(t, db)
	token := model.UserAccessToken{UserId: user.UserID, Name: "fixture", TokenHash: model.AccessTokenFingerprint("nap_fixture"), ExpiresAt: common.GetTimestamp() + 3600}
	require.NoError(t, token.SetScopes([]string{model.SupplierReadScope, model.SupplierWriteScope}))
	require.NoError(t, db.Create(&token).Error)
	mux := gin.New()
	mux.Use(middleware.SupplierAuth(model.SupplierWriteScope))
	mux.POST("/api/channel/", SupplierAddChannel)
	mux.POST("/api/channel/:id/status", SupplierChannelStatus)
	mux.POST("/api/channel/:id/route", SetSupplierRoute)
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, "POST", "https://supplier.jackey.ai/api/channel/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer nap_fixture")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	w := post("", supplierAstraBody)
	id := supplierWriteResult(t, w, true).Data.ID
	require.Contains(t, w.Body.String(), `"state":"active"`)
	require.Zero(t, calls.Load())
	status := strconv.Itoa(id) + "/status"
	route := strconv.Itoa(id) + "/route"
	require.Contains(t, post(status, `{"status":2}`).Body.String(), `"success":true`)
	require.Contains(t, post(status, `{"status":1}`).Body.String(), `"success":true`)
	var row model.Channel
	require.NoError(t, db.Take(&row, id).Error)
	info := row.GetOtherInfo()
	info["automation_state"] = "braked"
	row.SetOtherInfo(info)
	require.NoError(t, db.Model(&row).Update("other_info", row.OtherInfo).Error)
	require.Contains(t, post(status, `{"status":2}`).Body.String(), `"success":true`)
	require.Contains(t, post(status, `{"status":1}`).Body.String(), `"success":true`)
	supplierWriteResult(t, supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SetOwnedChannelStatus, "POST", id, `{"status":1}`, ""), true)
	for _, phase := range []string{"manual", "trial", "isolated", "recovering", "paused"} {
		info["automation_state"] = phase
		row.SetOtherInfo(info)
		require.NoError(t, db.Model(&row).Update("other_info", row.OtherInfo).Error)
		require.Contains(t, post(route, `{"weight":1}`).Body.String(), `"state":"active"`)
		var unlocked model.Channel
		require.NoError(t, db.Take(&unlocked, id).Error)
		require.NotContains(t, unlocked.GetOtherInfo(), "automation_state")
		require.Contains(t, post(status, `{"status":1}`).Body.String(), `"success":true`)
	}
	delete(info, "automation_state")
	row.SetOtherInfo(info)
	require.NoError(t, db.Model(&row).Update("other_info", row.OtherInfo).Error)
	require.NoError(t, db.Model(&model.SupplierGrant{}).Where("owner_user_id = ?", user.UserID).Update("enabled", false).Error)
	supplierWriteResult(t, post(status, `{"status":1}`), false)
	supplierWriteResult(t, post(route, `{"weight":123}`), false)
}

func TestSupplierDirectConcurrentDuplicate(t *testing.T) {
	db, user := setupSupplierDirect(t)
	supplierPeer(t, db)
	ctx, _ := supplierFakeStreams(t, supplierResponseSSE)
	upload := func() *httptest.ResponseRecorder {
		return supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierAddChannel, "POST", 0, supplierAstraBody, "")
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- upload() }()
	second := upload()
	a := supplierWriteResult(t, <-first, true)
	b := supplierWriteResult(t, second, true)
	require.Equal(t, a.Data.ID, b.Data.ID)
	var count int64
	require.NoError(t, db.Model(&model.Channel{}).Where("owner_user_id = ? AND owned_approved_at > 0", 1720).Count(&count).Error)
	require.Equal(t, int64(1), count)
	require.NoError(t, db.Model(&model.SupplierShareGain{}).Where("owner_id = ?", 1720).Count(&count).Error)
	require.Equal(t, int64(1), count)
}

func TestSupplierDirectBatchAndDraftRetry(t *testing.T) {
	db, user := setupSupplierDirect(t)
	supplierPeer(t, db)
	launch := func(ctx context.Context, id int, group string) *httptest.ResponseRecorder {
		return supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SetSupplierRoute, "POST", id, fmt.Sprintf(`{"group":"%s","weight":250}`, group), "")
	}
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	batch := strings.Replace(strings.Replace(supplierAstraBody, "single", "batch", 1), "secret-direct", `secret-first\nsecret-second`, 1)
	resp := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierAddChannel, "POST", 0, batch, "")
	ids := supplierWriteResult(t, resp, true).Data.IDs
	require.Len(t, ids, 2)
	require.Equal(t, 2, strings.Count(resp.Body.String(), `"state":"active"`))
	require.Contains(t, launch(ctx, ids[1], "other").Body.String(), "invalid_grant")
	require.Contains(t, launch(ctx, ids[1], "default").Body.String(), `"state":"active"`)
	require.Zero(t, calls.Load())
	// The second launch crosses the five-minute threshold again. Both remain
	// active, and their actual configured weights are visible on the owner UI.
	response := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, GetOwnedChannels, "GET", 0, "", "")
	require.Contains(t, response.Body.String(), `"weight":250`)
	require.Contains(t, response.Body.String(), `"weight":300`)
	require.Contains(t, response.Body.String(), `"multi_key":false`)
	require.NotContains(t, response.Body.String(), "secret-")
}

func TestSupplierDirectOwnedFormAndKeyRotation(t *testing.T) {
	db, user := setupSupplierDirect(t)
	supplierPeer(t, db)
	const body = `{"name":"owned","type":1,"models":"gpt-6.2-astra","base_url":"https://1.1.1.1","keys":"secret-web","group":"default","priority":1,"weight":270}`
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	resp := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, CreateOwnedChannel, "POST", 0, body, "")
	id := supplierWriteResult(t, resp, true).Data.ID
	require.Contains(t, resp.Body.String(), `"state":"active"`)
	require.Zero(t, calls.Load())
	require.Contains(t, supplierSessionCall(ctx, user, common.RoleChannelAdminUser, UpdateOwnedChannel, "PATCH", id, `{"weight":210}`, "").Body.String(), `"state":"active"`)
	response := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, UpdateOwnedChannelKeys, "PATCH", id, `{"action":"replace","keys":"secret-web-2","expected_type":1,"expected_base_url":"https://1.1.1.1"}`, "")
	supplierWriteResult(t, response, true)
	require.Zero(t, calls.Load())
	supplierWriteResult(t, supplierSessionCall(ctx, user, common.RoleChannelAdminUser, UpdateOwnedChannelKeys, "PATCH", id, `{"action":"append","keys":"secret-web-3","expected_type":1,"expected_base_url":"https://1.1.1.1"}`, ""), true)
	var stored model.Channel
	require.NoError(t, db.Take(&stored, id).Error)
	require.Equal(t, []string{"secret-web-2", "secret-web-3"}, stored.GetKeys())
	require.Equal(t, 210, stored.GetWeight())
	require.Equal(t, int64(1), stored.GetPriority())
	require.True(t, stored.ChannelInfo.IsMultiKey)
}

func TestSupplierSharePreviewUsesOnlyOwnAuthorizedRouteAndNeverWrites(t *testing.T) {
	db, user := setupSupplierDirect(t)
	supplierPeer(t, db)
	var peer model.Channel
	require.NoError(t, db.Where("name = ?", "peer").Take(&peer).Error)
	own := peer
	own.Id = 0
	own.OwnerUserID = 1720
	own.Name = "preview"
	own.Key = "preview-secret"
	own.BaseURL = common.GetPointer("https://1.1.1.1")
	own.OwnedApprovedAt = common.GetTimestamp()
	require.NoError(t, db.Create(&own).Error)
	other := own
	other.Id = 0
	other.Name = "sibling"
	other.Key = "sibling-token"
	require.NoError(t, db.Create(&other).Error)
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	preview := func(id int, body string) string {
		return supplierSessionCall(ctx, user, common.RoleChannelAdminUser, PreviewSupplierRoute, "POST", id, body, "").Body.String()
	}
	for _, id := range []int{peer.Id, 1999999} {
		require.NotContains(t, preview(id, `{"weight":300}`), "owner_before_pct")
	}
	for _, bad := range []string{`{"weight":301}`, `{"weight":100,"group":"private"}`} {
		require.NotContains(t, preview(own.Id, bad), "owner_before_pct")
	}
	resp := preview(own.Id, `{"weight":300}`)
	for _, hidden := range []string{"peer-fixture", "preview-secret", "sibling", "1.1.1.1"} {
		require.NotContains(t, resp, hidden)
	}
	var out struct {
		Data struct {
			Shares []supplierShare `json:"shares"`
		} `json:"data"`
	}
	require.NoError(t, common.UnmarshalJsonStr(resp, &out))
	require.Len(t, out.Data.Shares, 1, resp)
	s := out.Data.Shares[0]
	require.InDelta(t, 100.0/3, s.Before, 0.0001)
	require.InDelta(t, 200.0/3, s.OwnerBefore, 0.0001)
	require.Equal(t, 60.0, s.After)
	require.Equal(t, 80.0, s.OwnerAfter)
	require.True(t, s.Alert)
	var count int64
	require.NoError(t, db.Model(&model.SupplierShareGain{}).Count(&count).Error)
	require.Zero(t, count)
	require.Zero(t, calls.Load())
	var unchanged model.Channel
	require.NoError(t, db.Take(&unchanged, own.Id).Error)
	require.Equal(t, 100, unchanged.GetWeight())
}

func TestSupplierNoRollingAdmissionCap(t *testing.T) {
	db, user := setupSupplierDirect(t)
	supplierPeer(t, db) // W = 100
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	body := strings.Replace(strings.Replace(supplierAstraBody, "single", "batch", 1), "secret-direct", `fixture1\nfixture2\nfixture3`, 1)
	res := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierAddChannel, "POST", 0, body, "")
	ids := supplierWriteResult(t, res, true).Data.IDs
	require.Len(t, ids, 3)
	require.Zero(t, calls.Load())
	var rows []model.Channel
	require.NoError(t, db.Where("id IN ?", ids).Order("id").Find(&rows).Error)
	require.Len(t, rows, 3)
	for _, ch := range rows {
		require.Equal(t, common.ChannelStatusEnabled, ch.Status)
		require.Equal(t, 300, ch.GetWeight())
		require.Equal(t, int64(1), ch.GetPriority())
		require.NotEmpty(t, ch.GetOtherInfo()["share_alert_at"])
	}
	var events []model.SupplierShareGain
	require.NoError(t, db.Where("owner_id = ?", user.UserID).Find(&events).Error)
	require.Len(t, events, 3)
	require.InDelta(t, 0.9, events[0].Gain+events[1].Gain+events[2].Gain, 0.000001)
}

func TestSupplierPriorityStatusAndLockedRoute(t *testing.T) {
	db, user := setupSupplierDirect(t)
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	call := func(h gin.HandlerFunc, method string, id int, body string) *httptest.ResponseRecorder {
		return supplierSessionCall(ctx, user, common.RoleChannelAdminUser, h, method, id, body, "")
	}
	body := strings.Replace(supplierAstraBody, `"priority":1`, `"priority":0,"status":2`, 1)
	id := supplierWriteResult(t, call(SupplierAddChannel, "POST", 0, body), true).Data.ID
	read := func() *model.Channel { var row model.Channel; require.NoError(t, db.Take(&row, id).Error); return &row }
	row := read()
	require.Equal(t, common.ChannelStatusManuallyDisabled, row.Status)
	require.EqualValues(t, 0, row.GetPriority())
	require.Equal(t, 300, row.GetWeight())
	require.Zero(t, automationNumber(row.GetOtherInfo(), "supplier_launch_at"))
	var ability model.Ability
	require.NoError(t, db.Where("channel_id = ?", id).Take(&ability).Error)
	require.False(t, ability.Enabled)
	require.Equal(t, id, supplierWriteResult(t, call(SupplierAddChannel, "POST", 0, strings.Replace(body, "300", "12", 1)), true).Data.ID)
	require.Equal(t, 12, read().GetWeight())
	require.Equal(t, common.ChannelStatusManuallyDisabled, read().Status)
	for _, priority := range []string{"-1", "2", "1.5", "null", `"1"`} {
		supplierWriteResult(t, call(SupplierAddChannel, "POST", 0, strings.Replace(body, `"priority":0`, `"priority":`+priority, 1)), false)
		supplierWriteResult(t, call(UpdateOwnedChannel, "PATCH", id, `{"priority":`+priority+`}`), false)
		supplierWriteResult(t, call(SupplierUpdateChannel, "PUT", 0, fmt.Sprintf(`{"id":%d,"priority":%s}`, id, priority)), false)
		supplierWriteResult(t, call(SetSupplierRoute, "POST", id, `{"weight":12,"priority":`+priority+`}`), false)
	}
	info := read().GetOtherInfo()
	info["automation_state"], info["cooldown_until"] = "isolated", "999999"
	info[model.SKU429RecoveryLeaseKey], info[model.SKU429RecoveryPhaseKey] = "lease", "cooldown"
	row.SetOtherInfo(info)
	// V7 isolation and the legacy lease alone never constitute a platform hold.
	require.NoError(t, db.Model(row).Update("other_info", row.OtherInfo).Error)
	require.Contains(t, call(SupplierChannelStatus, "POST", id, `{"status":1}`).Body.String(), `"success":true`)
	row = read()
	require.False(t, row.PlatformBlocked)
	require.EqualValues(t, 0, row.GetPriority())
	require.Equal(t, common.ChannelStatusEnabled, row.Status)
	require.NotEmpty(t, row.GetOtherInfo()["supplier_sync_id"])
	for _, k := range []string{"automation_state", "cooldown_until", model.SKU429RecoveryLeaseKey, model.SKU429RecoveryPhaseKey, "supplier_awaiting_start"} {
		require.NotContains(t, row.GetOtherInfo(), k)
	}
	require.NoError(t, db.Where("channel_id = ?", id).Take(&ability).Error)
	require.True(t, ability.Enabled)
	require.True(t, row.OwnedRouteMatches("default", "gpt-6.2-astra"))
	version := automationSnapshot(row, supplierGrantFixture(), true, true).Version
	for _, w := range []int{15, 12} {
		require.Contains(t, call(SetSupplierRoute, "POST", id, fmt.Sprintf(`{"weight":%d}`, w)).Body.String(), `"state":"active"`)
	}
	require.Equal(t, 12, read().GetWeight())
	require.EqualValues(t, 0, read().GetPriority())
	require.NotEqual(t, version, automationSnapshot(read(), supplierGrantFixture(), true, true).Version)
	require.Equal(t, automationNumber(row.GetOtherInfo(), "supplier_config_version")+2, automationNumber(read().GetOtherInfo(), "supplier_config_version"))
	// A repeated standard POST can change status alone, without changing weight.
	for _, status := range []int{2, 1} {
		again := strings.Replace(supplierAstraBody, `"priority":1,"weight":300`, fmt.Sprintf(`"status":%d`, status), 1)
		require.Equal(t, id, supplierWriteResult(t, call(SupplierAddChannel, "POST", 0, again), true).Data.ID)
		row = read()
		require.Equal(t, status, row.Status)
		require.EqualValues(t, 0, row.GetPriority())
		require.Equal(t, 12, row.GetWeight())
	}
	snapshot := automationSnapshot(row, supplierGrantFixture(), true, true)
	require.Positive(t, snapshot.ChangedAt)
	require.Equal(t, automationNumber(row.GetOtherInfo(), "supplier_changed_at"), snapshot.ChangedAt)
	cloned := row.GetOtherInfo()
	require.True(t, model.StripManagedChannelInfo(cloned))
	require.NotContains(t, cloned, "supplier_config_version")
	require.NotContains(t, cloned, "supplier_changed_at")
	require.Zero(t, calls.Load())
}

func TestSupplierLiveEditAndAbilities(t *testing.T) {
	saved := ratio_setting.ModelRatio2JSONString()
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(saved)) })
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"gpt-4o":2.5}`))
	db, user := setupSupplierDirect(t)
	previousCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() { common.MemoryCacheEnabled = previousCache })
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	call := func(h gin.HandlerFunc, method string, id int, body string) *httptest.ResponseRecorder {
		return supplierSessionCall(ctx, user, common.RoleChannelAdminUser, h, method, id, body, "")
	}
	body := strings.Replace(supplierAstraBody, `"priority":1,"weight":300`, `"status":1`, 1)
	id := supplierWriteResult(t, call(SupplierAddChannel, "POST", 0, body), true).Data.ID
	read := func() *model.Channel { var ch model.Channel; require.NoError(t, db.Take(&ch, id).Error); return &ch }
	row := read()
	require.Equal(t, 1, row.GetWeight())
	require.EqualValues(t, 1, row.GetPriority())
	require.Equal(t, common.ChannelStatusEnabled, row.Status)
	require.NoError(t, db.Model(&model.SupplierGrant{}).Where("owner_user_id = ?", user.UserID).Updates(map[string]any{"allowed_hosts": "[]", "revision": 2}).Error)
	patch := `{"type":1,"base_url":"https://8.8.8.8","keys":"secret-new","models":"gpt-6.2-astra,gpt-4o","model_mapping":"{\"gpt-4o\":\"alias\"}","tag":"changed","test_model":"gpt-4o","priority":0,"owner_user_id":9999}`
	w := call(UpdateOwnedChannel, "PATCH", id, patch)
	require.Contains(t, w.Body.String(), `"state":"active"`)
	row = read()
	require.Equal(t, user.UserID, row.OwnerUserID)
	require.Equal(t, "https://8.8.8.8", row.GetBaseURL())
	require.Equal(t, 1, row.Type)
	require.Equal(t, "changed", row.GetTag())
	require.JSONEq(t, `{"gpt-4o":"alias"}`, row.GetModelMapping())
	require.True(t, model.IsChannelEnabledForGroupModel("default", "gpt-4o", id))
	var abilities []model.Ability
	require.NoError(t, db.Where("channel_id = ?", id).Find(&abilities).Error)
	require.Len(t, abilities, 2)
	for _, a := range abilities {
		require.True(t, a.Enabled)
		require.EqualValues(t, 0, *a.Priority)
		require.Equal(t, "changed", *a.Tag)
	}
	put := func(fields string, ok bool) {
		supplierWriteResult(t, call(SupplierUpdateChannel, "PUT", 0, fmt.Sprintf(`{"id":%d,%s}`, id, fields)), ok)
	}
	for _, fields := range []string{`"weight":301`, `"group":"unauthorized"`, `"group":"default,default"`, `"models":"not-priced-invalid"`} {
		put(fields, false)
	}
	require.True(t, ownedVerificationMatches(row, read()))
	put(`"priority":1,"models":"gpt-6.2-astra","tag":"prod","weight":5,"owner_user_id":9999`, true)
	row = read()
	require.Equal(t, user.UserID, row.OwnerUserID)
	require.Empty(t, row.GetModelMapping())
	require.Nil(t, row.TestModel)
	require.False(t, model.IsChannelEnabledForGroupModel("default", "gpt-4o", id))
	require.True(t, model.IsChannelEnabledForGroupModel("default", "gpt-6.2-astra", id))
	cached, err := model.CacheGetChannel(id)
	require.NoError(t, err)
	require.Equal(t, 5, cached.GetWeight())
	require.EqualValues(t, 1, cached.GetPriority())
	require.Equal(t, "prod", row.GetTag())
	require.NoError(t, db.Where("channel_id = ?", id).Find(&abilities).Error)
	require.Len(t, abilities, 1)
	require.Equal(t, "gpt-6.2-astra", abilities[0].Model)
	require.EqualValues(t, 1, *abilities[0].Priority)
	require.EqualValues(t, 5, abilities[0].Weight)
	require.NoError(t, db.Model(row).Update("used_quota", 123).Error)
	require.Contains(t, call(SupplierDeleteChannel, "DELETE", id, "").Body.String(), `"success":true`)
	require.NoError(t, db.Where("channel_id = ?", id).Find(&abilities).Error)
	require.False(t, model.IsChannelEnabledForGroupModel("default", "gpt-6.2-astra", id))
	require.Empty(t, abilities)
	require.Zero(t, calls.Load())
}

func TestSupplierPreviouslyAssignedCannotBypassGrantThroughPause(t *testing.T) {
	db, user := setupSupplierDirect(t)
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	id := supplierWriteResult(t, supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierAddChannel, "POST", 0, supplierAstraBody, ""), true).Data.ID
	status := func(h gin.HandlerFunc, s int, ok bool) {
		w := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, h, "POST", id, fmt.Sprintf(`{"status":%d}`, s), "")
		require.Contains(t, w.Body.String(), fmt.Sprintf(`"success":%t`, ok))
	}
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", id).Updates(map[string]any{"platform_blocked": true, "other_info": "{}", "weight": 301}).Error)
	status(SupplierChannelStatus, 2, true)
	var locked model.Channel
	require.NoError(t, db.Take(&locked, id).Error)
	require.True(t, locked.PlatformBlocked)
	// Start a separate legacy grant scenario without a manual platform hold.
	require.NoError(t, db.Model(&locked).Update("platform_blocked", false).Error)
	status(SetOwnedChannelStatus, 1, false)
	status(SupplierChannelStatus, 1, false)
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", id).Updates(map[string]any{"group": "unauthorized", "weight": 2}).Error)
	status(SetOwnedChannelStatus, 1, false)
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", id).Update("group", "default").Error)
	status(SupplierChannelStatus, 1, true)
	require.NoError(t, db.Model(&model.SupplierGrant{}).Where("owner_user_id = ?", user.UserID).Updates(map[string]any{"enabled": false, "revision": 2}).Error)
	status(SetOwnedChannelStatus, 2, true)
	status(SupplierChannelStatus, 1, false)
	require.Zero(t, calls.Load())
}

func TestSupplierBatchAndMultiKeyLiveCache(t *testing.T) {
	db, user := setupSupplierDirect(t)
	ctx, calls := supplierFakeStreams(t, supplierResponseSSE)
	previousCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() { common.MemoryCacheEnabled = previousCache })
	launch := func(handler gin.HandlerFunc, body string, count int, multi bool) {
		t.Helper()
		w := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, handler, "POST", 0, body, "")
		result := supplierWriteResult(t, w, true)
		require.Len(t, result.Data.IDs, count)
		require.Equal(t, count, strings.Count(w.Body.String(), `"state":"active"`), w.Body.String())
		for _, id := range result.Data.IDs {
			require.True(t, model.IsChannelEnabledForGroupModel("default", "gpt-6.2-astra", id))
			row, err := model.CacheGetChannel(id)
			require.NoError(t, err)
			require.Equal(t, multi, row.ChannelInfo.IsMultiKey)
			require.EqualValues(t, 0, row.GetPriority())
			require.Equal(t, 11, row.GetWeight())
			var a model.Ability
			require.NoError(t, db.Where("channel_id = ?", id).Take(&a).Error)
			require.True(t, a.Enabled)
			require.EqualValues(t, 0, *a.Priority)
			if multi {
				require.Len(t, row.GetKeys(), 2)
			}
		}
	}
	launch(CreateOwnedChannel, `{"mode":"batch","name":"multiple","type":1,"keys":"secret-aa\nsecret-bb","models":"gpt-6.2-astra","base_url":"https://1.1.1.1","group":"default","priority":0,"weight":11,"status":1}`, 2, false)
	launch(CreateOwnedChannel, `{"mode":"multi_to_single","name":"multi","type":1,"keys":"secret-cc\nsecret-dd","models":"gpt-6.2-astra","base_url":"https://1.1.1.1","group":"default","priority":0,"weight":11,"status":1}`, 1, true)
	launch(SupplierAddChannel, `{"mode":"multi_to_single","channel":{"name":"api","type":1,"key":"secret-ee\nsecret-ff","models":"gpt-6.2-astra","base_url":"https://1.1.1.1","group":"default","priority":0,"weight":11,"status":1}}`, 1, true)
	require.Zero(t, calls.Load())
}

func TestSupplierPlatformBlockCannotBeClearedByOwner(t *testing.T) {
	db, user := setupSupplierDirect(t)
	previous := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() { common.MemoryCacheEnabled = previous })
	var probes atomic.Int32
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		probes.Add(1)
		return probeTestSuccess(req)
	}))
	call := func(h gin.HandlerFunc, method string, id int, body string) *httptest.ResponseRecorder {
		return supplierSessionCall(ctx, user, common.RoleChannelAdminUser, h, method, id, body, "")
	}
	const input = `{"mode":"single","channel":{"type":1,"name":"mine","key":"secret-test-one","models":"gpt-6.2-astra","base_url":"https://1.1.1.1","group":"default","priority":1,"weight":20}}`
	id := supplierWriteResult(t, call(SupplierAddChannel, "POST", 0, input), true).Data.ID
	id2 := supplierWriteResult(t, call(SupplierAddChannel, "POST", 0, strings.Replace(input, "secret-test-one", "secret-test-two", 1)), true).Data.ID
	load := func(id int) *model.Channel {
		var ch model.Channel
		require.NoError(t, db.Take(&ch, id).Error)
		return &ch
	}
	checkHeld := func() {
		t.Helper()
		ch := load(id)
		require.True(t, ch.PlatformBlocked)
		require.Equal(t, common.ChannelStatusManuallyDisabled, ch.Status)
		require.False(t, model.IsChannelEnabledForGroupModel("default", "gpt-6.2-astra", id))
		var n int64
		require.NoError(t, db.Model(&model.Ability{}).Where("channel_id = ? AND enabled = ?", id, true).Count(&n).Error)
		require.Zero(t, n)
	}
	ch := load(id)
	stale := planSupplierRoute(ctx, *ch, *ch, supplierGrantFixture(), supplierRouteInput{Weight: new(23), Status: new(1)})
	require.Equal(t, "pending", stale.result.State)
	_, err := model.SetPlatformChannelStatuses([]int{id}, common.ChannelStatusManuallyDisabled, "manual operation")
	require.NoError(t, err)
	call(stale.commit, "POST", id, "")
	require.Equal(t, supplierPlatformBlocked, stale.result.Reason)
	checkHeld()
	require.Contains(t, call(SupplierChannelStatus, "POST", id2, `{"status":2}`).Body.String(), `"success":true`)
	for _, op := range []struct {
		name    string
		handler gin.HandlerFunc
		method  string
		id      int
		body    string
	}{
		{"web_status", SetOwnedChannelStatus, "POST", id, `{"status":1}`},
		{"status", SupplierChannelStatus, "POST", id, `{"status":1}`},
		{"batch", SupplierChannelStatus, "POST", 0, fmt.Sprintf(`{"ids":[%d,%d],"status":1}`, id2, id)},
		{"web_edit", UpdateOwnedChannel, "PATCH", id, `{"status":1,"platform_blocked":false,"name":"overwritten"}`},
		{"api_edit", SupplierUpdateChannel, "PUT", 0, fmt.Sprintf(`{"id":%d,"name":"overwritten","status":1,"platform_blocked":false}`, id)},
		{"launch", SetSupplierRoute, "POST", id, `{"weight":44,"status":1}`},
		{"implicit_launch", SetSupplierRoute, "POST", id, `{"weight":44}`},
		{"preview", PreviewSupplierRoute, "POST", id, `{"weight":44,"status":1}`},
		{"reimport", SupplierAddChannel, "POST", 0, input},
		{"web_reimport", CreateOwnedChannel, "POST", 0, `{"name":"other","type":1,"base_url":"https://1.1.1.1","keys":"secret-test-one","models":"gpt-6.2-astra","group":"default","weight":5,"status":1}`},
	} {
		t.Run(op.name, func(t *testing.T) {
			body := call(op.handler, op.method, op.id, op.body).Body.String()
			require.Contains(t, body, `"success":false`)
			require.Contains(t, body, `"code":"platform_blocked"`)
			require.Contains(t, body, errSupplierPlatformBlocked.Error())
		})
	}
	checkHeld()
	require.Equal(t, common.ChannelStatusManuallyDisabled, load(id2).Status)
	require.Equal(t, "mine", load(id).Name)
	require.Equal(t, 20, load(id).GetWeight())
	require.Zero(t, probes.Load())
	for _, w := range []*httptest.ResponseRecorder{
		call(UpdateOwnedChannel, "PATCH", id, `{"name":"fixed","platform_blocked":false}`),
		call(SupplierUpdateChannel, "PUT", 0, fmt.Sprintf(`{"id":%d,"tag":"fixed","platform_blocked":false}`, id)),
		call(SetSupplierRoute, "POST", id, `{"status":2,"priority":0,"weight":16}`),
		call(UpdateOwnedChannelKeys, "PATCH", id, `{"action":"replace","keys":"secret-new","expected_base_url":"https://1.1.1.1","expected_type":1}`),
		call(SupplierChannelStatus, "POST", id, `{"status":2}`),
		call(PauseOwnedChannel, "POST", id, "{}"),
	} {
		require.Contains(t, w.Body.String(), `"success":true`)
	}
	checkHeld()
	updated := load(id)
	require.Equal(t, "fixed", updated.Name)
	require.Equal(t, "fixed", updated.GetTag())
	require.Equal(t, "secret-new", updated.Key)
	require.Equal(t, 16, updated.GetWeight())
	require.EqualValues(t, 0, updated.GetPriority())
	require.Contains(t, call(SupplierChannel, "GET", id, "").Body.String(), `"platform_blocked":true`)
	require.Zero(t, probes.Load())
	require.Contains(t, call(TestOwnedChannelConnectivity, "POST", id, "{}").Body.String(), `"success":true`)
	require.Contains(t, call(SupplierTestChannel, "GET", id, "").Body.String(), `"success":true`)
	require.EqualValues(t, 2, probes.Load())
	checkHeld()
	require.Contains(t, call(SupplierDeleteChannel, "DELETE", id, "").Body.String(), `"success":true`)
	var remaining int64
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", id).Count(&remaining).Error)
	require.Zero(t, remaining)
}
