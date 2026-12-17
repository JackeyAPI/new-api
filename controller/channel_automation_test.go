package controller

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/wsmanager"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupAutomation(t *testing.T) (*model.Channel, *model.Channel) {
	t.Helper()
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.AutomationTransfer{}))
	oldGroups, err := common.Marshal(ratio_setting.GetGroupRatioCopy())
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"SKU-5648":1}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(string(oldGroups))) })
	cfg := operation_setting.GetChannelAffinitySetting()
	orig := cfg.Enabled
	cfg.Enabled = false
	t.Cleanup(func() { cfg.Enabled = orig })
	candidate := &model.Channel{Name: "test-a", Type: 1, BaseURL: common.GetPointer("https://alpha.openai.azure.com"), Key: "local-fixture-a",
		Models: skuRecoveryModel, Group: skuRecoveryGroup, Status: 1, Weight: common.GetPointer(uint(100)), Priority: common.GetPointer(int64(1))}
	peer := *candidate
	peer.Key, peer.Name, peer.BaseURL, peer.Weight = "local-fixture-b", "test-b", common.GetPointer("https://beta.openai.azure.com"), common.GetPointer(uint(500))
	for _, c := range []*model.Channel{candidate, &peer} {
		require.NoError(t, db.Create(c).Error)
		require.NoError(t, c.UpdateAbilities(db))
	}
	return candidate, &peer
}

func TestAutomationShareAlertNeverCapsLaunch(t *testing.T) {
	c, p := setupAutomation(t)
	db := model.DB
	c.OwnerUserID = 41
	c.OwnedApprovedAt = 100
	before := *c
	before.Weight = common.GetPointer(uint(0))
	// The first 5.66 points plus a second 5.05 points trip the alert.
	for _, tc := range []struct {
		weight uint
		alert  bool
	}{{30, false}, {60, true}, {1, false}, {500, true}} {
		c.Weight = common.GetPointer(tc.weight)
		alert, err := supplierShareAlert(db, &before, c)
		require.NoError(t, err)
		require.Equal(t, tc.alert, alert)
		require.Equal(t, int(tc.weight), c.GetWeight())
		before = *c
	}
	require.Equal(t, 500, p.GetWeight())
	require.NoError(t, db.Model(&model.SupplierShareGain{}).Where("owner_id = ?", 41).Update("at", time.Now().Unix()-300).Error)
	c.Weight = common.GetPointer(uint(501))
	hit, err := supplierShareAlert(db, &before, c)
	require.NoError(t, err)
	require.False(t, hit)
}

func TestAutomationClearRequiresBoundProofAndLeavesRouteStopped(t *testing.T) {
	ch, peer := setupAutomation(t)
	nonce := strings.Repeat("a", 32)
	ch.Status = common.ChannelStatusManuallyDisabled
	ch.SetOtherInfo(map[string]any{"automation_state": "manual", "automation_operation": nonce, "supplier_launch_at": "123"})
	db := model.DB
	require.NoError(t, db.Model(ch).Select("status", "other_info").Updates(ch).Error)
	require.NoError(t, ch.UpdateAbilities(db))
	body, err := common.Marshal(service.AutomationClearContext{ChannelID: ch.Id, OperationID: nonce})
	require.NoError(t, err)
	user, proof := manageUserProof(t, db, service.VerificationOperation{Scope: service.VerificationScopeAutomationClear, Context: body})
	call := func(id, role int, ticket string) bool {
		res := supplierSessionCall(t.Context(), user, role, ClearChannelAutomation, "POST", id, string(body), ticket)
		return strings.Contains(res.Body.String(), `"success":true`)
	}
	require.False(t, call(ch.Id, common.RoleAdminUser, proof))
	require.False(t, call(peer.Id, common.RoleRootUser, proof))
	require.False(t, call(ch.Id, common.RoleRootUser, ""))
	require.True(t, call(ch.Id, common.RoleRootUser, proof))
	require.False(t, call(ch.Id, common.RoleRootUser, proof))
	var saved model.Channel
	require.NoError(t, db.First(&saved, ch.Id).Error)
	require.Equal(t, common.ChannelStatusManuallyDisabled, saved.Status)
	require.Equal(t, ch.GetWeight(), saved.GetWeight())
	require.False(t, model.HasActiveChannelAutomation(saved.GetOtherInfo()))
	require.Equal(t, "123", saved.GetOtherInfo()["supplier_launch_at"])
}

