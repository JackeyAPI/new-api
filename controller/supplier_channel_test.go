package controller

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type supplierWriteReply struct {
	Success bool `json:"success"`
	Data    struct {
		ID      int   `json:"id"`
		IDs     []int `json:"ids"`
		Results []struct {
			Index   int `json:"input_index"`
			Channel int `json:"channel_id"`
		} `json:"results"`
		Status int `json:"status"`
	} `json:"data"`
}

func seedSupplierSession(t *testing.T, db *gorm.DB, id int) {
	t.Helper()
	require.NoError(t, db.Create(&model.UserSession{
		SID: fmt.Sprintf("fixture-supplier-%d", id), UserID: id, UserAuthVersion: 1, Version: 1,
		Status: model.UserSessionStatusActive, RefreshHash: fmt.Sprintf("fixture-%d", id),
		LoginMethod: "password", ExpiresAt: common.GetTimestamp() + 3600,
	}).Error)
}

func setSupplierSession(c *gin.Context, id int) {
	c.Set("session_id", fmt.Sprintf("fixture-supplier-%d", id))
	c.Set("auth_version", int64(1))
	c.Set("session_version", int64(1))
}

func supplierWriteDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupManageUserTestDB(t)
	for _, id := range []int{1720, 1721} {
		require.NoError(t, db.Create(&model.User{Id: id, AffCode: strconv.Itoa(id), Username: "provider" + strconv.Itoa(id), Role: common.RoleChannelAdminUser, Status: common.UserStatusEnabled}).Error)
		seedSupplierSession(t, db, id)
	}
	t.Setenv("OWNED_CHANNEL_PROBES_PER_MINUTE", "500")
	return db
}

func supplierRequest(ctx context.Context, owner int, method, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Set("id", owner)
	setSupplierSession(c, owner)
	c.Set("role", common.RoleChannelAdminUser)
	c.Set("use_access_token", true)
	c.Request = httptest.NewRequestWithContext(ctx, method, "/api/channel/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if method == http.MethodPost {
		SupplierAddChannel(c)
	} else {
		SupplierUpdateChannel(c)
	}
	return rec
}

func supplierWriteResult(t *testing.T, rec *httptest.ResponseRecorder, success bool) supplierWriteReply {
	t.Helper()
	var r supplierWriteReply
	require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &r))
	require.Equal(t, success, r.Success, rec.Body.String())
	if success {
		require.Equal(t, http.StatusOK, rec.Code)
	}
	assert.NotContains(t, rec.Body.String(), "secret-")
	return r
}

func TestSupplierWriteBatch(t *testing.T) {
	db := supplierWriteDB(t)
	t.Setenv("OWNED_CHANNEL_LIMIT", "3")
	const batch = `{"mode":"batch","channel":{"type":3,"name":"Azure","base_url":"https://1.1.1.1","other":"2025-04-01-preview","settings":"{\"azure_responses_version\":\"v1\",\"unknown\":\"secret-option\"}","key":"secret-A\n\nsecret-B\nsecret-A","models":"gpt-5.2","owner_user_id":1721,"group":"private","status":1,"weight":999,"priority":0,"owned_approved_at":100,"model_mapping":"{}","tag":"tag1","channel_info":{"is_multi_key":true}}}`
	ctx := t.Context()
	var replies [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i := range replies {
		wg.Go(func() { replies[i] = supplierRequest(ctx, 1720, http.MethodPost, batch) })
	}
	wg.Wait()
	a := supplierWriteResult(t, replies[0], true)
	b := supplierWriteResult(t, replies[1], true)
	require.Equal(t, a.Data, b.Data)
	require.Len(t, a.Data.IDs, 2)
	require.Len(t, a.Data.Results, 3)
	for i, index := range []int{0, 2, 3} {
		assert.Equal(t, index, a.Data.Results[i].Index)
		assert.Equal(t, a.Data.IDs[i%2], a.Data.Results[i].Channel)
	}
	var stored []model.Channel
	require.NoError(t, db.Order("id").Find(&stored).Error)
	require.Len(t, stored, 2)
	for i, ch := range stored {
		assert.Equal(t, a.Data.IDs[i], ch.Id)
		assert.Equal(t, 1720, ch.OwnerUserID)
		assert.Equal(t, common.ChannelStatusManuallyDisabled, ch.Status)
		assert.Zero(t, ch.OwnedApprovedAt)
		assert.Empty(t, ch.Group)
		assert.Zero(t, ch.GetPriority())
		assert.Zero(t, ch.GetWeight())
		assert.Nil(t, ch.HeaderOverride)
		assert.Nil(t, ch.ParamOverride)
		assert.Nil(t, ch.ModelMapping)
		assert.Nil(t, ch.Setting)
		assert.Equal(t, "tag1", ch.GetTag())
		assert.False(t, ch.ChannelInfo.IsMultiKey)
		assert.Equal(t, "2025-04-01-preview", ch.Other)
		assert.JSONEq(t, `{"azure_responses_version":"v1"}`, ch.OtherSettings)
	}
	var audits []model.AuditLog
	require.NoError(t, db.Find(&audits).Error)
	require.Len(t, audits, 2)
	raw, err := common.Marshal(audits)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "secret-")
	// The same credentials with another model or another owner are independent.
	supplierWriteResult(t, supplierRequest(ctx, 1721, http.MethodPost, batch), true)
	supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPost, strings.Replace(batch, "gpt-5.2", "gpt-6.2-astra", 1)), true) // No owner-count cap.
	mixed := strings.Replace(batch, "secret-B", "secret-C", 1)
	r := supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPost, mixed), true)
	assert.Equal(t, a.Data.IDs[0], r.Data.IDs[0])
	assert.NotEqual(t, a.Data.IDs[1], r.Data.IDs[1])
	supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPost, mixed), true)
	t.Setenv("OWNED_CHANNEL_LIMIT", "5")
	other := supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPost, strings.Replace(batch, "gpt-5.2", "gpt-6.2-astra", 1)), true)
	assert.NotEqual(t, a.Data.IDs, other.Data.IDs)
}

