package service

import (
	"container/list"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOwnedProxyPublicAddressesOnly(t *testing.T) {
	resolver := staticSSRFResolver{
		"proxy.example": {{IP: net.ParseIP("1.1.1.1")}},
		"mixed.example": {{IP: net.ParseIP("1.1.1.1")}, {IP: net.ParseIP("169.254.169.254")}},
	}
	ctx := WithOwnedChannelTestDNS(t.Context(), resolver)
	for _, raw := range []string{"", "http://proxy.example:8080", "https://user:secret@proxy.example", "socks5://[2606:4700:4700::1111]", "socks5h://1.1.1.1:1080"} {
		require.NoError(t, ValidateOwnedChannelProxy(ctx, raw))
	}
	for _, raw := range []string{
		"http://127.0.0.1", "https://user:secret@10.0.0.1", "socks5://[::1]", "socks5h://[::ffff:192.168.1.2]",
		"http://169.254.169.254", "https://100.100.100.200", "http://[64:ff9b::7f00:1]", "http://[2002:7f00:1::]",
		"socks5://mixed.example", "socks5h://no-answers.example", "https://[2606:4700:4700::1111%25en0]",
		"https://proxy.example?token=secret", "ftp://proxy.example", "http://proxy.example:0", "http://proxy.example/path",
	} {
		err := ValidateOwnedChannelProxy(ctx, raw)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret")
	}
}

func TestOwnedProxyRechecksBothPeersOnEachDial(t *testing.T) {
	for _, scheme := range []string{"http", "https", "socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			resolver := staticSSRFResolver{"proxy.example": {{IP: net.ParseIP("1.1.1.1")}}, "upstream.example": {{IP: net.ParseIP("8.8.8.8")}}}
			raw := scheme + "://user:secret@proxy.example:3128"
			require.NoError(t, ValidateOwnedChannelProxy(WithOwnedChannelTestDNS(t.Context(), resolver), raw))
			p, err := common.ParseProxyURLStrict(raw)
			require.NoError(t, err)
			var addresses []string
			dial, err := ownedDialerWithResolver(p, resolver, func(_ context.Context, network, address string) (net.Conn, error) {
				addresses = append(addresses, address)
				return nil, errors.New("mock stopped before network")
			})
			require.NoError(t, err)
			try := func() {
				_, err := dial(t.Context(), "tcp", "upstream.example:443")
				require.Error(t, err)
				require.NotContains(t, err.Error(), "secret")
			}
			try()
			require.Equal(t, []string{"1.1.1.1:3128"}, addresses)
			resolver["proxy.example"] = append(resolver["proxy.example"], net.IPAddr{IP: net.ParseIP("169.254.169.254")})
			try()
			require.Len(t, addresses, 1)
			resolver["proxy.example"] = []net.IPAddr{{IP: net.ParseIP("9.9.9.9")}}
			try()
			require.Equal(t, []string{"1.1.1.1:3128", "9.9.9.9:3128"}, addresses)
			resolver["upstream.example"] = []net.IPAddr{{IP: net.ParseIP("10.0.1.1")}}
			try()
			require.Len(t, addresses, 2)
		})
	}
}

func TestOwnedProxySOCKSUsesCheckedTarget(t *testing.T) {
	resolver := staticSSRFResolver{"proxy.example": {{IP: net.ParseIP("1.1.1.1")}}, "upstream.example": {{IP: net.ParseIP("8.8.8.8")}}}
	p, err := common.ParseProxyURLStrict("socks5h://proxy.example")
	require.NoError(t, err)
	c, s := net.Pipe()
	defer c.Close()
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	dial, err := ownedDialerWithResolver(p, resolver, func(_ context.Context, network, address string) (net.Conn, error) {
		require.Equal(t, "1.1.1.1:1080", address)
		return c, nil
	})
	require.NoError(t, err)
	packets := make(chan []byte, 1)
	go func() {
		defer s.Close()
		if _, err := io.ReadFull(s, make([]byte, 3)); err != nil {
			return
		}
		if _, err := s.Write([]byte{5, 0}); err != nil {
			return
		}
		packet := make([]byte, 10)
		if _, err := io.ReadFull(s, packet); err != nil {
			return
		}
		packets <- packet
		_, _ = s.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	}()
	conn, err := dial(ctx, "tcp", "upstream.example:443")
	require.NoError(t, err)
	defer conn.Close()
	require.Equal(t, []byte{5, 1, 0, 1, 8, 8, 8, 8, 1, 187}, <-packets)
}

