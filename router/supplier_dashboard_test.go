package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/require"
)

func (m sessionMatrix) verifySupplierDashboard(a, b, admin *matrixSession, ca, cb int) {
	t := m.t
	t.Helper()
	const root = "/api/owned-channel/"
	for _, path := range []string{"status/batch", "batch", "batch/tag", "tag/enabled", "tag/disabled", "copy/1", "test", "update_balance", "update_balance/1"} {
		m.call(admin, "POST", root+path, "{}", "", 403, false)
	}
	for _, path := range []string{"tag/members", "log", "log/stat", "log/export", "test/task/missing", "update_balance/task/missing"} {
		m.call(admin, "GET", root+path, "", "", 403, false)
	}
	logSetting := operation_setting.GetLogSetting()
	old := logSetting.UserExportEnabled
	defer func() { logSetting.UserExportEnabled = old }()
	logSetting.UserExportEnabled = true
	for _, path := range []string{"log", "log/stat", "log/export"} {
		m.call(a, "GET", root+path+"?channel="+strconv.Itoa(cb), "", "", 404, false)
		m.call(b, "GET", root+path+"?username=private", "", "", 403, false)
	}
	logs := string(m.call(a, "GET", root+"log", "", "", 200, true))
	stats := string(m.call(a, "GET", root+"log/stat", "", "", 200, true))
	require.Contains(t, stats, `"total":2`)
	req := httptest.NewRequest(http.MethodGet, "https://example.com"+root+"log/export", nil)
	req.Header.Set("Authorization", "Bearer "+a.token)
	rec := httptest.NewRecorder()
	m.api.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Type"), "application/x-ndjson")
	require.Contains(t, rec.Body.String(), `"count":2`)
	for _, result := range []string{logs, rec.Body.String()} {
		require.Contains(t, result, "usage-a-one")
		require.Contains(t, result, "usage-a-two")
		for _, hidden := range []string{"usage-b-only", "customer-", "root-only-rate", "90219"} {
			require.NotContains(t, result, hidden)
		}
	}
	logSetting.UserExportEnabled = false
	m.call(a, "GET", root+"log/export", "", "", 200, false)
	for _, path := range []string{"copy/", "update_balance/"} {
		m.call(b, "POST", root+path+strconv.Itoa(ca), "{}", "", 404, false)
	}
	for _, path := range []string{"test", "update_balance"} {
		data := m.call(a, "POST", root+path, "{}", "", 200, true)
		id := sessionDataField(t, data, "task_id")
		poll := root + path + "/task/" + id
		m.call(b, "GET", poll, "", "", 404, false)
		state := m.call(a, "GET", poll, "", "", 200, true)
		require.Equal(t, id, sessionDataField(t, state, "task_id"))
		require.NotContains(t, string(state), "session_ref")
	}
	clone := func() int {
		var copied struct{ ID int }
		require.NoError(t, common.Unmarshal(m.call(a, "POST", root+"copy/"+strconv.Itoa(ca), "{}", "", 200, true), &copied))
		require.Positive(t, copied.ID)
		ch, err := model.GetChannelById(copied.ID, false)
		require.NoError(t, err)
		require.Equal(t, common.ChannelStatusManuallyDisabled, ch.Status)
		require.Zero(t, ch.OwnedApprovedAt)
		require.Zero(t, ch.GetWeight())
		return copied.ID
	}
	first, second := clone(), clone()
	mixed := fmt.Sprintf("[%d,%d]", first, cb)
	for _, tc := range []struct{ path, body string }{
		{"batch/tag", `{"ids":` + mixed + `,"tag":"bad"}`},
		{"status/batch", `{"ids":` + mixed + `,"status":2}`},
		{"batch", `{"ids":` + mixed + `}`},
	} {
		m.call(a, "POST", root+tc.path, tc.body, "", 404, false)
	}
	ids := fmt.Sprintf("[%d,%d]", first, second)
	m.call(a, "POST", root+"batch/tag", `{"ids":`+ids+`,"tag":"web-label"}`, "", 200, true)
	// On the dashboard, a mistyped action must never delete rows, clear a
	// tag or reset V7 state. The legacy supplier API keeps its wire format.
	before, err := model.GetChannelById(first, false)
	require.NoError(t, err)
	for _, tc := range []struct{ path, body string }{
		{"batch", `{"ids":` + ids + `,"status":2}`},
		{"batch", `{"ids":` + ids + `,"tag":"web-label"}`},
		{"batch", `{"ids":[], "i\u0064s":` + ids + `}`},
		{"batch", fmt.Sprintf(`{"ids":[%d,%d]}`, first, first)},
		{"batch", `{"ids":[0]}`},
		{"batch", `{"ids":null}`},
		{"batch/tag", `{"ids":` + ids + `}`},
		{"batch/tag", `{"ids":` + ids + `,"tag":"  "}`},
		{"batch/tag", `{"ids":` + ids + `,"tags":"oops"}`},
		{"batch/tag", `{"ids":` + ids + `,"tag":"other","tag":null}`},
		{"status/batch", `{"ids":` + ids + `}`},
		{"status/batch", `{"ids":` + ids + `,"status":1,"status":2}`},
		{"status/batch", `{"ids":` + ids + `,"status":null}`},
		{"tag/enabled", `{"ids":` + ids + `,"tag":null}`},
		{"tag/disabled", `{"ids":` + ids + `,"tag":"web-label","status":1}`},
	} {
		m.call(a, "POST", root+tc.path, tc.body, "", 400, false)
	}
	after, err := model.GetChannelById(first, false)
	require.NoError(t, err)
	require.Equal(t, before.GetTag(), after.GetTag())
	require.Equal(t, before.OtherInfo, after.OtherInfo)
	require.Equal(t, before.Status, after.Status)
	m.call(a, "POST", root+"status/batch", `{"ids":`+ids+`,"status":2}`, "", 200, true)
	require.JSONEq(t, ids, string(m.call(a, "GET", root+"tag/members?tag=web-label", "", "", 200, true)))
	m.call(b, "GET", root+"tag/members?tag=web-label", "", "", 404, false)
	m.call(a, "GET", root+"tag/members?tag=a&tag=b", "", "", 400, false)
	m.call(a, "POST", root+"tag/disabled", fmt.Sprintf(`{"tag":"web-label","ids":[%d]}`, first), "", 409, false)
	m.call(a, "POST", root+"tag/disabled", `{"tag":"web-label","ids":`+ids+`}`, "", 200, true)
	require.NoError(t, model.DB.Model(&model.Channel{}).Where("id = ?", first).Update("platform_blocked", true).Error)
	want := fmt.Sprintf(`{"total":2,"blocked":[{"id":%d,"reason":"platform_blocked"},{"id":%d,"reason":"route_incomplete"}]}`, first, second)
	require.JSONEq(t, want, string(m.call(a, "POST", root+"tag/enabled", `{"tag":"web-label","ids":`+ids+`}`, "", 200, false)))
	require.JSONEq(t, want, string(m.call(a, "POST", root+"status/batch", `{"ids":`+ids+`,"status":1}`, "", 200, false)))
	// A stale tag snapshot or foreign ID must take precedence over the block report.
	require.Empty(t, m.call(a, "POST", root+"tag/enabled", fmt.Sprintf(`{"tag":"web-label","ids":[%d]}`, first), "", 409, false))
	require.Empty(t, m.call(a, "POST", root+"tag/enabled", `{"tag":"web-label","ids":`+mixed+`}`, "", 404, false))
	require.Empty(t, m.call(a, "POST", root+"status/batch", `{"ids":`+mixed+`,"status":1}`, "", 404, false))
	m.verifyBlockedEnableBatch(a, before.OwnerUserID)
	for _, id := range []int{first, second} {
		row, err := model.GetChannelById(id, false)
		require.NoError(t, err)
		require.Equal(t, "web-label", row.GetTag())
		require.Zero(t, row.OwnedApprovedAt)
	}
	m.call(a, "POST", root+"batch/tag", `{"ids":`+ids+`,"tag":null}`, "", 200, true)
	cleared, err := model.GetChannelById(first, false)
	require.NoError(t, err)
	require.Nil(t, cleared.Tag)
	m.call(a, "POST", root+"batch", `{"ids":`+ids+`}`, "", 200, true)
	for _, id := range []int{first, second} {
		_, err := model.GetChannelById(id, false)
		require.Error(t, err)
	}
	require.Empty(t, m.call(a, "POST", root+"status/batch", `{"ids":`+ids+`,"status":1}`, "", 404, false))
	remaining := string(m.call(a, "GET", root+"?tag=web-label", "", "", 200, true))
	require.Contains(t, remaining, `"total":0`)
	require.NotContains(t, strings.ToLower(remaining), "private-fixture")
}