func TestSupplierWriteModes(t *testing.T) {
	db := supplierWriteDB(t)
	const body = `{"mode":"multi_to_single","multi_key_mode":"polling","channel":{"type":1,"name":"upstream","base_url":"https://1.1.1.1","key":"secret-A\nsecret-B","models":"gpt-5.2"}}`
	send := func(body string, success bool) supplierWriteReply {
		return supplierWriteResult(t, supplierRequest(t.Context(), 1720, http.MethodPost, body), success)
	}
	for _, bad := range []string{
		strings.Replace(body, "multi_to_single", "single", 1),
		strings.Replace(body, "multi_to_single", "unknown", 1),
		strings.Replace(body, "polling", "unknown", 1),
		strings.Replace(body, "https://1.1.1.1", "http://127.0.0.1", 1),
	} {
		send(bad, false)
	}
	r := send(body, true)
	require.Len(t, r.Data.IDs, 1)
	require.Len(t, r.Data.Results, 2)
	assert.Equal(t, r.Data.ID, r.Data.Results[0].Channel)
	assert.Equal(t, r.Data.ID, r.Data.Results[1].Channel)
	var ch model.Channel
	require.NoError(t, db.Take(&ch, r.Data.ID).Error)
	assert.True(t, ch.ChannelInfo.IsMultiKey)
	assert.Equal(t, constant.MultiKeyModePolling, ch.ChannelInfo.MultiKeyMode)
	assert.Equal(t, []string{"secret-A", "secret-B"}, ch.GetKeys())
}

func TestSupplierWriteApproved(t *testing.T) {
	db := supplierWriteDB(t)
	const single = `{"mode":"single","channel":{"type":1,"name":"service","key":"secret-original","base_url":"https://1.1.1.1","models":"gpt-5.2"}}`
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.Header.Get("Authorization"), "secret-fail") {
			return probeTestReply(401, `{"error":"secret-fail"}`), nil
		}
		return probeTestSuccess(r)
	}))
	r := supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPost, single), true)
	require.Positive(t, r.Data.ID)
	row := func() model.Channel {
		var ch model.Channel
		require.NoError(t, db.Take(&ch, r.Data.ID).Error)
		return ch
	}
	update := func(fields string) string { return `{"id":` + strconv.Itoa(r.Data.ID) + `,` + fields + `}` }
	put := func(fields string, success bool) supplierWriteReply {
		return supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPut, update(fields)), success)
	}
	rec := supplierRequest(ctx, 1721, http.MethodPut, update(`"name":"stolen","key":"secret-other"`))
	require.Equal(t, http.StatusNotFound, rec.Code)
	supplierWriteResult(t, rec, false)
	put(`"base_url":"https://8.8.8.8"`, true)
	assert.Equal(t, "secret-original", row().Key)
	put(`"base_url":"https://1.1.1.1/another"`, true)
	put(`"name":"pending","status":2,"group":"private","weight":500,"priority":1`, true)
	ch := row()
	require.Equal(t, "pending", ch.Name)
	require.Empty(t, ch.Group)
	require.Equal(t, common.ChannelStatusManuallyDisabled, ch.Status)
	require.NoError(t, db.Model(&ch).Updates(map[string]any{"owned_approved_at": 123, "status": common.ChannelStatusEnabled, "group": "private", "priority": 4, "weight": 8}).Error)
	for _, bad := range []string{
		`"weight":0,"priority":100,"group":"other","status":2`,
		`"key":"secret-redirection","base_url":"https://8.8.8.8"`,
		`"models":"new-model"`,
	} {
		put(bad, false)
	}
	assert.Equal(t, "secret-original", row().Key)
	res := put(`"key":"secret-next","key_mode":"append","name":"renamed","models":"gpt-5.2","type":1,"owner_user_id":1721`, true)
	assert.Equal(t, r.Data.ID, res.Data.ID)
	assert.Equal(t, common.ChannelStatusEnabled, res.Data.Status)
	ch = row()
	assert.Equal(t, []string{"secret-original", "secret-next"}, ch.GetKeys())
	put(`"key":"secret-final","key_mode":"replace"`, true)
	ch = row()
	assert.Equal(t, "renamed", ch.Name)
	assert.Equal(t, "secret-final", ch.Key)
	assert.Equal(t, 1720, ch.OwnerUserID)
	assert.Equal(t, "private", ch.Group)
	assert.Equal(t, 8, ch.GetWeight())
	assert.EqualValues(t, 4, ch.GetPriority())
	assert.Equal(t, common.ChannelStatusEnabled, ch.Status)
	assert.Nil(t, ch.HeaderOverride)

	// Rotation no longer depends on the upstream probe response.
	res = put(`"key":"secret-fail"`, true)
	require.Equal(t, "secret-fail", row().Key)
	require.Equal(t, common.ChannelStatusEnabled, res.Data.Status)
}