func TestOwnedProxyHTTPSRetainsHostname(t *testing.T) {
	resolver := staticSSRFResolver{"proxy.example": {{IP: net.ParseIP("1.1.1.1")}}}
	p, err := common.ParseProxyURLStrict("https://proxy.example")
	require.NoError(t, err)
	c, s := net.Pipe()
	defer c.Close()
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	dial, err := ownedDialerWithResolver(p, resolver, func(_ context.Context, network, address string) (net.Conn, error) {
		require.Equal(t, "1.1.1.1:443", address)
		return c, nil
	})
	require.NoError(t, err)
	names := make(chan string, 1)
	go func() {
		defer s.Close()
		server := tls.Server(s, &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			names <- hello.ServerName
			return nil, errors.New("no test certificate")
		}})
		_ = server.HandshakeContext(ctx)
	}()
	_, err = dial(ctx, "tcp", "8.8.8.8:443")
	require.Error(t, err)
	require.Len(t, names, 1)
	require.Equal(t, "proxy.example", <-names)
}

func TestOwnedProxyHTTPAndWebSocketRejectPrivateHop(t *testing.T) {
	base := "https://8.8.8.8"
	for _, raw := range []string{"http://127.0.0.1:1", "https://127.0.0.1:1", "socks5://127.0.0.1:1", "socks5h://127.0.0.1:1"} {
		settings := dto.ChannelSettings{OwnedBaseURL: &base, Proxy: raw}
		client, err := GetHttpClientWithProxySettings(raw, settings)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base, nil)
		require.NoError(t, err)
		_, err = client.Do(req)
		require.ErrorContains(t, err, "public IP address")
		ws, err := OwnedChannelWebSocketDialer("wss://8.8.8.8/realtime", "", settings)
		require.NoError(t, err)
		_, err = ws.NetDialContext(t.Context(), "tcp", "8.8.8.8:443")
		require.ErrorContains(t, err, "public IP address")
	}
}

func TestOwnedClientCacheBoundsAndDiscovery(t *testing.T) {
	cache := ownedClientCache{entries: make(map[string]*list.Element)}
	client := func() *http.Client { return &http.Client{Transport: &closeCountingRoundTripper{}} }
	first, second := client(), client()
	cache.store("first", first)
	cache.store("second", second)
	for i := 2; i < maxOwnedClientPools; i++ {
		cache.store(strconv.Itoa(i), client())
	}
	require.Same(t, first, cache.get("first"))
	cache.store("extra", client())
	require.Len(t, cache.entries, maxOwnedClientPools)
	require.Nil(t, cache.get("second"))
	require.Same(t, first, cache.get("first"))
	assert.EqualValues(t, 1, second.Transport.(*closeCountingRoundTripper).closes.Load())
	assert.Zero(t, first.Transport.(*closeCountingRoundTripper).closes.Load())

	settings := dto.ChannelSettings{OwnedBaseURL: new("https://8.8.8.8"), Proxy: "http://1.1.1.1:8989"}
	defer InvalidateProxyClient(settings.Proxy)
	key := clientCacheKey(settings.Proxy, NormalizeHTTPTransportPolicy(settings))
	require.Nil(t, ownedChannelClients.get(key))
	preview, err := NewModelDiscoveryClient(settings)
	require.NoError(t, err)
	defer preview.CloseIdleConnections()
	require.Nil(t, ownedChannelClients.get(key))
	regular, err := ownedChannelHTTPClient(settings.Proxy, settings)
	require.NoError(t, err)
	require.NotNil(t, ownedChannelClients.get(key))
	require.NotSame(t, preview.Transport.(ownedOriginTransport).transport, regular.Transport.(ownedOriginTransport).transport)
	InvalidateProxyClient(settings.Proxy)
	require.Nil(t, ownedChannelClients.get(key))
}