func TestAutomationRootScopedAccess(t *testing.T) {
	ch, _ := setupAutomation(t)
	db := model.DB
	newActor := func(name string, role int) int {
		t.Helper()
		u := model.User{Username: name, Role: role, Status: common.UserStatusEnabled, AuthVersion: 1, AffCode: name}
		require.NoError(t, db.Create(&u).Error)
		return u.Id
	}
	issue := func(id int, scopes ...string) string {
		t.Helper()
		suffix, err := common.GenerateRandomCharsKey(43)
		require.NoError(t, err)
		raw := model.AccessTokenPrefix + suffix
		pat := model.UserAccessToken{Name: "channel access", TokenHash: model.AccessTokenFingerprint(raw), ExpiresAt: common.GetTimestamp() + 600}
		require.NoError(t, pat.SetScopes(scopes))
		require.NoError(t, model.CreateUserAccessToken(id, &pat, 10))
		return raw
	}
	root, owner := newActor("root-pat", common.RoleRootUser), newActor("owner", common.RoleChannelAdminUser)
	all := []string{"channel:read", "channel:write", "channel:sensitive_write"}
	read, write, sensitive := issue(root, all[0]), issue(root, all[1]), issue(root, all[2])
	admin := issue(newActor("admin", common.RoleAdminUser), all...)
	user := issue(newActor("member", common.RoleCommonUser), all...)
	engine := gin.New()
	var beforeHandler func()
	api := engine.Group("/api/channel", middleware.RootAuth(), func(c *gin.Context) {
		if beforeHandler != nil {
			beforeHandler()
			beforeHandler = nil
		}
		c.Next()
	})
	const weights = "/weights"
	api.GET(weights, GetChannelWeights)
	api.POST(weights+"/preview", ChangeChannelWeights(true))
	api.POST(weights+"/apply", ChangeChannelWeights(false))
	api.GET("/supplier-grants/:id", GetSupplierGrant)
	api.PUT("/supplier-grants/:id", PutSupplierGrant)
	api.POST("/sku-5648/automation-clear/:id", ClearChannelAutomation)
	call := func(pat, method, path, body string, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "/api/channel"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+pat)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body)
		require.NotContains(t, w.Body.String(), pat)
		if want == 200 {
			require.Contains(t, w.Body.String(), `"success":true`, path)
		}
		return w.Body.Bytes()
	}
	grants := "/supplier-grants/" + strconv.Itoa(owner)
	clearPath := "/sku-5648/automation-clear/" + strconv.Itoa(ch.Id)
	for _, tc := range []struct{ method, path, denied string }{
		{"GET", weights, write}, {"POST", weights + "/preview", read}, {"POST", weights + "/apply", read},
		{"GET", grants, sensitive}, {"PUT", grants, write}, {"POST", clearPath, write},
	} {
		for _, pat := range []string{admin, user, tc.denied} {
			call(pat, tc.method, tc.path, "{}", 403)
		}
	}
	var result struct {
		Data struct {
			Revision     string `json:"revision"`
			PreviewToken string `json:"preview_token"`
		}
	}
	require.NoError(t, common.Unmarshal(call(read, "GET", weights, "", 200), &result))
	raw := fmt.Sprintf(`"ids":[%d],"operation":"set","value":"42","revision":%q`, ch.Id, result.Data.Revision)
	require.NoError(t, common.Unmarshal(call(write, "POST", weights+"/preview", "{"+raw+"}", 200), &result))
	require.NotEmpty(t, result.Data.PreviewToken)
	apply := fmt.Sprintf(`{%s,"preview_token":%q}`, raw, result.Data.PreviewToken)
	// Revoking the scope between RootAuth and the write must invalidate
	// even a previously signed preview for the same root user.
	stale := issue(root, "channel:write")
	beforeHandler = func() {
		require.NoError(t, db.Model(&model.UserAccessToken{}).Where("token_hash = ?", model.AccessTokenFingerprint(stale)).
			Update("scopes", `["channel:read"]`).Error)
	}
	call(stale, "POST", weights+"/apply", apply, 403)
	call(write, "POST", weights+"/apply", apply, 200)
	call(write, "POST", weights+"/apply", apply, 409)
	var changed model.Channel
	require.NoError(t, db.First(&changed, ch.Id).Error)
	require.Equal(t, 42, changed.GetWeight())

	body := fmt.Sprintf(`{"owner_user_id":%d,"revision":0,"enabled":true,"groups":["SKU-5648"],"hosts":[],"max_weight":44}`, owner)
	call(sensitive, "PUT", grants, body, 200)
	require.Contains(t, string(call(read, "GET", grants, "", 200)), `"max_weight":44`)
	call(sensitive, "PUT", grants, body, 409)
	nonce := strings.Repeat("d", 32)
	changed.SetOtherInfo(map[string]any{"automation_state": "manual", "automation_operation": nonce})
	require.NoError(t, db.Model(&changed).Update("other_info", changed.OtherInfo).Error)
	unlock := fmt.Sprintf(`{"operation_id":%q}`, nonce)
	call(sensitive, "POST", clearPath, unlock, 200)
	call(sensitive, "POST", clearPath, unlock, 409)
	require.NoError(t, db.Model(&model.UserAccessToken{}).Where("token_hash = ?", model.AccessTokenFingerprint(read)).Update("expires_at", common.GetTimestamp()-1).Error)
	call(read, "GET", weights, "", 401)
	require.NoError(t, db.Where("token_hash = ?", model.AccessTokenFingerprint(sensitive)).Delete(&model.UserAccessToken{}).Error)
	call(sensitive, "PUT", grants, body, 401)
}

