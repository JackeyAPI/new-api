package controller

import (
	"context"
	"net"
	"net/url"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
)

// Understand both supplier input forms, but never bind raw channel settings.
// A supplied empty proxy clears it; a missing proxy leaves the setting alone.
func parseSupplierProxy(setting, proxy *string) (*url.URL, bool, error) {
	invalid := common.NewMessage("Invalid parameters")
	if setting != nil && strings.TrimSpace(*setting) != "" {
		var fields map[string]common.RawMessage
		if common.UnmarshalJsonStr(*setting, &fields) != nil || fields == nil {
			return nil, false, invalid
		}
		if len(fields) > 0 {
			var nested *string
			if len(fields) != 1 || common.Unmarshal(fields["proxy"], &nested) != nil || nested == nil ||
				(proxy != nil && *proxy != *nested) {
				return nil, false, invalid
			}
			proxy = nested
		}
	}
	if proxy == nil || *proxy == "" {
		return nil, proxy != nil, nil
	}
	if len(*proxy) > 2048 {
		return nil, false, invalid
	}
	p, err := common.ParseProxyURLStrict(*proxy)
	if err != nil || p == nil || (p.Scheme != "http" && p.Scheme != "https" && p.Scheme != "socks5") {
		return nil, false, invalid
	}
	// Host excludes credentials. Use the same strict authority checks as the
	// owned-channel transport without doing DNS from a row-locked transaction.
	if _, err := common.OwnedChannelAuthority(&url.URL{Scheme: p.Scheme, Host: p.Host, Opaque: p.Opaque}, p.Scheme); err != nil {
		return nil, false, invalid
	}
	if ip := net.ParseIP(p.Hostname()); ip != nil && !service.IsOwnedPublicIP(ip) {
		return nil, false, invalid
	}
	return p, true, nil
}

// Validate the complete DNS answer before acquiring any transaction locks.
// As with upstream hosts, new connections must validate it again at dial time.
func validateSupplierProxy(ctx context.Context, o supplierOptions) error {
	p, _, err := parseSupplierProxy(o.Setting, o.Proxy)
	if err != nil || p == nil {
		return err
	}
	if service.ValidateOwnedChannelProxy(ctx, p.String()) != nil {
		return common.NewMessage("Invalid parameters")
	}
	return nil
}

func applySupplierBindings(ch *model.Channel, setting, proxy *string) error {
	p, supplied, err := parseSupplierProxy(setting, proxy)
	if err != nil || !supplied {
		return err
	}
	invalid := common.NewMessage("Invalid parameters")
	if ch.OwnerUserID <= 0 || common.CryptoSecret == "" {
		return invalid
	}
	stored := make(map[string]common.RawMessage)
	if ch.Setting != nil && *ch.Setting != "" {
		if common.UnmarshalJsonStr(*ch.Setting, &stored) != nil || stored == nil {
			return invalid
		}
		for field := range stored {
			if strings.EqualFold(field, "proxy") && field != "proxy" {
				return invalid
			}
		}
	}
	var oldProxy, newProxy string
	if raw, ok := stored["proxy"]; ok {
		if common.Unmarshal(raw, &oldProxy) != nil || (oldProxy != "" && !supplierProvided(ch, supplierProxyProof, &oldProxy)) {
			return invalid
		}
	}
	if p != nil {
		newProxy = p.String()
	}
	if oldProxy == newProxy {
		return nil
	}
	stored["proxy"], _ = common.Marshal(newProxy)
	encoded, err := common.Marshal(stored)
	if err != nil {
		return invalid
	}
	ch.Setting = new(string(encoded))
	markSupplierValue(ch, supplierProxyProof, &newProxy)
	return nil
}
