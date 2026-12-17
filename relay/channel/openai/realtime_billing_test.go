package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	hosttypes "github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

type realtimeReservation struct{ held int }

func (s *realtimeReservation) Settle(int) error                { return nil }
func (s *realtimeReservation) Refund(*gin.Context)             {}
func (s *realtimeReservation) NeedsRefund() bool               { return false }
func (s *realtimeReservation) GetPreConsumedQuota() int        { return s.held }
func (s *realtimeReservation) Reserve(n int) error             { s.held = max(s.held, n); return nil }
func (s *realtimeReservation) ReserveBeforeSubmit(n int) error { return s.Reserve(n) }

func realtimeSocketPair(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var up websocket.Upgrader
		inner, err := up.Upgrade(w, r, nil)
		if err == nil {
			accepted <- inner
		}
	}))
	t.Cleanup(srv.Close)
	peer, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	require.NoError(t, err)
	inner := <-accepted
	t.Cleanup(func() { inner.Close(); peer.Close() })
	require.NoError(t, peer.SetReadDeadline(time.Now().Add(5*time.Second)))
	return inner, peer
}

func TestRealtimeDrainAndBilling(t *testing.T) {
	client, down := realtimeSocketPair(t)
	target, up := realtimeSocketPair(t)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.Request = httptest.NewRequestWithContext(ctx, "GET", "/v1/realtime", nil)
	reservation := &realtimeReservation{}
	info := &relaycommon.RelayInfo{ClientWs: client, TargetWs: target, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "mapped"}, Billing: reservation, OriginModelName: "demo", PriceData: hosttypes.PriceData{ModelRatio: 2, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}}}
	finished := make(chan *dto.RealtimeUsage, 1)
	go func() { _, u := OpenaiRealtimeHandler(c, info); finished <- u }()
	// Malformed response.done must not throw or stop the socket.
	require.NoError(t, up.WriteMessage(1, []byte(`{"type":"response.done"}`)))
	_, _, err := down.ReadMessage()
	require.NoError(t, err)
	const rounds = 20
	sent := make(chan error, 1)
	go func() {
		for range rounds {
			if err := down.WriteMessage(1, []byte(`{"type":"session.update","session":{"tools":[]}}`)); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	for range rounds {
		require.NoError(t, up.WriteMessage(1, []byte(`{"type":"response.done","response":{"usage":{"total_tokens":7,"input_tokens":7,"input_token_details":{"text_tokens":7}}}}`)))
		_, _, err := down.ReadMessage()
		require.NoError(t, err)
	}
	require.NoError(t, <-sent)
	for range rounds {
		_, _, err := up.ReadMessage()
		require.NoError(t, err)
	}
	cancel()
	select {
	case usage := <-finished:
		require.Equal(t, rounds*7, usage.TotalTokens)
		require.Equal(t, rounds*14, reservation.held)
	case <-time.After(3 * time.Second):
		t.Fatal("reader blocked after cancellation")
	}
	for _, peer := range []*websocket.Conn{down, up} {
		_, _, err := peer.ReadMessage()
		require.Error(t, err)
		require.NotErrorIs(t, err, context.DeadlineExceeded)
	}
}
