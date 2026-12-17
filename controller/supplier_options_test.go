package controller

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/require"
)

func TestSupplierCrossHostAndOptions(t *testing.T) {
	db, user := setupSupplierDirect(t)
	ctx := t.Context()
	id := supplierWriteResult(t, supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierAddChannel, "POST", 0, supplierAstraBody, ""), true).Data.ID
	read := func() *model.Channel { var ch model.Channel; require.NoError(t, db.Take(&ch, id).Error); return &ch }
	put := func(fields string, ok bool) {
		rec := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierUpdateChannel, "PUT", id, fmt.Sprintf(`{"id":%d,%s}`, id, fields), "")
		supplierWriteResult(t, rec, ok)
	}
	require.True(t, summarizeOwned(read()).CanReuseKey)
	blocked := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, SupplierUpdateChannel, "PUT", id, fmt.Sprintf(`{"id":%d,"base_url":"https://8.8.8.8"}`, id), "")
	require.NotContains(t, blocked.Body.String(), `"state":"active"`)
	require.Equal(t, "https://1.1.1.1", read().GetBaseURL())
	require.NoError(t, db.Model(&model.SupplierGrant{}).Where("owner_user_id = ?", user.UserID).Updates(map[string]any{"allowed_hosts": "[]", "revision": 2}).Error)
	put(`"base_url":"https://8.8.8.8","header_override":"{\"X-Custom\":\"secret-header\",\"Api-Key\":\"{api_key}\"}","param_override":"{\"operations\":[{\"mode\":\"move\",\"from\":\"max_tokens\",\"to\":\"max_completion_tokens\"}]}","status_code_mapping":"{\"502\":\"503\",\"408\":504}","auto_ban":0,"openai_organization":"org-demo"`, true)
	ch := read()
	require.Equal(t, "https://8.8.8.8", ch.GetBaseURL())
	require.Equal(t, "secret-direct", ch.Key)
	require.Equal(t, "org-demo", *ch.OpenAIOrganization)
	require.False(t, ch.GetAutoBan())
	require.JSONEq(t, `{"502":"503","408":504}`, ch.GetStatusCodeMapping())
	require.True(t, summarizeOwned(ch).CanReuseKey)
	require.True(t, summarizeOwned(ch).HasHeaderOverride)
	got, err := relaycommon.ApplyParamOverride([]byte(`{"max_tokens":11}`), ch.GetParamOverride(), nil)
	require.NoError(t, err)
	require.JSONEq(t, `{"max_completion_tokens":11}`, string(got))
	var seen bool
	transport := probeTestTransport(func(req *http.Request) (*http.Response, error) {
		seen = true
		require.Equal(t, "secret-header", req.Header.Get("X-Custom"))
		require.Equal(t, "secret-direct", req.Header.Get("Api-Key"))
		return probeTestSuccess(req)
	})
	probeCtx := context.WithValue(ctx, OwnedProbeTransportKey{}, transport)
	res, err := runOwnedChannelProbes(probeCtx, ch, []string{ch.Key}, ch.GetModels())
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.True(t, seen)
	resp := supplierSessionCall(ctx, user, common.RoleChannelAdminUser, UpdateOwnedChannel, "PATCH", id, `{"base_url":"https://1.1.1.1","expected_type":3,"expected_base_url":"https://8.8.8.8"}`, "")
	require.Contains(t, resp.Body.String(), `"success":true`)
	require.Equal(t, "https://1.1.1.1", read().GetBaseURL())
	require.NotContains(t, resp.Body.String(), "secret-")
	require.NoError(t, db.Model(ch).UpdateColumn("key", "secret-platform").Error)
	put(`"base_url":"https://8.8.8.8"`, false)
	require.False(t, summarizeOwned(read()).CanReuseKey)
	put(`"key":"secret-owned","key_mode":"append"`, true)
	put(`"base_url":"https://8.8.8.8"`, false)
	put(`"key":"secret-owned","key_mode":"replace","base_url":"https://8.8.8.8"`, true)
	require.Equal(t, "secret-owned", read().Key)
	put(`"header_override":"","param_override":"{}","status_code_mapping":"","auto_ban":1,"openai_organization":""`, true)
	ch = read()
	require.False(t, nonemptyOverride(ch.HeaderOverride))
	require.False(t, nonemptyOverride(ch.ParamOverride))
	require.True(t, ch.GetAutoBan())
	require.Empty(t, ch.GetStatusCodeMapping())
	require.NoError(t, db.Model(ch).UpdateColumn("header_override", `{"X-Platform":"secret-saved"}`).Error)
	put(`"base_url":"https://1.1.1.1"`, false)
	put(`"header_override":""`, false)
	put(`"header_override":"{}","base_url":"https://1.1.1.1"`, false)
	require.Equal(t, "secret-saved", read().GetHeaderOverride()["X-Platform"])
	require.NoError(t, db.Model(ch).Updates(map[string]any{"param_override": `{"temperature":0.1}`, "OpenAIOrganization": "org-platform"}).Error)
	put(`"param_override":""`, false)
	put(`"openai_organization":"org-platform"`, false)
	put(`"openai_organization":""`, false)
	require.False(t, supplierProvided(read(), supplierOrgProof, read().OpenAIOrganization))
	var audits []model.AuditLog
	require.NoError(t, db.Find(&audits).Error)
	raw, err := common.Marshal(audits)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "secret-header")
}