func TestSupplierWriteProviderForms(t *testing.T) {
	db := supplierWriteDB(t)
	ctx := service.WithOwnedChannelTestDNS(t.Context(), ownedFixtureDNS{})
	for _, tt := range []struct {
		channelType                int
		base, key, other, settings string
	}{
		{constant.ChannelTypeAws, "", "secret-test|us-east-1", "", `{"aws_key_type":"api_key","aws_api_type":"invoke_model"}`},
		{constant.ChannelTypeVertexAi, "", "secret-test", `{"default":"global"}`, `{"vertex_key_type":"api_key","vertex_project_id":"test-project"}`},
		{constant.ChannelTypeAdvancedCustom, "https://1.1.1.1", "secret-test", "", `{"advanced_custom":{"advanced_routes":[{"incoming_path":"/v1/chat/completions","upstream_path":"/v1/chat/completions"}]}}`},
	} {
		input := gin.H{"type": tt.channelType, "key": tt.key, "name": "fixture", "base_url": tt.base, "models": "test-model", "other": tt.other, "settings": tt.settings}
		body, err := common.Marshal(gin.H{"mode": "single", "channel": input})
		require.NoError(t, err)
		r := supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPost, string(body)), true)
		var stored model.Channel
		require.NoError(t, db.Take(&stored, r.Data.ID).Error)
		require.NotEmpty(t, stored.GetBaseURL())
		view, err := common.Marshal(supplierChannelView(&stored))
		require.NoError(t, err)
		assert.NotContains(t, string(view), "secret-")
		// Typical clients submit the entire GET response with an empty key.
		supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPut, string(view)), true)
		var after model.Channel
		require.NoError(t, db.Take(&after, r.Data.ID).Error)
		require.Equal(t, stored.Key, after.Key)
		require.Equal(t, stored.Status, after.Status)
		require.Equal(t, stored.GetBaseURL(), after.GetBaseURL())
		require.Equal(t, stored.Type, after.Type)
		require.Equal(t, stored.GetModels(), after.GetModels())
		require.Equal(t, stored.OwnerUserID, after.OwnerUserID)
		require.Equal(t, ownedCloudConfig(&stored), ownedCloudConfig(&after))
	}
}

