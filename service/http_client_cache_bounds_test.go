package service

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestR16BoundedProxyClientCache(t *testing.T) {
	c := proxyHTTPClientCache{clients: map[string]*http.Client{}, aliases: map[string]string{}}
	p := defaultHTTPTransportPolicy()
	for i := range maxProxyClients {
		c.store(clientCacheKey(strconv.Itoa(i), p), new(http.Client))
	}
	first, ok := c.get("0", p)
	require.True(t, ok)
	c.store(clientCacheKey("new", p), new(http.Client))
	fresh, ok := c.get("0", p)
	require.True(t, ok)
	require.Same(t, first, fresh)
	_, ok = c.get("1", p)
	require.False(t, ok)
	require.Len(t, c.clients, maxProxyClients)
	require.Len(t, c.used, maxProxyClients)
}
