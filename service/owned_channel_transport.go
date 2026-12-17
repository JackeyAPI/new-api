package service

import (
	"bufio"
	"container/list"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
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

// Only canonical proxy/policy pairs are retained, never aliases from request
// input. Origins are validated by a fresh wrapper around each shared pool.
const maxOwnedClientPools = 128

type ownedClientEntry struct {
	key    string
	client *http.Client
}

type ownedClientCache struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
}

var ownedChannelClients = ownedClientCache{entries: make(map[string]*list.Element)}

func (cache *ownedClientCache) get(key string) *http.Client {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if e := cache.entries[key]; e != nil {
		cache.order.MoveToFront(e)
		return e.Value.(ownedClientEntry).client
	}
	return nil
}

func (cache *ownedClientCache) store(key string, created *http.Client) *http.Client {
	cache.mu.Lock()
	if e := cache.entries[key]; e != nil {
		cache.order.MoveToFront(e)
		client := e.Value.(ownedClientEntry).client
		cache.mu.Unlock()
		created.CloseIdleConnections()
		return client
	}
	cache.entries[key] = cache.order.PushFront(ownedClientEntry{key, created})
	var idle *http.Client
	if len(cache.entries) > maxOwnedClientPools {
		entry := cache.order.Remove(cache.order.Back()).(ownedClientEntry)
		delete(cache.entries, entry.key)
		idle = entry.client
	}
	cache.mu.Unlock()
	if idle != nil {
		idle.CloseIdleConnections()
	}
	return created
}

func (cache *ownedClientCache) removeProxy(proxy string) []*http.Client {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	var removed []*http.Client
	for key, e := range cache.entries {
		if strings.HasPrefix(key, proxy+"\x00") {
			removed = append(removed, cache.order.Remove(e).(ownedClientEntry).client)
			delete(cache.entries, key)
		}
	}
	return removed
}

func (cache *ownedClientCache) reset() []*http.Client {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	removed := make([]*http.Client, 0, len(cache.entries))
	for _, e := range cache.entries {
		removed = append(removed, e.Value.(ownedClientEntry).client)
	}
	clear(cache.entries)
	cache.order.Init()
	return removed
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
		if address.Zone != "" || !IsOwnedPublicIP(address.IP) {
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
	return validateOwnedPublicHost(ctx, host)
}

// IsOwnedPublicIP applies the same restrictions to both hops of a supplier
// connection, independent of the platform's configurable fetch policy.
func IsOwnedPublicIP(ip net.IP) bool {
	return ip.IsGlobalUnicast() && ownedPublicNetwork.IsIPAccessAllowed(ip)
}

// ValidateOwnedChannelProxy checks a new proxy configuration. Do not include
// the original URL in errors since it may contain credentials.
func ValidateOwnedChannelProxy(ctx context.Context, raw string) error {
	p, err := common.ParseProxyURLStrict(raw)
	if err != nil || p == nil {
		return err
	}
	if err = validateOwnedProxyAuthority(p); err != nil {
		return err
	}
	return validateOwnedPublicHost(ctx, p.Hostname())
}

func validateOwnedProxyAuthority(p *url.URL) error {
	// The shared URL parser validates scheme and port. Also reject zones,
	// opaque URLs and malformed authorities before resolving a hostname.
	_, err := common.OwnedChannelAuthority(&url.URL{Scheme: p.Scheme, Host: p.Host, Opaque: p.Opaque}, p.Scheme)
	return err
}

func validateOwnedPublicHost(ctx context.Context, host string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var resolver ssrfResolver = net.DefaultResolver
	if testing.Testing() {
		if lookup, ok := ctx.Value(ownedChannelTestDNSKey{}).(ssrfResolver); ok {
			resolver = lookup
		}
	}
	_, err := ownedTargets(ctx, resolver, host)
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

// x/net/proxy takes a Dialer and uses DialContext when available. Never
// default to its direct dialer, which would resolve proxy hosts a second time.
func (d ownedDialFunc) Dial(network, address string) (net.Conn, error) {
	return d(context.Background(), network, address)
}

func (d ownedDialFunc) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d(ctx, network, address)
}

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

func ownedDialerForProxy(proxyURL *url.URL) (ownedDialFunc, error) {
	forward := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return ownedDialerWithResolver(proxyURL, net.DefaultResolver, forward.DialContext)
}

// Validate and pin the proxy TCP peer independently of the tunnel target.
// Even SOCKS5H receives a checked numeric destination. Each TLS handshake
// continues to authenticate its original hostname.
func ownedDialerWithResolver(proxyURL *url.URL, resolver ssrfResolver, rawDial ownedDialFunc) (ownedDialFunc, error) {
	if proxyURL == nil {
		return ownedPublicDialer(resolver, rawDial), nil
	}
	if err := validateOwnedProxyAuthority(proxyURL); err != nil {
		return nil, err
	}
	forward := ownedPublicDialer(resolver, rawDial)
	var dial ownedDialFunc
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
		dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			timeout, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			return contextDialer.DialContext(timeout, network, address)
		}
	case "http", "https":
		dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			return ownedProxyTunnel(ctx, forward, proxyURL, address)
		}
	default:
		return nil, errors.New("unsupported owned channel proxy scheme")
	}
	return ownedPublicDialer(resolver, dial), nil
}