func TestAutomationHTTPAndPlanner(t *testing.T) {
	for _, kind := range []string{"reduce", "brake", "isolate"} {
		t.Run(kind, func(t *testing.T) {
			ch, peer := setupAutomation(t)
			db := model.DB
			end := time.Now().Unix() / 60 * 60
			if kind == "isolate" || kind == "reduce" {
				restricted := peer
				if kind == "isolate" {
					restricted = ch
				}
				require.NoError(t, db.Model(restricted).Update("header_override", `{"x-region":"private-fixture"}`).Error)
			}
			if kind == "brake" {
				ch.OwnerUserID = 15
				ch.OwnedApprovedAt = end - 120
				require.NoError(t, db.Create(&model.User{Id: 15, Username: "owned", AffCode: "own", Role: common.RoleChannelAdminUser, Status: common.UserStatusEnabled, AuthVersion: 1}).Error)
				require.NoError(t, db.Create(&model.SupplierGrant{OwnerUserID: 15, Groups: []string{skuRecoveryGroup}, Hosts: []string{"alpha.openai.azure.com"}, Enabled: true, MaxWeight: 500, Revision: 1}).Error)
				require.NoError(t, db.Model(ch).Select("owner_user_id", "owned_approved_at").Updates(ch).Error)
			}
			root := model.User{Username: "automation-fixture", Role: common.RoleRootUser, Status: common.UserStatusEnabled, AuthVersion: 1}
			require.NoError(t, db.Create(&root).Error)
			token := model.UserAccessToken{UserId: root.Id, TokenHash: "fixture-only", ExpiresAt: end + 900}
			scopes := []string{"channel:read", "channel:write", "channel:operate"}
			require.NoError(t, token.SetScopes(scopes))
			require.NoError(t, db.Create(&token).Error)
			// Simulate the identity after the existing dashboard PAT middleware.
			call := func(body []byte, access []string) *httptest.ResponseRecorder {
				res := httptest.NewRecorder()
				ctx, _ := gin.CreateTestContext(res)
				ctx.Set("role", common.RoleRootUser)
				ctx.Set("id", root.Id)
				ctx.Set("username", root.Username)
				ctx.Set("use_access_token", true)
				ctx.Set("access_token_scopes", access)
				ctx.Set("access_token_identity", model.AuthSessionIdentity{UserID: root.Id, SessionID: model.AccessTokenSessionID(token.Id), UserAuthVersion: root.AuthVersion, SessionVersion: model.AccessTokenSessionVersion})
				ctx.Params = gin.Params{{Key: "id", Value: strconv.Itoa(ch.Id)}}
				if body == nil {
					ctx.Request = httptest.NewRequest("GET", "/api/channel/sku-5648/automation", nil)
					GetChannelAutomation(ctx)
				} else {
					ctx.Request = httptest.NewRequest("POST", fmt.Sprintf("/api/channel/sku-5648/automation/%d", ch.Id), bytes.NewReader(body))
					ctx.Request.Header.Set("Content-Type", "application/json")
					ApplyChannelAutomation(ctx)
				}
				return res
			}
			snapshot := call(nil, scopes)
			require.Equal(t, 200, snapshot.Code)
			require.NotContains(t, snapshot.Body.String(), "local-fixture")
			require.NotContains(t, snapshot.Body.String(), "openai.azure.com")
			require.NotContains(t, snapshot.Body.String(), "private-fixture")
			var data struct {
				Data []automationRow `json:"data"`
			}
			require.NoError(t, common.Unmarshal(snapshot.Body.Bytes(), &data))
			require.Len(t, data.Data, 2)
			row := data.Data[0]
			require.True(t, row.Eligible)
			assert.Equal(t, kind != "isolate", row.Probeable)
			assert.Equal(t, kind != "reduce", data.Data[1].Probeable)
			assert.True(t, data.Data[1].Eligible)
			require.Empty(t, row.IneligibleReason)
			t.Setenv("JACKEY_AUTOMATION_V7_ENABLED", "true")
			require.Contains(t, call(nil, scopes[:1]).Body.String(), `"can_execute":false`)
			require.Contains(t, call(nil, scopes).Body.String(), `"can_execute":true`)
			q := automationRequest{Action: kind, Version: row.Version, OperationID: strings.Repeat("a", 32), End: end, Minutes: 5,
				Requests: 500, Limited: 75, Failed: 75, Weight: 100, Target: 50, Baseline: 100, HealthyIDs: []int{peer.Id}, HealthyVersions: map[int]string{peer.Id: data.Data[1].Version}}
			if kind == "brake" {
				q.Emergency = true
				q.Minutes = 1
				q.Target = 10
				q.Failed = 120
			} else if kind == "isolate" {
				q.Target, q.Minutes, q.Requests, q.Failed, q.Limited = 0, 1, 20, 15, 15
			}
			closed := 0
			t.Cleanup(wsmanager.Register(ch.Id, wsmanager.KindResponses, func(reason string) {
				closed++
				assert.Equal(t, service.ChannelDisabledCloseReason, reason)
				var committed model.Channel
				require.NoError(t, db.First(&committed, ch.Id).Error)
				assert.Equal(t, common.ChannelStatusManuallyDisabled, committed.Status)
			}))
			bad := q
			bad.Baseline++
			invalid, err := common.Marshal(bad)
			require.NoError(t, err)
			require.Equal(t, http.StatusConflict, call(invalid, scopes).Code)
			bad.Baseline = -1
			invalid, err = common.Marshal(bad)
			require.NoError(t, err)
			require.Equal(t, http.StatusConflict, call(invalid, scopes).Code)
			payload, err := common.Marshal(q)
			require.NoError(t, err)
			if dir := os.Getenv("TEST_V7_MONITOR_DIR"); dir != "" {
				cmd := exec.Command(dir+"/.venv/bin/python", "-B", "test_v7_automation.py", "--go-fixture", strconv.Itoa(ch.Id), kind, strconv.FormatInt(end, 10))
				cmd.Dir = dir
				cmd.Stdin = bytes.NewReader(snapshot.Body.Bytes())
				payload, err = cmd.CombinedOutput()
				require.NoError(t, err, string(payload))
				var check automationRequest
				require.NoError(t, common.Unmarshal(payload, &check))
				require.Equal(t, kind, check.Action)
				require.Equal(t, q.Target, check.Target)
			}
			t.Setenv("JACKEY_AUTOMATION_V7_ENABLED", "false")
			require.Equal(t, http.StatusForbidden, call(payload, scopes).Code)
			t.Setenv("JACKEY_AUTOMATION_V7_ENABLED", "true")
			require.Equal(t, http.StatusForbidden, call(payload, scopes[:2]).Code)
			require.NoError(t, db.Model(ch).Update("weight", 99).Error)
			require.Equal(t, http.StatusConflict, call(payload, scopes).Code)
			require.NoError(t, db.Model(ch).Update("weight", 100).Error)
			require.NoError(t, token.SetScopes(scopes[:1]))
			require.NoError(t, db.Model(&token).Update("scopes", token.Scopes).Error)
			require.Equal(t, http.StatusConflict, call(payload, scopes).Code)
			require.NoError(t, token.SetScopes(scopes))
			require.NoError(t, db.Model(&token).Update("scopes", token.Scopes).Error)
			assert.Zero(t, closed)
			res := call(payload, scopes)
			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
			require.Equal(t, http.StatusConflict, call(payload, scopes).Code)
			var saved model.Channel
			require.NoError(t, db.First(&saved, ch.Id).Error)
			wantWeight := q.Target
			if kind == "isolate" {
				wantWeight = q.Weight
				assert.Equal(t, 1, closed)
				assert.Equal(t, "manual", saved.GetOtherInfo()["automation_state"])
				assert.Equal(t, "unprobeable", saved.GetOtherInfo()["automation_reason"])
				assert.Equal(t, "0", saved.GetOtherInfo()["cooldown_until"])
			} else {
				assert.Zero(t, closed)
			}
			require.Equal(t, wantWeight, saved.GetWeight())
			var ability model.Ability
			require.NoError(t, db.Where("channel_id = ?", ch.Id).Take(&ability).Error)
			require.Equal(t, uint(wantWeight), ability.Weight)
			assert.Equal(t, kind != "isolate", ability.Enabled)
			var count int64
			require.NoError(t, db.Model(&model.AutomationTransfer{}).Count(&count).Error)
			require.Equal(t, int64(1), count)
			require.NoError(t, db.Model(&model.AuditLog{}).Where("channel_id = ?", ch.Id).Count(&count).Error)
			require.Equal(t, int64(1), count)
			// A new credential cannot inherit a recovery baseline or an old authorization.
			saved.Key = "different-fixture"
			updated, err := automationRows(db, []model.Channel{saved})
			require.NoError(t, err)
			require.False(t, updated[0].Eligible)
		})
	}
}

