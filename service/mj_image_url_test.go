package service

import (
	"context"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func TestMJReadCapability(t *testing.T) {
	row := &model.Midjourney{Id: 3, UserId: 42, MjId: "job", ImageUrl: "https://example.org/sample.png"}
	u, err := url.Parse(MidjourneyImageURL(row))
	require.NoError(t, err)
	expires, err := strconv.ParseInt(u.Query().Get("expires"), 10, 64)
	require.NoError(t, err)
	sig := u.Query().Get("sig")
	require.True(t, ValidMidjourneyImage(row, "job", expires, sig))
	require.False(t, ValidMidjourneyImage(row, "other", expires, sig))
	past := time.Now().Unix() - 1
	require.False(t, ValidMidjourneyImage(row, "job", past, mjImageSignature(row, past)))
	row.UserId++
	require.False(t, ValidMidjourneyImage(row, "job", expires, sig))
	row.UserId--
	row.ImageUrl += "?changed"
	require.False(t, ValidMidjourneyImage(row, "job", expires, sig))
}
func TestPublicFetchPolicy(t *testing.T) {
	for _, raw := range []string{"http://example.com", "https://a:b@example.org", "https://127.0.0.1/a", "https://[::1]/", "https://169.254.169.254/", "https://10.2.3.4/"} {
		_, err := PublicHTTPSClient(context.Background(), raw, "")
		require.Error(t, err)
	}
	client, err := PublicHTTPSClient(context.Background(), "https://8.8.8.8/test?x=y", "")
	require.NoError(t, err)
	defer client.CloseIdleConnections()
	require.ErrorIs(t, client.CheckRedirect(nil, nil), http.ErrUseLastResponse)
}
