package controller

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
)

func TestSupplierDiscoveryDraftTransport(t *testing.T) {
	t.Setenv("OWNED_CHANNEL_PROBES_PER_MINUTE", "200")
	var calls []string
	db, r := ownedConfigFixture(t, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		calls = append(calls, req.Header.Get("X-Custom"))
		return probeTestReply(200, `{"data":[{"id":"fixture-model"},{"id":"sensitive-header"},{"id":"fixture-password"}]}`), nil
	}))
	r.POST("/supplier", SupplierFetchModels)
	const options = `"proxy":"https://m:fixture-password@1.1.1.1:8888","header_override":"{\"X-Custom\":\"sensitive-header\"}"`
	for _, path := range []string{"/fetch_models", "/supplier"} {
		const base = `"type":1,"base_url":"https://1.1.1.1","key":"fresh-local-fixture"`
		before := len(calls)
		reply := ownedConfigRequest(r, http.MethodPost, path, 21, "{"+base+","+options+"}").Body.String()
		require.Contains(t, reply, `"data":["fixture-model"]`)
		require.Equal(t, []string{"sensitive-header"}, calls[before:])
		for _, bad := range []string{`"proxy":"http://127.0.0.1"`, `"proxy":"socks5h://1.1.1.1"`, `"header_override":"{\"Host\":\"invalid\"}"`, `"header_override":"{\"X-Custom\":\"{client_header:Authorization}\"}"`, `"proxy":"wrong"`} {
			reply = ownedConfigRequest(r, http.MethodPost, path, 21, "{"+base+","+bad+"}").Body.String()
			require.Contains(t, reply, `"success":false`, bad)
		}
		require.Len(t, calls, before+1)
	}
	var n int64
	require.NoError(t, db.Model(&model.Channel{}).Count(&n).Error)
	require.Zero(t, n)
}

func TestSupplierDiscoverySavedOptions(t *testing.T) {
	ch := model.Channel{OwnerUserID: 21, Type: 1, Key: "fixture-protected", BaseURL: new("https://1.1.1.1"), HeaderOverride: new(`{"X-Custom":"verified"}`)}
	var calls []string
	db, r := ownedConfigFixture(t, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		calls = append(calls, req.Header.Get("X-Custom"))
		return probeTestReply(200, `{"data":[{"id":"ok"}]}`), nil
	}))
	markSupplierValue(&ch, supplierHeaderProof, ch.HeaderOverride)
	require.NoError(t, applySupplierBindings(&ch, nil, new("http://user:pass@1.1.1.1")))
	require.NoError(t, db.Create(&ch).Error)
	req := func(url, extra string) string {
		return ownedConfigRequest(r, "POST", "/fetch_models", 21, fmt.Sprintf(`{"channel_id":%d,"type":1,"base_url":%q,%s}`, ch.Id, url, extra)).Body.String()
	}
	require.Contains(t, req(*ch.BaseURL, `"key":"fresh-key"`), `"success":true`)
	require.Equal(t, []string{"verified"}, calls)
	require.Contains(t, req(*ch.BaseURL, `"proxy":"http://1.1.1.1:9090"`), `"success":false`)
	require.Contains(t, req("https://8.8.8.8", `"key":"fresh-key"`), `"success":false`)
	require.Len(t, calls, 1)
	require.Contains(t, req(*ch.BaseURL, `"key":"fresh-key","header_override":"","proxy":""`), `"success":true`)
	require.Equal(t, []string{"verified", ""}, calls)
	require.NoError(t, db.Model(&ch).Update("setting", `{"proxy":"https://platform.example"}`).Error)
	require.Contains(t, req(*ch.BaseURL, `"key":""`), `"success":false`)
	require.Len(t, calls, 2)
}

func TestSupplierOptionDisplay(t *testing.T) {
	ch := model.Channel{OwnerUserID: 21, Type: 1, HeaderOverride: new(`{"X-Z":"fixture-private","Api-Key":"fixture-private"}`), ParamOverride: new(`{"temperature":0.5}`)}
	markSupplierValue(&ch, supplierHeaderProof, ch.HeaderOverride)
	markSupplierValue(&ch, supplierParamProof, ch.ParamOverride)
	require.NoError(t, applySupplierBindings(&ch, nil, new("https://fixture-user:fixture-pass@1.1.1.1:8888")))
	for _, row := range []any{summarizeOwned(&ch), supplierChannelView(&ch)} {
		raw, err := common.Marshal(row)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "fixture-")
		require.Contains(t, string(raw), `"proxy_display":"https://1.1.1.1:8888"`)
		require.Contains(t, string(raw), `"header_override_names":["Api-Key","X-Z"]`)
		require.Contains(t, string(raw), `"param_override":"{\"temperature\":0.5}"`)
	}
	ch.HeaderOverride = new(`{"X-Private":"secret"}`)
	ch.ParamOverride = new(`{"stop":"platform-private"}`)
	ch.Setting = new(`{"proxy":"http://platform-private.example"}`)
	raw, err := common.Marshal(supplierChannelView(&ch))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "platform-private")
	require.NotContains(t, string(raw), "X-Private")
	require.NotContains(t, supplierChannelView(&ch), "param_override")
}