func TestSupplierManagementIsolation(t *testing.T) {
	db := supplierWriteDB(t)
	ctx := t.Context()
	newRow := func(owner int, name string) int {
		body := fmt.Sprintf(`{"mode":"single","channel":{"type":1,"name":%q,"models":"gpt-6.2-astra","base_url":"https://1.1.1.1","key":"secret-%s"}}`, name, name)
		return supplierWriteResult(t, supplierRequest(ctx, owner, "POST", body), true).Data.ID
	}
	first, second, foreign := newRow(1720, "A-company"), newRow(1720, "B-company"), newRow(1721, "Other")
	call := func(h gin.HandlerFunc, id int, method, path, body string, code int, ok bool) string {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set("id", 1720)
		setSupplierSession(c, 1720)
		c.Set("role", common.RoleChannelAdminUser)
		c.Set("use_access_token", true)
		if id != 0 {
			c.Params = gin.Params{{Key: "id", Value: strconv.Itoa(id)}}
		}
		c.Request = httptest.NewRequestWithContext(ctx, method, "https://supplier.jackey.ai/api/channel/"+path, strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		h(c)
		require.Equal(t, code, rec.Code, rec.Body.String())
		var result struct{ Success bool }
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &result))
		require.Equal(t, ok, result.Success, rec.Body.String())
		for _, hidden := range []string{"secret-", "Other", "private-sku", "hidden-header"} {
			require.NotContains(t, rec.Body.String(), hidden)
		}
		return rec.Body.String()
	}
	row := func(id int) model.Channel {
		var ch model.Channel
		require.NoError(t, db.Take(&ch, id).Error)
		return ch
	}
	ids := func(id1, id2, status int) string { return fmt.Sprintf(`{"ids":[%d,%d],"status":%d}`, id1, id2, status) }
	call(SupplierChannel, foreign, "GET", "x", "", 404, false)
	call(SupplierTestChannel, foreign, "GET", "test/x", "", 404, false)
	call(SupplierFetchModels, foreign, "GET", "fetch_models/x", "", 404, false)
	call(SupplierFetchModels, 0, "POST", "fetch_models", fmt.Sprintf(`{"channel_id":%d}`, foreign), 404, false)
	call(SupplierDeleteChannel, foreign, "DELETE", "x", "", 404, false)
	call(SupplierChannelStatus, foreign, "POST", "x/status", `{"status":1}`, 404, false)
	call(SupplierChannelStatus, first, "POST", "x/status", `{"status":1}`, 200, false)
	call(SupplierDeleteChannel, 0, "POST", "batch", ids(first, foreign, 2), 404, false)
	call(SupplierDeleteChannel, 0, "POST", "batch", ids(first, first, 2), 404, false)
	require.Equal(t, "A-company", row(first).Name)
	require.Contains(t, call(SupplierChannels, 0, "GET", "?page_size=1&sort_by=priority", "", 200, true), `"total":2`)
	require.Contains(t, call(SupplierChannels, 0, "GET", "search?keyword=Other", "", 200, true), `"total":0`)
	require.Contains(t, call(SupplierChannels, 0, "GET", "search?keyword=company&model=gpt&status=disabled&type=1", "", 200, true), `"total":2`)
	require.Contains(t, call(SupplierChannels, 0, "GET", "search?keyword=%25", "", 200, true), `"total":0`)
	require.Contains(t, call(SupplierModels, 0, "GET", "models_enabled", "", 200, true), `"data":[]`)
	ch := row(first)
	require.NoError(t, db.Model(&ch).Updates(map[string]any{"group": "private-sku", "weight": 25, "priority": 7, "owned_approved_at": common.GetTimestamp(), "header_override": "hidden-header"}).Error)
	require.Contains(t, call(SupplierChannel, first, "GET", "x", "", 200, true), `"priority":0`)
	call(SupplierChannelStatus, 0, "POST", "status/batch", ids(first, second, 1), 200, false)
	require.Equal(t, common.ChannelStatusManuallyDisabled, row(first).Status)
	call(SupplierChannelStatus, first, "POST", "x/status", `{"status":1,"priority":100,"weight":999}`, 200, true)
	require.Contains(t, call(SupplierModels, 0, "GET", "models_enabled", "", 200, true), "gpt-6.2-astra")
	call(SupplierChannelStatus, 0, "POST", "status/batch", ids(first, foreign, 2), 404, false)
	require.Equal(t, common.ChannelStatusEnabled, row(first).Status)
	require.Contains(t, call(SupplierChannelStatus, 0, "POST", "status/batch", ids(first, second, 2), 200, true), `"data":2`)
	after := row(first)
	require.Equal(t, "private-sku", after.Group)
	require.EqualValues(t, 7, after.GetPriority())
	require.Equal(t, 25, after.GetWeight())
	require.Equal(t, common.ChannelStatusManuallyDisabled, after.Status)
	require.NoError(t, db.Model(&after).Update("other_info", `{"sku_429_recovery_phase":"cooldown"}`).Error)
	call(SupplierChannelStatus, first, "POST", "x/status", `{"status":1}`, 200, true)
	require.NoError(t, db.Model(&after).Updates(map[string]any{"platform_blocked": true, "other_info": ""}).Error)
	require.Contains(t, call(SupplierChannelStatus, first, "POST", "x/status", `{"status":1}`, 200, false), `"code":"platform_blocked"`)
	require.True(t, row(first).PlatformBlocked)
	call(SupplierDeleteChannel, first, "DELETE", "x", "", 200, true)
	call(SupplierDeleteChannel, second, "DELETE", "x", "", 200, true)
	call(SupplierChannel, second, "GET", "x", "", 404, false)
	third, fourth := newRow(1720, "third"), newRow(1720, "fourth")
	require.Contains(t, call(SupplierDeleteChannel, 0, "POST", "batch", ids(third, fourth, 2), 200, true), `"data":2`)
	require.Contains(t, call(SupplierChannels, 0, "GET", "", "", 200, true), `"total":0`)
	require.Equal(t, "Other", row(foreign).Name)
}

