package controller

import (
	"context"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPublicDiscoveryBoundary(t *testing.T) {
	const good = `{"authorization_endpoint":"https://8.8.8.8/start","token_endpoint":"https://8.8.4.4/finish","private":"do-not-return"}`
	for _, tc := range []struct {
		status int
		data   string
		ok     bool
	}{
		{200, good, true}, {302, good, false}, {200, strings.Replace(good, "8.8.8.8", "127.0.0.1", 1), false},
		{200, good + strings.Repeat(" ", 1<<20), false}, {200, "{}", false}, {200, good + "{}", false},
	} {
		resp := &http.Response{StatusCode: tc.status, ContentLength: -1, Body: io.NopCloser(strings.NewReader(tc.data))}
		result, ok := readPublicDiscovery(context.Background(), resp)
		require.Equal(t, tc.ok, ok)
		require.NotContains(t, result, "private")
	}
}