func (m sessionMatrix) verifyBlockedEnableBatch(s *matrixSession, owner int) {
	t := m.t
	t.Helper()
	base, weight := "https://1.1.1.1", uint(10)
	rows := make([]model.Channel, 22)
	for i := range rows {
		rows[i] = model.Channel{
			Name: fmt.Sprintf("batch-%d", i), Type: 1, OwnerUserID: owner, BaseURL: &base, Group: "default", Weight: &weight,
			Models: "alpha", Status: common.ChannelStatusManuallyDisabled, OwnedApprovedAt: 1, Key: "private-fixture",
		}
		if i > 0 {
			rows[i].Models = ""
		}
	}
	rows[0].Models = "gpt-6.2-astra"
	rows[1].Models, rows[1].Key = "alpha", ""
	rows[2].Models = "alpha"
	rows[2].ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeyStatusList: map[int]int{0: common.ChannelStatusManuallyDisabled}}
	require.NoError(t, model.DB.CreateInBatches(&rows, 5).Error)
	ids := make([]int, len(rows))
	for i := range rows {
		ids[i] = rows[i].Id
	}
	slices.Reverse(ids)
	body, err := common.Marshal(map[string]any{"ids": ids, "status": 1})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "https://example.com/api/owned-channel/status/batch", strings.NewReader(string(body)))
	req.Header.Set("Origin", "https://example.com")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.token)
	rec := httptest.NewRecorder()
	m.api.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var envelope matrixResult
	require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &envelope))
	require.False(t, envelope.Success)
	require.Equal(t, "batch_enable_blocked", envelope.Code)
	require.NotContains(t, rec.Body.String(), "private-fixture")
	var blocked []map[string]any
	for _, ch := range rows[1:21] {
		blocked = append(blocked, map[string]any{"id": ch.Id, "reason": "model_or_key_missing"})
	}
	expected, err := common.Marshal(map[string]any{"blocked": blocked, "total": 21})
	require.NoError(t, err)
	require.JSONEq(t, string(expected), string(envelope.Data))
	// The valid first channel remains untouched when any other target is blocked.
	first, err := model.GetChannelById(rows[0].Id, false)
	require.NoError(t, err)
	require.Equal(t, common.ChannelStatusManuallyDisabled, first.Status)
	require.Equal(t, rows[0].OtherInfo, first.OtherInfo)
	// A previously approved channel can also lose its grant. Use the
	// current grant and price checks, not just the saved approval date.
	grant := &model.SupplierGrant{OwnerUserID: owner, Enabled: true, Groups: []string{"other"}, Hosts: []string{}, MaxWeight: 10, Revision: 1}
	require.NoError(t, model.DB.Create(grant).Error)
	one := fmt.Sprintf(`{"ids":[%d],"status":1}`, first.Id)
	want := fmt.Sprintf(`{"total":1,"blocked":[{"id":%d,"reason":"route_incomplete"}]}`, first.Id)
	require.JSONEq(t, want, string(m.call(s, "POST", "/api/owned-channel/status/batch", one, "", 200, false)))
	require.NoError(t, model.DB.Model(grant).Update("allowed_groups", `["default"]`).Error)
	require.NoError(t, model.DB.Model(first).Update("models", "missing-batch-price").Error)
	require.JSONEq(t, want, string(m.call(s, "POST", "/api/owned-channel/status/batch", one, "", 200, false)))
	require.NoError(t, model.DB.Model(first).Updates(map[string]any{"models": rows[0].Models, "other_info": `{"supplier_awaiting_start":true}`}).Error)
	m.call(s, "POST", "/api/owned-channel/status/batch", one, "", 200, true)
	enabled, err := model.GetChannelById(first.Id, false)
	require.NoError(t, err)
	require.Equal(t, common.ChannelStatusEnabled, enabled.Status)
	require.NotEmpty(t, enabled.GetOtherInfo()["supplier_launch_at"])
	require.NotEmpty(t, enabled.GetOtherInfo()["supplier_sync_id"])
	m.call(s, "POST", "/api/owned-channel/status/batch", fmt.Sprintf(`{"ids":[%d],"status":2}`, first.Id), "", 200, true)
	require.NoError(t, model.DB.Delete(grant).Error)
	require.JSONEq(t, want, string(m.call(s, "POST", "/api/owned-channel/status/batch", one, "", 200, false)))
	// A legacy platform allocation without a grant still enables normally.
	require.NoError(t, model.DB.Model(first).Update("other_info", "{}").Error)
	m.call(s, "POST", "/api/owned-channel/status/batch", one, "", 200, true)
	require.NoError(t, model.DB.Where("channel_id = ?", first.Id).Delete(&model.Ability{}).Error)
	require.NoError(t, model.DB.Delete(&model.Channel{}, ids).Error)
}