func TestSupplierAzureSmoke(t *testing.T) {
	supplierWriteDB(t)
	const body = `{"mode":"single","channel":{"type":3,"name":"Azure fixture","base_url":"https://1.1.1.1","other":"2025-04-01-preview","key":"secret-azure","models":"gpt-6.2-astra","model_mapping":"{\"gpt-6.2-astra\":\"my-azure-deployment\"}","test_model":"gpt-6.2-astra"}}`
	id := supplierWriteResult(t, supplierRequest(t.Context(), 1720, "POST", body), true).Data.ID
	const chat = `data: {"choices":[{"delta":{"content":"Hi"},"finish_reason":"stop"}]}
data: [DONE]
`
	const responses = `data: {"type":"response.output_text.delta","delta":"Hi"}
data: {"type":"response.completed","response":{"status":"completed"}}
`
	unfinished, _, _ := strings.Cut(responses, "\ndata:")
	probe := func(t *testing.T, query string, transport probeTestTransport) string {
		t.Helper()
		ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, transport)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set("id", 1720)
		c.AddParam("id", strconv.Itoa(id))
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/channel/test/"+strconv.Itoa(id)+"?"+query, nil)
		SupplierTestChannel(c)
		require.Equal(t, http.StatusOK, w.Code)
		require.NotContains(t, w.Body.String(), "secret-")
		return w.Body.String()
	}
	for _, tc := range []struct {
		query, reply string
		ok           bool
	}{
		{"openai", probeTestChatResponse, true},
		{"openai-response", `{"object":"response","status":"completed","output":[{"content":[{"text":"Hi"}]}]}`, true},
		{"openai&stream=true", chat, true},
		{"openai&stream=true&require_completed=false", chat, true},
		{"openai&stream=true", strings.Split(chat, "data: [DONE]")[0], false},
		{"openai-response&stream=true&require_completed=false", responses, true},
		{"openai-response&stream=true&require_completed=false", unfinished, false},
		{"openai-response&stream=true&require_completed=true", responses, true},
		{"openai-response&stream=true", `data: {"type":"response.failed","response":{"status":"failed"}}`, false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			calls := 0
			transport := probeTestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				defer r.Body.Close()
				assert.Equal(t, "secret-azure", r.Header.Get("api-key"))
				if strings.Contains(tc.query, "response") {
					assert.Contains(t, r.URL.Path, "/responses")
					assert.Contains(t, string(body), `"max_output_tokens":256`)
				} else {
					assert.Contains(t, r.URL.Path, "/deployments/my-azure-deployment/chat/completions")
					assert.Contains(t, string(body), `"max_completion_tokens":256`)
				}
				if strings.Contains(tc.query, "stream=true") {
					assert.Contains(t, string(body), `"stream":true`)
				}
				return probeTestReply(200, tc.reply), nil
			})
			result := probe(t, "model=gpt-6.2-astra&endpoint_type="+tc.query, transport)
			require.Equal(t, 1, calls)
			require.Contains(t, result, fmt.Sprintf(`"success":%t`, tc.ok))
			if strings.HasSuffix(tc.query, "&require_completed=true") && tc.ok {
				require.Contains(t, result, `"completed":true`)
			} else {
				require.NotContains(t, result, `"completed":`)
			}
		})
	}
	for _, query := range []string{
		"model=gpt-6.2-astra&endpoint_type=openai-response&stream=true&require_completed=",
		"model=gpt-6.2-astra&endpoint_type=openai-response&stream=true&require_completed=1",
		"model=gpt-6.2-astra&endpoint_type=openai-response&stream=true&require_completed=true&require_completed=false",
		"model=gpt-6.2-astra&endpoint_type=openai-response&stream=true&require_completed=false&require_completed=false",
		"model=gpt-6.2-astra&endpoint_type=openai-response&stream=1&require_completed=true",
		"endpoint_type=openai-response&stream=true&require_completed=true",
	} {
		t.Run(query, func(t *testing.T) {
			transport := probeTestTransport(func(r *http.Request) (*http.Response, error) {
				t.Error("invalid test parameters reached the upstream")
				return probeTestReply(200, responses), nil
			})
			result := probe(t, query, transport)
			assert.Contains(t, result, `"success":false`)
			assert.Contains(t, result, `"message_key":"Invalid parameters"`)
			assert.NotContains(t, result, `"completed":`)
		})
	}
	assert.False(t, validSupplierTestStream([]byte(`data: {"error":{"message":"throttled"}}`), constant.EndpointTypeOpenAI))
}
func TestSupplierDeploymentMapping(t *testing.T) {
	db := supplierWriteDB(t)
	const body = `{"mode":"single","channel":{"type":3,"base_url":"https://1.1.1.1","name":"Azure alias","other":"2025-04-01-preview","key":"secret-fixture","models":"alpha,beta","model_mapping":"{\"alpha\":\"dep-a\"}","test_model":"alpha"}}`
	send := func(s string, ok bool) int {
		return supplierWriteResult(t, supplierRequest(t.Context(), 1720, "POST", s), ok).Data.ID
	}
	id := send(body, true)
	require.Equal(t, id, send(body, true))
	require.NotEqual(t, id, send(strings.Replace(body, "dep-a", "dep-b", 1), true))
	for _, invalid := range []string{"../other", "bad%2fdeployment", "https://invalid.example", ""} {
		send(strings.Replace(body, "dep-a", invalid, 1), false)
	}
	send(strings.Replace(body, `"test_model":"alpha"`, `"test_model":"third"`, 1), false)
	put := func(payload string, ok bool) {
		res := supplierRequest(t.Context(), 1720, "PUT", fmt.Sprintf(`{"id":%d,%s}`, id, payload))
		supplierWriteResult(t, res, ok)
	}
	put(`"model_mapping":"{\"alpha\":\"beta\",\"beta\":\"alpha\"}"`, false)
	put(`"model_mapping":"{\"foreign\":\"beta\"}"`, false)
	put(`"model_mapping":"{\"alpha\":\"dept-1\"}","test_model":"beta"`, true)
	var ch model.Channel
	require.NoError(t, db.Take(&ch, id).Error)
	require.NotNil(t, ch.TestModel)
	require.Equal(t, "beta", *ch.TestModel)
	require.JSONEq(t, `{"alpha":"dept-1"}`, ch.GetModelMapping())
	require.NoError(t, db.Model(&ch).Update("owned_approved_at", common.GetTimestamp()).Error)
	put(`"model_mapping":"{\"alpha\":\"dept-2\"}"`, false)
	put(`"name":"roundtrip","model_mapping":"{  \"alpha\" : \"dept-1\"}"`, true)
	require.NoError(t, db.Take(&ch, id).Error)
	require.Equal(t, "roundtrip", ch.Name)
	require.JSONEq(t, `{"alpha":"dept-1"}`, ch.GetModelMapping())
}

