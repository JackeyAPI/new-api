package service

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gorilla/websocket"
	"golang.org/x/net/proxy"
)

// OwnedChannelInventoryLimit bounds model discovery and balance metadata, which
// are loaded as a whole even when the upstream omits a content length.
const OwnedChannelInventoryLimit int64 = 4 << 20

var ownedChannelClients = proxyHTTPClientCache{
	clients: make(map[string]*http.Client), aliases: make(map[string]string),
}

var ownedPublicNetwork = common.SSRFProtection{
	ApplyIPFilterForDomain: true,
	// Reject transition addresses with a second, embedded network destination.
	IpList: []string{"2002::/16", "64:ff9b:1::/48", "fec0::/10"},
}

// OwnedChannelOrigin is shared with task snapshots and the channel editor.
func OwnedChannelOrigin(rawURL string) (string, error) {
	return common.OwnedChannelOrigin(rawURL)
}

func ownedTargets(ctx context.Context, resolver ssrfResolver, host string) ([]net.IPAddr, error) {
	addresses := []net.IPAddr{{IP: net.ParseIP(host)}}
	if addresses[0].IP == nil {
		resolved, err := resolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, errors.New("could not resolve owned channel upstream")
		}
		addresses = resolved
	}
	if len(addresses) == 0 {
		return nil, errors.New("owned channel upstream has no addresses")
	}
	for _, address := range addresses {
		if address.Zone != "" || !address.IP.IsGlobalUnicast() || !ownedPublicNetwork.IsIPAccessAllowed(address.IP) {
			return nil, errors.New("owned channel upstream requires a public IP address")
		}
	}
	return addresses, nil
}

// ValidateOwnedChannelBaseURL checks the complete DNS answer at save time.
// Every new TCP connection resolves and validates again before dialing a literal.
func ValidateOwnedChannelBaseURL(ctx context.Context, rawURL string) error {
	authority, err := OwnedChannelOrigin(rawURL)
	if err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(authority)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var resolver ssrfResolver = net.DefaultResolver
	if testing.Testing() {
		if lookup, ok := ctx.Value(ownedChannelTestDNSKey{}).(ssrfResolver); ok {
			resolver = lookup
		}
	}
	_, err = ownedTargets(ctx, resolver, host)
	return err
}

type ownedChannelTestDNSKey struct{}

// WithOwnedChannelTestDNS makes provider fixtures deterministic. Validation of
// the resolved addresses still runs. Production always uses its system DNS.
func WithOwnedChannelTestDNS(ctx context.Context, resolver ssrfResolver) context.Context {
	if testing.Testing() {
		return context.WithValue(ctx, ownedChannelTestDNSKey{}, resolver)
	}
	return ctx
}

type ownedDialFunc func(context.Context, string, string) (net.Conn, error)

