package service

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

// PublicHTTPSClient applies the platform policy as well as non-optional checks
// on the address actually dialed (including both hops when using a proxy).
// It does not inherit a relay's custom headers, cookies, or TLS exceptions.
func PublicHTTPSClient(ctx context.Context, raw, proxy string) (*http.Client, error) {
	u, err := url.Parse(raw)
	if err != nil || strings.Contains(raw, "#") {
		return nil, errors.New("invalid public URL")
	}
	if _, err = common.OwnedChannelAuthority(u, "https"); err != nil {
		return nil, err
	}
	origin := "https://" + u.Host
	if err = ValidateOwnedChannelBaseURL(ctx, origin); err != nil {
		return nil, err
	}
	if err = ValidateSSRFProtectedFetchURL(raw); err != nil {
		return nil, err
	}
	client, err := NewModelDiscoveryClient(dto.ChannelSettings{OwnedBaseURL: &origin, Proxy: proxy})
	if err != nil {
		return nil, err
	}
	client.Timeout = 20 * time.Second
	return client, nil
}