func TestAutomationCooldownTrialAndRollBack(t *testing.T) {
	ch, peer := setupAutomation(t)
	now := time.Now().Unix() / 60 * 60
	end := now
	seq := 0
	run := func(kind string, target, minutes, n, k, failed int, probeErr error) error {
		seq++
		before := *ch
		rows, err := automationRows(model.DB, []model.Channel{*ch, *peer})
		require.NoError(t, err)
		if !rows[0].Eligible {
			return errSKURecoveryConflict
		}
		q := automationRequest{Action: kind, OperationID: fmt.Sprintf("%032x", seq), Weight: ch.GetWeight(), Target: target, End: end,
			Minutes: minutes, Requests: n, Failed: failed, Limited: k, HealthyIDs: []int{peer.Id}, HealthyVersions: map[int]string{peer.Id: rows[1].Version}, Baseline: 100}
		err = model.DB.Transaction(func(tx *gorm.DB) error { return q.transition(tx, ch, rows[0], rows, end, probeErr) })
		if err != nil {
			*ch = before
		}
		return err
	}
	require.NoError(t, run("isolate", 0, 1, 20, 12, 12, nil))
	require.Equal(t, 2, ch.Status)
	require.Equal(t, end+600, automationNumber(ch.GetOtherInfo(), "cooldown_until"))
	end += 599
	require.Error(t, run("probe", 0, 0, 0, 0, 0, nil))
	end++
	require.NoError(t, run("probe", 0, 0, 0, 0, 0, nil))
	firstSuccess := end
	end += 59
	require.Error(t, run("probe", 0, 0, 0, 0, 0, nil))
	end++
	require.NoError(t, run("probe", 0, 0, 0, 0, 0, errOwnedProbeBusy))
	deferred, err := automationRows(model.DB, []model.Channel{*ch})
	require.NoError(t, err)
	require.Equal(t, "isolated", deferred[0].Phase)
	require.Equal(t, "probe_deferred", deferred[0].Reason)
	require.Equal(t, end+60, deferred[0].NextProbeAt)
	require.Equal(t, 1, deferred[0].Probes)
	require.NotContains(t, ch.GetOtherInfo(), "automation_transient")
	deferred[0].expireProbes(firstSuccess + 900)
	require.Zero(t, deferred[0].Probes)
	end += 60
	require.NoError(t, run("probe", 0, 0, 0, 0, 0, nil))
	require.Error(t, run("trial", 6, 0, 0, 0, 0, nil))
	require.NoError(t, run("trial", 5, 0, 0, 0, 0, nil))
	end += 600
	require.Error(t, run("rise", 8, 10, 70, 2, 2, nil))
	require.NoError(t, run("rise", 8, 10, 70, 1, 1, nil))
	require.Equal(t, 8, ch.GetWeight())
	end += 299
	require.ErrorIs(t, run("rollback", 5, 5, 100, 0, 5, nil), errSKURecoveryConflict)
	require.Equal(t, 8, ch.GetWeight())
	end++
	require.ErrorIs(t, run("rollback", 5, 6, 100, 0, 5, nil), errSKURecoveryConflict)
	require.NoError(t, run("rollback", 5, 5, 100, 0, 5, nil))
	require.Equal(t, 5, ch.GetWeight())
	end += 360
	require.NoError(t, run("isolate", 0, 1, 20, 11, 11, nil))
	require.Equal(t, end+1200, automationNumber(ch.GetOtherInfo(), "cooldown_until"))
	end += 1200
	require.NoError(t, run("probe", 0, 0, 0, 0, 0, errSupplierProbeLimited))
	require.Equal(t, end+2400, automationNumber(ch.GetOtherInfo(), "cooldown_until"))
	end += 2400
	require.NoError(t, run("probe", 0, 0, 0, 0, 0, errSupplierProbeHard))
	require.Equal(t, "manual", ch.GetOtherInfo()["automation_state"])
	end += 7200
	require.Error(t, run("probe", 0, 0, 0, 0, 0, nil))
}

