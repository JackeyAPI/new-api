package controller

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/stretchr/testify/require"
)

type supplierProxyDNS struct {
	hosts []string
	ips   []net.IPAddr
}

func (d *supplierProxyDNS) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	d.hosts = append(d.hosts, host)
	return d.ips, nil
}

func TestSupplierProxyPublicDNS(t *testing.T) {
	d := &supplierProxyDNS{ips: []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}}
	ctx := service.WithOwnedChannelTestDNS(t.Context(), d)
	const nested = `{"proxy":"https://user:secret-input@proxy.example:8443"}`
	require.NoError(t, validateSupplierProxy(ctx, supplierOptions{Setting: new(nested)}))
	require.Equal(t, []string{"proxy.example"}, d.hosts)
	for _, raw := range []string{"http://1.1.1.1:8080", "https://[2606:4700:4700::1111]", "socks5://1.1.1.1", ""} {
		require.NoError(t, validateSupplierProxy(ctx, supplierOptions{Proxy: &raw}))
	}
	require.Len(t, d.hosts, 1)
	d.ips = append(d.ips, net.IPAddr{IP: net.ParseIP("10.0.0.8")})
	err := validateSupplierProxy(ctx, supplierOptions{Setting: new(nested)})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "secret-input")
	require.Len(t, d.hosts, 2)
	d.ips = nil
	require.Error(t, validateSupplierProxy(ctx, supplierOptions{Proxy: new("socks5://proxy.example")}))
}

func TestSupplierProxyRejectedInput(t *testing.T) {
	ch := &model.Channel{OwnerUserID: 51}
	for _, raw := range []string{
		"http://127.0.0.1", "http://169.254.169.254", "http://[::ffff:10.0.0.1]", "socks5://192.168.2.2:3128",
		"https://[::1]", "https://[fe80::1%25eth0]", "https://[fc00::1]", "https://[2002:7f00:1::]",
		"https://1.1.1.1:0", "ftp://1.1.1.1", "https://1.1.1.1/path", "http://1.1.1.1?ignored=true",
	} {
		require.Error(t, applySupplierBindings(ch, nil, &raw), raw)
	}
	for _, raw := range []string{
		`not-json`, `null`, `{"proxy":null}`, `{"request_plugins":["rp-1"]}`,
		`{"proxy":"","task_plugin_key":"plugin"}`, `{"task_extend_plugin_keys":["other"]}`, `{"tls_insecure_skip_verify":true}`,
	} {
		require.Error(t, applySupplierBindings(ch, &raw, nil), raw)
	}
	require.Error(t, applySupplierBindings(ch, new(`{"proxy":"https://1.1.1.1"}`), new("")))
	require.Nil(t, ch.Setting)
	require.Empty(t, ch.OtherInfo)
}

func TestSupplierBindings(t *testing.T) {
	const platform = `{"request_plugins":["platform"],"system_prompt":"platform-only","future_data":{"a":1}}`
	ch := &model.Channel{OwnerUserID: 51, Setting: new(platform)}
	require.NoError(t, applySupplierBindings(ch, new(`{"proxy":"https://proxy.example:8443"}`), nil))
	require.JSONEq(t, `{"proxy":"https://proxy.example:8443","request_plugins":["platform"],"system_prompt":"platform-only","future_data":{"a":1}}`, *ch.Setting)
	require.True(t, supplierProvided(ch, supplierProxyProof, new("https://proxy.example:8443")))

	require.NoError(t, applySupplierBindings(ch, nil, new("socks5://1.1.1.1")))
	require.True(t, supplierProvided(ch, supplierProxyProof, new("socks5://1.1.1.1:1080")))
	before := *ch.Setting
	require.NoError(t, applySupplierBindings(ch, new("{}"), nil))
	require.Equal(t, before, *ch.Setting)
	ch.OwnerUserID++
	require.Error(t, applySupplierBindings(ch, nil, new("")))
	ch.OwnerUserID--
	require.NoError(t, applySupplierBindings(ch, nil, new("")))
	require.JSONEq(t, `{"proxy":"","request_plugins":["platform"],"system_prompt":"platform-only","future_data":{"a":1}}`, *ch.Setting)
	require.NotContains(t, ch.GetOtherInfo(), supplierProxyProof)
}