func TestSupplierMultiKey(t *testing.T) {
	db := supplierWriteDB(t)
	ch := model.Channel{
		OwnerUserID: 1720, Name: "multi", Type: constant.ChannelTypeOpenAI, BaseURL: new("https://1.1.1.1"), Models: "gpt-5.2",
		Status: common.ChannelStatusEnabled, Group: "private-route", Weight: new(uint(80)), Priority: new(int64(10)), OwnedApprovedAt: 10,
		Key: "secret-original\nsecret-manual\nsecret-auto\nsecret-stable",
		ChannelInfo: model.ChannelInfo{
			IsMultiKey: true, MultiKeySize: 4, MultiKeyMode: constant.MultiKeyModePolling,
			MultiKeyStatusList:   map[int]int{1: common.ChannelStatusManuallyDisabled, 2: common.ChannelStatusAutoDisabled},
			MultiKeyDisabledTime: map[int]int64{2: 1234}, MultiKeyDisabledReason: map[int]string{2: "status_code=429, secret-error"},
		},
	}
	require.NoError(t, db.Create(&ch).Error)
	snapshot := func() model.Channel {
		var stored model.Channel
		require.NoError(t, db.Take(&stored, ch.Id).Error)
		return stored
	}
	invoke := func(ctx context.Context, owner int, req MultiKeyManageRequest, ok bool) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set("id", owner)
		setSupplierSession(c, owner)
		c.Set("role", common.RoleChannelAdminUser)
		req.ChannelId = ch.Id
		body, err := common.Marshal(req)
		require.NoError(t, err)
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/channel/multi_key/manage", strings.NewReader(string(body)))
		SupplierMultiKey(c)
		if owner != 1720 {
			require.Equal(t, http.StatusNotFound, rec.Code)
		}
		var result struct{ Success bool }
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &result))
		require.Equal(t, ok, result.Success, rec.Body.String())
		assert.NotContains(t, rec.Body.String(), "secret-")
		assert.NotContains(t, rec.Body.String(), "private-route")
		return rec.Body.Bytes()
	}
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(probeTestSuccess))
	send := func(action string, key *int, ok bool) []byte {
		t.Helper()
		return invoke(ctx, 1720, MultiKeyManageRequest{Action: action, KeyIndex: key}, ok)
	}
	for _, action := range []string{"get_key_status", "disable_key", "delete_key", "enable_key", "enable_all_keys", "disable_all_keys", "delete_disabled_keys"} {
		invoke(ctx, 1721, MultiKeyManageRequest{Action: action, KeyIndex: new(0)}, false)
	}
	b := invoke(ctx, 1720, MultiKeyManageRequest{Action: "get_key_status", Status: new(common.ChannelStatusAutoDisabled), Page: 1000, PageSize: 1}, true)
	var page struct{ Data MultiKeyStatusResponse }
	require.NoError(t, common.Unmarshal(b, &page))
	assert.Equal(t, 2, page.Data.EnabledCount)
	assert.Equal(t, 1, page.Data.ManualDisabledCount)
	assert.Equal(t, 1, page.Data.AutoDisabledCount)
	assert.Equal(t, 1, page.Data.Total)
	assert.Equal(t, 1, page.Data.Page)
	require.Len(t, page.Data.Keys, 1)
	assert.Equal(t, 2, page.Data.Keys[0].Index)
	assert.Equal(t, "rate_limit", page.Data.Keys[0].Reason)
	assert.EqualValues(t, 1234, page.Data.Keys[0].DisabledTime)
	send("delete_key", nil, false)
	send("disable_key", new(-1), false)
	send("enable_key", new(4), false)
	send("unknown", nil, false)
	fail := context.WithValue(ctx, OwnedProbeTransportKey{}, probeTestTransport(func(*http.Request) (*http.Response, error) {
		return probeTestReply(401, `{"error":"secret-auth"}`), nil
	}))
	invoke(fail, 1720, MultiKeyManageRequest{Action: "enable_key", KeyIndex: new(1)}, true)
	send("disable_key", new(1), true)
	assert.Equal(t, ch.Key, snapshot().Key)
	assert.Equal(t, ch.ChannelInfo.MultiKeyStatusList, snapshot().ChannelInfo.MultiKeyStatusList)

	b = send("delete_disabled_keys", nil, true)
	require.Contains(t, string(b), `"data":1`)
	assert.Equal(t, "secret-original\nsecret-manual\nsecret-stable", snapshot().Key)
	send("delete_disabled_keys", nil, false)
	send("delete_key", new(0), true)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, snapshot().ChannelInfo.MultiKeyStatusList[0])
	send("disable_key", new(1), true)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, snapshot().Status)
	send("enable_key", new(1), true)
	assert.Equal(t, common.ChannelStatusEnabled, snapshot().Status)
	send("disable_all_keys", nil, true)
	send("disable_all_keys", nil, false)
	// Exhaustion in the live request path uses AutoDisabled with the same reason.
	require.NoError(t, db.Model(&ch).Update("status", common.ChannelStatusAutoDisabled).Error)
	invoke(fail, 1720, MultiKeyManageRequest{Action: "enable_all_keys"}, true)
	assert.Equal(t, common.ChannelStatusEnabled, snapshot().Status)
	send("enable_all_keys", nil, true)
	assert.Equal(t, common.ChannelStatusEnabled, snapshot().Status)
	send("delete_key", new(1), true)
	send("delete_key", new(0), false)
	require.NoError(t, db.Model(&ch).Update("platform_blocked", true).Error)
	send("disable_all_keys", nil, true)
	// Keys can be repaired while the platform hold still prevents routing.
	send("enable_all_keys", nil, true)
	held := snapshot()
	require.True(t, held.PlatformBlocked)
	require.Equal(t, common.ChannelStatusManuallyDisabled, held.Status)
	send("disable_all_keys", nil, true)
	require.NoError(t, db.Model(&ch).Updates(map[string]any{"platform_blocked": false, "other_info": `{"sku_429_recovery_phase":"recovering"}`}).Error)
	send("enable_key", new(0), true)
	active := snapshot()
	assert.Equal(t, "secret-manual", active.Key)
	assert.Equal(t, ch.Group, active.Group)
	assert.Equal(t, ch.GetPriority(), active.GetPriority())
	assert.Equal(t, ch.GetWeight(), active.GetWeight())
	assert.Equal(t, ch.OwnerUserID, active.OwnerUserID)
}