func TestAutomationExtendedTrialContract(t *testing.T) {
	candidate, peer := setupAutomation(t)
	db := model.DB
	peer.Weight = common.GetPointer(uint(250))
	require.NoError(t, db.Model(peer).Update("weight", peer.GetWeight()).Error)
	require.NoError(t, peer.UpdateAbilities(db))
	start := time.Now().Unix()/60*60 + 55
	// H=250 permits weight 2. Exactly 735 draws/5m forecasts 35 in
	// 30 minutes, while 1470 already forecasts 35 in 15 minutes.
	for i, tc := range []struct {
		name     string
		draws    int64
		baseline int
		action   string
		target   int
		minutes  int
		requests int
		limited  int
		failed   int
		accept   bool
	}{
		{"too quiet", 734, 100, "", 0, 0, 0, 0, 0, false},
		{"too busy for extended trial", 1470, 100, "", 0, 0, 0, 0, 0, false},
		{"normal trial still requires two windows", 0, 100, "rise", 3, 20, 35, 0, 0, false},
		{"minimum samples", 735, 100, "rise", 3, 18, 35, 0, 1, true},
		{"insufficient samples", 1469, 100, "rise", 3, 30, 34, 0, 0, false},
		{"last minute finish", 735, 2, "finish", 2, 30, 35, 0, 0, true},
		{"two percent limited", 735, 100, "rise", 3, 20, 50, 1, 1, false},
		{"three percent failed", 735, 100, "rise", 3, 20, 100, 1, 3, true},
		{"too many failures", 735, 100, "rise", 3, 20, 35, 0, 2, false},
		{"no early timeout", 735, 100, "retry_pause", 0, 15, 15, 0, 0, false},
		{"timeout", 735, 100, "retry_pause", 0, 30, 34, 0, 0, true},
		{"enough samples", 735, 100, "retry_pause", 0, 30, 35, 0, 0, false},
		{"relapse", 735, 100, "isolate", 0, 18, 35, 2, 2, true},
		{"fast relapse", 735, 100, "isolate", 0, 1, 20, 10, 10, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := *candidate
			binding := automationSnapshot(&ch, model.SupplierGrant{}, true, true).CredentialVersion
			ch.Status = common.ChannelStatusManuallyDisabled
			ch.SetOtherInfo(map[string]any{
				"automation_state": "isolated", "automation_binding": binding, "automation_probes": "2",
				"automation_weight": strconv.Itoa(ch.GetWeight()), "automation_status": strconv.Itoa(ch.Status),
				"automation_baseline": strconv.Itoa(tc.baseline), "cooldown_until": strconv.FormatInt(start-60, 10),
			})
			rows, err := automationRows(db, []model.Channel{ch, *peer})
			require.NoError(t, err)
			r := rows[0]
			require.True(t, r.Eligible)
			q := automationRequest{
				Action: "trial", OperationID: fmt.Sprintf("%032x", 2*i+1), Weight: r.Weight, Target: 2, End: start - 55,
				Version: r.Version, TrialDraws5m: tc.draws, HealthyIDs: []int{peer.Id}, HealthyVersions: map[int]string{peer.Id: rows[1].Version},
			}
			require.True(t, q.valid(start))
			err = q.transition(db, &ch, r, rows, start, nil)
			if tc.action == "" {
				require.ErrorIs(t, err, errSKURecoveryConflict)
				return
			}
			require.NoError(t, err)
			rows, err = automationRows(db, []model.Channel{ch, *peer})
			require.NoError(t, err)
			r = rows[0]
			require.True(t, r.Eligible)
			require.Equal(t, tc.draws > 0, r.ExtendedTrial)
			q.Action, q.Target, q.TrialDraws5m = tc.action, tc.target, 0
			q.OperationID, q.Version, q.Weight = fmt.Sprintf("%032x", 2*i+2), r.Version, r.Weight
			q.Minutes, q.Requests, q.Failed, q.Limited = tc.minutes, tc.requests, tc.failed, tc.limited
			q.End = start + 5 + int64(tc.minutes)*60
			require.True(t, q.valid(q.End+55))
			err = q.transition(db, &ch, r, rows, q.End+55, nil)
			if !tc.accept {
				require.ErrorIs(t, err, errSKURecoveryConflict)
				return
			}
			require.NoError(t, err)
			require.NotContains(t, ch.GetOtherInfo(), "automation_extended_trial")
			if tc.target == 0 {
				require.Equal(t, common.ChannelStatusManuallyDisabled, ch.Status)
			} else {
				require.Equal(t, tc.target, ch.GetWeight())
			}
		})
	}
}