func ownedPublicDialer(resolver ssrfResolver, dial ownedDialFunc) ownedDialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		targets, err := ownedTargets(ctx, resolver, host)
		if err != nil {
			return nil, err
		}
		lastErr := errors.New("no usable owned channel upstream address")
		for _, target := range targets {
			if !networkAllowsIP(network, target.IP) {
				continue
			}
			conn, err := dial(ctx, network, net.JoinHostPort(target.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}
}

// Direct and explicit platform proxy connections both receive only a checked
// numeric destination. TLS still verifies the original upstream hostname.
func ownedDialerForProxy(proxyURL *url.URL) (ownedDialFunc, error) {
	forward := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	dial := forward.DialContext
	if proxyURL != nil {
		switch proxyURL.Scheme {
		case "socks5", "socks5h":
			d, err := proxy.FromURL(proxyURL, forward)
			if err != nil {
				return nil, errors.New("invalid owned channel SOCKS proxy")
			}
			contextDialer, ok := d.(proxy.ContextDialer)
			if !ok {
				return nil, errors.New("owned channel proxy does not support cancellation")
			}
			dial = contextDialer.DialContext
		case "http", "https":
			dial = func(ctx context.Context, network, address string) (net.Conn, error) {
				return ownedProxyTunnel(ctx, forward, proxyURL, address)
			}
		default:
			return nil, errors.New("unsupported owned channel proxy scheme")
		}
	}
	return ownedPublicDialer(net.DefaultResolver, dial), nil
}

func ownedProxyTunnel(ctx context.Context, forward *net.Dialer, p *url.URL, target string) (net.Conn, error) {
	timeout, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	port := p.Port()
	if port == "" {
		port = "80"
		if p.Scheme == "https" {
			port = "443"
		}
	}
	address := net.JoinHostPort(p.Hostname(), port)
	var conn net.Conn
	var err error
	if p.Scheme == "https" {
		dialer := tls.Dialer{NetDialer: forward, Config: &tls.Config{ServerName: p.Hostname()}}
		conn, err = dialer.DialContext(timeout, "tcp", address)
	} else {
		conn, err = forward.DialContext(timeout, "tcp", address)
	}
	if err != nil {
		return nil, err
	}
	// Honor cancellation during CONNECT, and clear deadlines on the returned tunnel.
	stop := context.AfterFunc(timeout, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := timeout.Deadline()
	_ = conn.SetDeadline(deadline)
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: make(http.Header)}
	if p.User != nil {
		password, _ := p.User.Password()
		value := base64.StdEncoding.EncodeToString([]byte(p.User.Username() + ":" + password))
		req.Header.Set("Proxy-Authorization", "Basic "+value)
	}
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	response, err := http.ReadResponse(bufio.NewReader(io.LimitReader(conn, 64<<10)), req)
	if err != nil || response.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, errors.New("owned channel proxy tunnel failed")
	}
	if !stop() {
		_ = conn.Close()
		return nil, timeout.Err()
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

type ownedOriginTransport struct {
	authority string
	transport http.RoundTripper
}

func (t ownedOriginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	target, err := common.OwnedChannelAuthority(req.URL, "https")
	if err != nil || target != t.authority || !ownedHostMatches(req.Host, t.authority) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errors.New("request does not match owned channel HTTPS origin")
	}
	return t.transport.RoundTrip(req)
}

func ownedHostMatches(host, authority string) bool {
	if host == "" {
		return true
	}
	target, err := common.OwnedChannelAuthority(&url.URL{Scheme: "https", Host: host}, "https")
	return err == nil && target == authority
}

func ownedChannelHTTPClient(rawProxy string, settings dto.ChannelSettings) (*http.Client, error) {
	authority, err := OwnedChannelOrigin(*settings.OwnedBaseURL)
	if err != nil {
		return nil, err
	}
	policy := NormalizeHTTPTransportPolicy(settings)
	policy.TLSInsecureSkipVerify = false
	pool, ok := ownedChannelClients.get(rawProxy, policy)
	if !ok {
		p, _, err := common.ParseProxyURLRuntime(rawProxy)
		if err != nil {
			return nil, err
		}
		var config *proxyURLConfig
		if p != nil {
			config = newProxyURLConfig(p)
		}
		dial, err := ownedDialerForProxy(p)
		if err != nil {
			return nil, err
		}
		pool, err = ownedChannelClients.getOrCreate(rawProxy, config, policy, func() (*http.Client, error) {
			return newHTTPClientFromTransportFactory(policy, func() *http.Transport {
				tr := newRelayHTTPTransport()
				tr.Proxy = nil
				tr.DialContext = dial
				tr.DialTLSContext = nil
				tr.DialTLS = nil
				tr.TLSClientConfig = &tls.Config{}
				return tr
			}), nil
		})
		if err != nil {
			return nil, err
		}
	}
	client := *pool
	client.Transport = ownedOriginTransport{authority, pool.Transport}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client, nil
}

func OwnedChannelWebSocketDialer(rawURL, host string, settings dto.ChannelSettings) (*websocket.Dialer, error) {
	base, err := OwnedChannelOrigin(*settings.OwnedBaseURL)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("invalid owned channel websocket URL")
	}
	target, err := common.OwnedChannelAuthority(u, "wss")
	if err != nil || target != base || !ownedHostMatches(host, base) {
		return nil, errors.New("websocket does not match owned channel WSS origin")
	}
	p, _, err := common.ParseProxyURLRuntime(settings.Proxy)
	if err != nil {
		return nil, err
	}
	dial, err := ownedDialerForProxy(p)
	if err != nil {
		return nil, err
	}
	return &websocket.Dialer{NetDialContext: dial, HandshakeTimeout: 45 * time.Second}, nil
}