func TestSupplierCloudCredentialBatches(t *testing.T) {
	db := supplierWriteDB(t)
	ctx := service.WithOwnedChannelTestDNS(t.Context(), ownedFixtureDNS{})
	for _, tc := range []struct {
		kind                                int
		name, base, suffix, other, settings string
	}{
		{constant.ChannelTypeAzure, "azure", "https://1.1.1.1", "", "2025-04-01-preview", ""},
		{constant.ChannelTypeAws, "bedrock", "", "|us-east-1", "", `{"aws_key_type":"api_key","aws_api_type":"invoke_model"}`},
		{constant.ChannelTypeVertexAi, "vertex", "", "", "global", `{"vertex_key_type":"api_key","vertex_project_id":"demo-project"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := make([]string, 257)
			for i := range keys {
				keys[i] = fmt.Sprintf("secret-%d%s", i, tc.suffix)
			}
			send := func(mode string, n int, ok bool) supplierWriteReply {
				t.Helper()
				in := gin.H{"name": tc.name, "type": tc.kind, "models": "demo", "key": strings.Join(keys[:n], "\n"), "base_url": tc.base, "other": tc.other, "settings": tc.settings}
				body, err := common.Marshal(gin.H{"mode": mode, "channel": in})
				require.NoError(t, err)
				return supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPost, string(body)), ok)
			}
			split := send("batch", 20, true)
			require.Len(t, split.Data.IDs, 20)
			id := send("multi_to_single", 256, true).Data.ID
			var stored model.Channel
			require.NoError(t, db.Take(&stored, id).Error)
			assert.Equal(t, keys[:256], stored.GetKeys())
			send("multi_to_single", 257, false)
		})
	}
	t.Run("vertex-service-accounts", func(t *testing.T) {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)
		der, err := x509.MarshalPKCS8PrivateKey(key)
		require.NoError(t, err)
		privateKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
		accounts := make([]gin.H, 17)
		for i := range accounts {
			accounts[i] = gin.H{
				"project_id": "demo-project", "client_email": "fixture@demo-project.iam.gserviceaccount.com",
				"private_key": privateKey, "private_key_id": fmt.Sprintf("demo-%d", i),
			}
		}
		raw, err := common.Marshal(accounts)
		require.NoError(t, err)
		body, err := common.Marshal(gin.H{"mode": "batch", "channel": gin.H{
			"type": constant.ChannelTypeVertexAi, "name": "vertex", "models": "demo", "other": "global",
			"settings": `{"vertex_key_type":"json"}`, "key": string(raw),
		}})
		require.NoError(t, err)
		w := supplierRequest(ctx, 1720, http.MethodPost, string(body))
		require.NotContains(t, w.Body.String(), "BEGIN PRIVATE KEY")
		require.Len(t, supplierWriteResult(t, w, true).Data.IDs, len(accounts))
	})
}

func TestSupplierTagIsolation(t *testing.T) {
	db, user := setupSupplierDirect(t)
	call := func(h gin.HandlerFunc, body string) *httptest.ResponseRecorder {
		return supplierSessionCall(t.Context(), user, common.RoleChannelAdminUser, h, http.MethodPost, 0, body, "")
	}
	id := supplierWriteResult(t, call(SupplierAddChannel, supplierAstraBody), true).Data.ID
	foreign := model.Channel{OwnerUserID: 1721, Name: "Other", Key: "foreign-test", Status: common.ChannelStatusEnabled, Tag: new("same")}
	require.NoError(t, db.Create(&foreign).Error)
	read := func(id int) *model.Channel {
		var ch model.Channel
		require.NoError(t, db.Take(&ch, id).Error)
		return &ch
	}
	tag := func(value string) string { return fmt.Sprintf(`{"ids":[%d],"tag":%s}`, id, value) }
	require.Equal(t, 404, call(SupplierBatchSetChannelTag, fmt.Sprintf(`{"ids":[%d,%d],"tag":"same"}`, id, foreign.Id)).Code)
	require.Empty(t, read(id).GetTag())
	require.Contains(t, call(SupplierBatchSetChannelTag, tag(`"bad\nlabel"`)).Body.String(), `"success":false`)
	require.Contains(t, call(SupplierBatchSetChannelTag, tag(`"  same  "`)).Body.String(), `"data":1`)
	require.Equal(t, "same", read(id).GetTag())
	var ability model.Ability
	require.NoError(t, db.Where("channel_id = ?", id).Take(&ability).Error)
	require.NotNil(t, ability.Tag)
	assert.Equal(t, "same", *ability.Tag)
	// The web confirmation only includes this owner's exact tag members.
	webPayload := tag(`"same"`)
	require.Contains(t, call(OwnedDisableTagChannels, webPayload).Body.String(), `"success":true`)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, read(id).Status)
	assert.Equal(t, common.ChannelStatusEnabled, read(foreign.Id).Status)
	require.Contains(t, call(OwnedEnableTagChannels, webPayload).Body.String(), `"success":true`)
	assert.Equal(t, common.ChannelStatusEnabled, read(id).Status)
	require.Contains(t, call(SupplierDisableTagChannels, `{"tag":"  "}`).Body.String(), `"success":false`)
	require.Contains(t, call(SupplierDisableTagChannels, `{"tag":"same","status":1}`).Body.String(), `"success":true`)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, read(id).Status)
	assert.Equal(t, common.ChannelStatusEnabled, read(foreign.Id).Status)
	require.Contains(t, call(SupplierEnableTagChannels, `{"tag":"same"}`).Body.String(), `"success":true`)
	assert.Equal(t, common.ChannelStatusEnabled, read(id).Status)
	_, err := model.SetPlatformChannelStatuses([]int{id}, common.ChannelStatusManuallyDisabled, "manual operation")
	require.NoError(t, err)
	require.Contains(t, call(OwnedEnableTagChannels, webPayload).Body.String(), `"code":"platform_blocked"`)
	require.Contains(t, call(SupplierEnableTagChannels, `{"tag":"same"}`).Body.String(), `"code":"platform_blocked"`)
	require.Contains(t, call(SupplierBatchSetChannelTag, tag("null")).Body.String(), `"success":true`)
	held := read(id)
	assert.True(t, held.PlatformBlocked)
	assert.Nil(t, held.Tag)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, held.Status)
	assert.Equal(t, "same", read(foreign.Id).GetTag())
}

func TestSupplierLargeBatchAtomicity(t *testing.T) {
	db, user := setupSupplierDirect(t)
	// Force a second SQL batch and verify a foreign final ID rolls back all prior IDs.
	rows := make([]model.Channel, 502)
	for i := range rows {
		rows[i] = model.Channel{OwnerUserID: user.UserID, Status: common.ChannelStatusEnabled, Type: 1, Name: "fixture", Key: "sample", Models: "demo"}
	}
	rows[len(rows)-1].OwnerUserID = 1721
	require.NoError(t, db.CreateInBatches(rows, 15).Error)
	var ids []int
	require.NoError(t, db.Model(&model.Channel{}).Order("id").Pluck("id", &ids).Error)
	require.Len(t, ids, len(rows))
	call := func(handler gin.HandlerFunc, ids []int) *httptest.ResponseRecorder {
		body, err := common.Marshal(ChannelStatusBatchRequest{Ids: ids, Status: common.ChannelStatusManuallyDisabled})
		require.NoError(t, err)
		return supplierSessionCall(t.Context(), user, common.RoleChannelAdminUser, handler, http.MethodPost, 0, string(body), "")
	}
	require.Equal(t, 404, call(SupplierChannelStatus, ids).Code)
	var n int64
	require.NoError(t, db.Model(&model.Channel{}).Where("status = ?", common.ChannelStatusEnabled).Count(&n).Error)
	require.EqualValues(t, len(rows), n)
	owned := ids[:len(ids)-1]
	require.Contains(t, call(SupplierChannelStatus, owned).Body.String(), `"data":501`)
	require.Equal(t, 404, call(SupplierDeleteChannel, ids).Code)
	require.Contains(t, call(SupplierDeleteChannel, owned).Body.String(), `"data":501`)
	require.NoError(t, db.Model(&model.Channel{}).Where("owner_user_id = ?", user.UserID).Count(&n).Error)
	assert.Zero(t, n)
	require.NoError(t, db.Model(&model.Channel{}).Where("owner_user_id = ?", 1721).Count(&n).Error)
	assert.EqualValues(t, 1, n)
}