func TestAutomationTransferGuard(t *testing.T) {
	ch, peer := setupAutomation(t)
	rows, err := automationRows(model.DB, []model.Channel{*ch, *peer})
	require.NoError(t, err)
	q := automationRequest{Action: "reduce", OperationID: strings.Repeat("b", 32), End: time.Now().Unix(), HealthyIDs: []int{peer.Id}, HealthyVersions: map[int]string{peer.Id: rows[1].Version}}
	check := func(amount int) error { return q.checkPool(model.DB, rows[0], rows, q.End, true, amount) }
	require.Error(t, check(101))
	require.NoError(t, check(60))
	q.OperationID = strings.Repeat("c", 32)
	require.Error(t, check(1))
	q.End += 120
	require.Error(t, check(41))
	require.NoError(t, check(40))
	q.End += 360
	rows[1].QuotaPool = rows[0].QuotaPool
	require.Error(t, check(20))
	rows[1].QuotaPool = "independent"
	q.HealthyVersions[peer.Id] = "stale"
	require.Error(t, check(5))
	q.HealthyVersions[peer.Id] = rows[1].Version
	require.NoError(t, model.DB.Model(&model.Ability{}).Where("channel_id = ?", peer.Id).Update("weight", 200).Error)
	require.Error(t, check(5))
	require.NoError(t, model.DB.Model(&model.Ability{}).Where("channel_id = ?", peer.Id).Updates(map[string]any{"weight": 500, "priority": 9}).Error)
	require.Error(t, check(5))
	require.NoError(t, model.DB.Where("channel_id = ?", peer.Id).Delete(&model.Ability{}).Error)
	require.Error(t, check(5))
}

