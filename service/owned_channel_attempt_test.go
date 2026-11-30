package service

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

func TestOwnedRelayAttemptRecordsUpstreamOnce(t *testing.T) {
	ctx := t.Context()
	at := time.Now().Unix()
	id := int(time.Now().UnixNano()&0x3fffffff) + 1000000
	info := &relaycommon.RelayInfo{OwnedAttemptChannelID: id}
	RecordOwnedRelayAttempt(ctx, info, nil)
	RecordOwnedRelayAttempt(ctx, info, nil)
	info.OwnedAttemptChannelID = id
	RecordOwnedRelayAttempt(ctx, info, types.NewOpenAIError(errors.New("denied"), types.ErrorCodeBadResponse, 401))
	info.OwnedAttemptChannelID = id
	info.StreamStatus = relaycommon.NewStreamStatus()
	info.StreamStatus.MarkFailed("invalid_api_key", "authentication_error", 401)
	RecordOwnedRelayAttempt(ctx, info, nil)
	info.OwnedAttemptChannelID = id
	info.PerformanceBusinessRejection = true
	RecordOwnedRelayAttempt(ctx, info, nil)
	info.OwnedAttemptChannelID = id
	info.PerformanceBusinessRejection = false
	info.IsChannelTest = true
	RecordOwnedRelayAttempt(ctx, info, nil)
	counts, err := ownedAttempts.window(id, at)
	require.NoError(t, err)
	assert.EqualValues(t, 1, counts.AfterOK)
	assert.EqualValues(t, 2, counts.AfterError)
}

func TestOwnedAttemptWindowAcrossGateways(t *testing.T) {
	addr := os.Getenv("TEST_OWNED_PROBE_VALKEY_ADDR")
	if addr == "" {
		s := miniredis.RunT(t)
		addr = s.Addr()
	}
	client := func() *redis.Client {
		db := redis.NewClient(&redis.Options{Addr: addr, DB: 14})
		t.Cleanup(func() { db.Close() })
		return db
	}
	a, b, web := client(), client(), client()
	ctx := t.Context()
	at := time.Now().Unix()
	// A new ID and short TTL isolate this disposable test from other tests.
	id := int(time.Now().UnixNano()&0x3fffffff) + 1000000
	var keys []string
	for m := (at - 300) / 60; m <= (at+300)/60; m++ {
		keys = append(keys, ownedAttemptKey(id, m))
	}
	t.Cleanup(func() { web.Del(context.Background(), keys...) })
	var nodeA, nodeB ownedAttemptHistory
	nodeA.record(at-301, id, false)
	nodeA.record(at-300, id, true)
	nodeA.record(at-1, id, false)
	nodeB.record(at-1, id, true)
	for range 14 {
		nodeA.record(at, id, true)
	}
	for range 6 {
		nodeB.record(at+299, id, false)
	}
	nodeB.record(at+300, id, false)
	for repeat := 0; repeat < 2; repeat++ { // simulate a lost pipeline acknowledgement and retry
		var wait errgroup.Group
		wait.Go(func() error { return nodeA.flush(ctx, a, "gateway-A", at-301, at+300) })
		wait.Go(func() error { return nodeB.flush(ctx, b, "gateway-B", at-301, at+300) })
		require.NoError(t, wait.Wait())
	}
	n, err := readSharedOwnedAttemptWindow(ctx, web, id, at)
	require.NoError(t, err)
	assert.Equal(t, model.OwnedWindowCounts{BeforeOK: 2, BeforeError: 1, AfterOK: 14, AfterError: 6}, n)
	assert.True(t, ownedErrorsIncreased(n))
	t.Logf("independent gateway clients A and B, third Web client reads before(ok=%d, error=%d), after(ok=%d, error=%d); duplicate flush counted once", n.BeforeOK, n.BeforeError, n.AfterOK, n.AfterError)
	assert.Greater(t, web.TTL(ctx, ownedAttemptKey(id, at/60)).Val(), time.Duration(0))
}