func TestSupplierBindingsCannotReplacePlatformAssignments(t *testing.T) {
	const locked = `{"proxy":"https://platform-only.example","request_plugins":["platform-only"]}`
	ch := &model.Channel{OwnerUserID: 51, Setting: new(locked)}
	markSupplierValue(ch, supplierProxyProof, new("https://former.example"))
	require.NoError(t, applySupplierBindings(ch, new("{}"), nil))
	for _, raw := range []string{`{"proxy":""}`, `{"proxy":"https://proxy.example"}`, `{"request_plugins":[]}`} {
		err := applySupplierBindings(ch, &raw, nil)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "platform-only")
		require.Equal(t, locked, *ch.Setting)
	}
}

func TestSupplierProxyWriteIsolation(t *testing.T) {
	db := supplierWriteDB(t)
	d := &supplierProxyDNS{ips: []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}}
	ctx := service.WithOwnedChannelTestDNS(t.Context(), d)
	const input = `{"mode":"single","channel":{"type":1,"name":"example","base_url":"https://1.1.1.1","key":"secret-channel","models":"gpt-5.2","proxy":"https://user:secret-proxy@proxy.example:8443"}}`
	result := supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPost, input), true)
	require.Len(t, result.Data.IDs, 1)
	id := result.Data.IDs[0]
	require.Equal(t, []string{"proxy.example"}, d.hosts)
	var ch model.Channel
	require.NoError(t, db.First(&ch, id).Error)
	require.True(t, supplierProvided(&ch, supplierProxyProof, new("https://user:secret-proxy@proxy.example:8443")))
	raw, err := common.Marshal(supplierChannelView(&ch))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "secret-")
	update := fmt.Sprintf(`{"id":%d,"setting":"{\"proxy\":\"http://proxy.example:3128\"}"}`, id)
	d.ips = []net.IPAddr{{IP: net.ParseIP("10.0.0.8")}}
	supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPut, update), false)
	d.ips = []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}
	supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPut, update), true)
	require.NoError(t, db.First(&ch, id).Error)
	require.Equal(t, "http://proxy.example:3128", supplierProxy(&ch))
	require.True(t, supplierProvided(&ch, supplierProxyProof, new("http://proxy.example:3128")))
	require.NoError(t, db.Model(&ch).Update("setting", `{"proxy":"https://platform.example"}`).Error)
	supplierWriteResult(t, supplierRequest(ctx, 1720, http.MethodPut, fmt.Sprintf(`{"id":%d,"proxy":""}`, id)), false)
	require.NoError(t, db.First(&ch, id).Error)
	require.Equal(t, "https://platform.example", supplierProxy(&ch))
	var audits []model.AuditLog
	require.NoError(t, db.Find(&audits).Error)
	raw, err = common.Marshal(audits)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "secret-proxy")
}

type supplierRevocationDNS struct{ revoke func() }

func (d supplierRevocationDNS) LookupIPAddr(_ context.Context, _ string) ([]net.IPAddr, error) {
	d.revoke()
	return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
}

func TestSupplierPATRevokedDuringValidation(t *testing.T) {
	db := supplierWriteDB(t)
	tok := model.UserAccessToken{UserId: 1720, Name: "fixture", TokenHash: model.AccessTokenFingerprint("nap_validation_fixture"), ExpiresAt: common.GetTimestamp() + 3600}
	require.NoError(t, tok.SetScopes([]string{model.SupplierWriteScope}))
	require.NoError(t, db.Create(&tok).Error)
	actor := service.AuthIdentity{UserID: 1720, UserAuthVersion: 1, SessionID: model.AccessTokenSessionID(tok.Id), SessionVersion: model.AccessTokenSessionVersion}
	create := func(ctx context.Context) string {
		const body = `{"name":"upstream","base_url":"https://upstream.example","keys":"fixture","models":"alpha"}`
		return supplierSessionCall(ctx, actor, common.RoleChannelAdminUser, CreateOwnedChannel, http.MethodPost, 0, body, "").Body.String()
	}
	resolver := supplierRevocationDNS{revoke: func() {}}
	require.Contains(t, create(service.WithOwnedChannelTestDNS(t.Context(), resolver)), `"success":true`)
	revoked := false
	resolver.revoke = func() {
		if !revoked {
			require.NoError(t, db.Delete(&tok).Error)
			revoked = true
		}
	}
	require.Contains(t, create(service.WithOwnedChannelTestDNS(t.Context(), resolver)), `"success":false`)
	require.True(t, revoked)
	var count int64
	require.NoError(t, db.Model(&model.Channel{}).Where("owner_user_id = ?", actor.UserID).Count(&count).Error)
	require.EqualValues(t, 1, count)
}