func TestAutomationRecoveryEligibilityAndZeroBaseline(t *testing.T) {
	ch, peer := setupAutomation(t)
	for _, tc := range []struct {
		reason string
		mutate func(*model.Channel)
	}{
		{"endpoint", func(c *model.Channel) { c.BaseURL = new("https://127.0.0.1") }},
		{"proxy", func(c *model.Channel) { c.Setting = new(`{"proxy":"http://[::1]"}`) }},
		{"request_transform", func(c *model.Channel) { c.Setting = new(`{"force_format":true}`) }},
		{"request_transform", func(c *model.Channel) { c.Setting = new(`{"request_plugins":["test"]}`) }},
		{"override", func(c *model.Channel) { c.ParamOverride = new(`{"temperature":1}`) }},
		{"model_mapping", func(c *model.Channel) { c.ModelMapping = new(`{"gpt-6.2-astra":"x","x":"gpt-6.2-astra"}`) }},
	} {
		c := *ch
		tc.mutate(&c)
		r := automationSnapshot(&c, model.SupplierGrant{}, true, true)
		assert.True(t, r.Eligible)
		assert.False(t, r.Probeable)
		assert.Equal(t, tc.reason, r.ProbeIneligibleReason)
		r.Status, r.Phase, r.NextProbeAt, r.Baseline = common.ChannelStatusManuallyDisabled, "isolated", 1000, 100
		assert.False(t, r.canProbe(1000))
		r.Probes = 2
		q := automationRequest{Action: "trial", Target: 1}
		require.ErrorIs(t, q.transition(model.DB, &c, r, nil, 1000, nil), errSKURecoveryConflict)
	}
	rows, err := automationRows(model.DB, []model.Channel{*ch, *peer})
	require.NoError(t, err)
	now := time.Now().Unix()
	q := automationRequest{Action: "reduce", Target: 30, Minutes: 1, Requests: 20, Limited: 10, Failed: 10,
		End: now, HealthyIDs: []int{peer.Id}, HealthyVersions: map[int]string{peer.Id: rows[1].Version}, OperationID: strings.Repeat("a", 32)}
	require.NoError(t, q.transition(model.DB, ch, rows[0], rows, now, nil))
	assert.Equal(t, "reduced", ch.GetOtherInfo()["automation_state"])
	assert.Equal(t, "missing_baseline", ch.GetOtherInfo()["automation_reason"])
	rows[0] = automationSnapshot(ch, model.SupplierGrant{}, true, true)
	q.Action, q.Target, q.End, q.OperationID = "isolate", 0, now+60, strings.Repeat("b", 32)
	require.NoError(t, q.transition(model.DB, ch, rows[0], rows, now+60, nil))
	assert.Equal(t, "manual", ch.GetOtherInfo()["automation_state"])
	assert.Equal(t, "missing_baseline", ch.GetOtherInfo()["automation_reason"])
}