func TestSupplierOptionBoundaries(t *testing.T) {
	db := supplierWriteDB(t)
	body := `{"mode":"single","channel":{"name":"test","type":1,"key":"secret-upstream","base_url":"https://1.1.1.1","models":"gpt-4o","auto_ban":0,"header_override":"{\"X-Env\":\"secret-env\"}","param_override":"{\"temperature\":0.1}"}}`
	id := supplierWriteResult(t, supplierRequest(t.Context(), 1720, "POST", body), true).Data.ID
	var ch model.Channel
	require.NoError(t, db.Take(&ch, id).Error)
	require.False(t, ch.GetAutoBan())
	require.Equal(t, "secret-env", ch.GetHeaderOverride()["X-Env"])
	require.True(t, supplierProvided(&ch, supplierHeaderProof, ch.HeaderOverride))
	for _, bad := range []string{
		`"auto_ban":2`, `"openai_organization":"bad\r\ntext"`,
		`"status_code_mapping":"{\"429\":200}"`,
		`"header_override":"secret-raw"`, `"header_override":"{\"Host\":\"x\"}"`,
		`"header_override":"{\"*\":\"true\"}"`, `"header_override":"{\"X-Token\":\"{client_header:Authorization}\"}"`,
		`"param_override":"{\"messages\":[]}"`, `"param_override":"{\"operations\":[{\"mode\":\"pass_headers\"}]}"`,
		`"param_override":"{\"max_tokens\":18446744073709551615}"`,
		`"param_override":"{\"operations\":[{\"mode\":\"set\",\"path\":\"max_completion_tokens\",\"value\":-1}]}"`,
		`"param_override":"{\"operations\":[{\"mode\":\"move\",\"from\":\"seed\",\"to\":\"max_output_tokens\"}]}"`,
		`"setting":"secret-raw"`, `"setting":"{\"request_plugins\":[\"privileged\"]}"`,
	} {
		supplierWriteResult(t, supplierRequest(t.Context(), 1720, "PUT", fmt.Sprintf(`{"id":%d,%s}`, id, bad)), false)
	}
	require.NoError(t, db.Take(&ch, id).Error)
	require.Equal(t, "secret-env", ch.GetHeaderOverride()["X-Env"])
	require.False(t, ch.GetAutoBan())
	copied, err := supplierCopyDraft(&ch, "-copy")
	require.NoError(t, err)
	require.True(t, supplierProvided(copied, supplierKeyProof, &copied.Key))
	require.True(t, supplierProvided(copied, supplierHeaderProof, copied.HeaderOverride))
	copied.OwnerUserID++
	require.False(t, supplierProvided(copied, supplierKeyProof, &copied.Key))
}