func ownedProxyTunnel(ctx context.Context, forward ownedDialFunc, p *url.URL, target string) (net.Conn, error) {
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
	conn, err := forward(timeout, "tcp", address)
	if err != nil {
		return nil, err
	}
	if p.Scheme == "https" {
		secure := tls.Client(conn, &tls.Config{ServerName: p.Hostname()})
		if err := secure.HandshakeContext(timeout); err != nil {
			_ = conn.Close()
			return nil, err
		}
		conn = secure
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

func (t ownedOriginTransport) CloseIdleConnections() {
	if closer, ok := t.transport.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// NewModelDiscoveryClient is private to one preview (including all pages).
// The caller closes idle connections after consuming the last response.
func NewModelDiscoveryClient(settings dto.ChannelSettings) (*http.Client, error) {
	if settings.OwnedBaseURL != nil {
		return buildOwnedChannelClient(settings.Proxy, settings, false)
	}
	proxyURL, _, err := common.ParseProxyURLRuntime(settings.Proxy)
	if err != nil {
		return nil, err
	}
	client, err := newHTTPClientFromPolicy(NormalizeHTTPTransportPolicy(settings), proxyURL, nil)
	if err != nil {
		return nil, err
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client, nil
}

func ownedChannelHTTPClient(rawProxy string, settings dto.ChannelSettings) (*http.Client, error) {
	return buildOwnedChannelClient(rawProxy, settings, true)
}

func buildOwnedChannelClient(rawProxy string, settings dto.ChannelSettings, cached bool) (*http.Client, error) {
	authority, err := OwnedChannelOrigin(*settings.OwnedBaseURL)
	if err != nil {
		return nil, err
	}
	policy := NormalizeHTTPTransportPolicy(settings)
	policy.TLSInsecureSkipVerify = false
	var pool *http.Client
	var p *url.URL
	key := clientCacheKey(rawProxy, policy)
	if cached {
		pool = ownedChannelClients.get(key)
	}
	if pool == nil {
		p, _, err = common.ParseProxyURLRuntime(rawProxy)
		if err != nil {
			return nil, err
		}
		if cached {
			canonical := ""
			if p != nil {
				canonical = p.String()
			}
			if canonical != rawProxy {
				key = clientCacheKey(canonical, policy)
				pool = ownedChannelClients.get(key)
			}
		}
	}
	if pool == nil {
		dial, err := ownedDialerForProxy(p)
		if err != nil {
			return nil, err
		}
		pool = newHTTPClientFromTransportFactory(policy, func() *http.Transport {
			tr := newRelayHTTPTransport()
			tr.Proxy = nil
			tr.DialContext = dial
			tr.DialTLSContext = nil
			tr.DialTLS = nil
			tr.TLSClientConfig = &tls.Config{}
			return tr
		})
		if cached {
			pool = ownedChannelClients.store(key, pool)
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