func TestAutomationProbesCannotRemainValidIndefinitely(t *testing.T) {
	for _, hits := range []int{1, 2} {
		row := automationRow{Status: common.ChannelStatusManuallyDisabled, Phase: "isolated", Probeable: true, Baseline: 100, NextProbeAt: 1000, Probes: hits}
		if hits == 1 {
			row.NextProbeAt += 60
		}
		row.expireProbes(1899)
		require.Equal(t, hits, row.Probes)
		row.expireProbes(1900)
		require.Zero(t, row.Probes)
		require.True(t, row.canProbe(1900))
	}
}

func TestAutomationStrictSessionAndAzureQuotaAliases(t *testing.T) {
	ch, peer := setupAutomation(t)
	peer.BaseURL = common.GetPointer("https://alpha.services.ai.azure.com")
	orig := operation_setting.GetChannelAffinitySetting()
	copyOf := *orig
	t.Cleanup(func() { *orig = copyOf })
	orig.Enabled = true
	orig.SessionMode = "strict"
	orig.Rules = []operation_setting.ChannelAffinityRule{{ModelRegex: []string{"^gpt-6"}, PathRegex: []string{"^/v1/responses$"}, SessionMode: "inherit"}}
	rows, err := automationRows(model.DB, []model.Channel{*ch, *peer})
	require.NoError(t, err)
	require.Equal(t, rows[0].QuotaPool, rows[1].QuotaPool)
	require.NotEqual(t, rows[0].KeyPool, rows[1].KeyPool)
	require.False(t, rows[0].CanStop)
	orig.SessionMode = "prefer"
	require.True(t, service.AutomationMayWithdraw(skuRecoveryModel))
}

func TestAutomationReadinessFromCommittedTransfer(t *testing.T) {
	ch, peer := setupAutomation(t)
	db := model.DB
	now := time.Now().Unix()
	for i, entry := range []model.AutomationTransfer{
		{At: now - 53, WindowEnd: now - 111, Regular: true},
		{At: now - 1, WindowEnd: now - 5, Regular: false},
		{At: now, WindowEnd: now, Regular: true, Priority: 1},
	} {
		entry.Priority += ch.GetPriority()
		entry.OperationID = fmt.Sprintf("%032x", i)
		require.NoError(t, db.Create(&entry).Error)
	}
	require.NoError(t, db.Model(peer).Update("weight", 0).Error)
	res := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(res)
	ctx.Request = httptest.NewRequest("GET", "/api/channel/sku-5648/automation", nil)
	GetChannelAutomation(ctx)
	require.Equal(t, 200, res.Code)
	var data struct {
		Data []automationRow `json:"data"`
	}
	require.NoError(t, common.Unmarshal(res.Body.Bytes(), &data))
	require.Len(t, data.Data, 2)
	for _, r := range data.Data {
		require.Equal(t, now+7, r.RegularAfter)
		require.Equal(t, now-111, r.RegularEnd)
		require.False(t, r.CanExecute)
		if r.ID == peer.Id {
			require.False(t, r.Eligible)
			require.Equal(t, "weight", r.IneligibleReason)
		}
	}
}
