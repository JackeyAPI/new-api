package service

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/require"
)

func TestRouteCountersCoverageAndBuckets(t *testing.T) {
	ctx := context.Background()
	redisServer := miniredis.RunT(t)
	r := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	defer r.Close()
	const end int64 = 1800000000
	a, b := newRouteCounter(end-360), newRouteCounter(end-360)
	for i, outcome := range []string{"success", "limited", "key", "failed", "excluded", "deployment", "unknown", "success"} {
		source := "weighted"
		if i == 2 {
			source = "affinity"
		}
		if i == 7 {
			source = "unknown"
		}
		a.record(&routeSample{Channel: 37, Group: shadowGroup, Model: shadowModel, End: end*1000 - 1, Source: source, Outcome: outcome, Last: true, SameRetry: i == 1})
	}
	b.record(&routeSample{Channel: 37, Group: shadowGroup, Model: shadowModel, End: end*1000 - 1, Source: "pinned", Outcome: "success"})
	a.record(&routeSample{Channel: 88, Group: shadowGroup, Model: shadowModel, End: end * 1000, Source: "weighted", Outcome: "success"})
	a.record(&routeSample{Channel: 20, Group: "SIM", Model: shadowModel, End: end*1000 - 1, Source: "weighted", Outcome: "success"})
	require.NoError(t, a.publish(ctx, r, end+10))
	require.False(t, readRouteCounts(ctx, r, end, 2)[4].Complete)
	require.NoError(t, a.publish(ctx, r, end+15))
	require.NoError(t, b.publish(ctx, r, end+15))
	rows := readRouteCounts(ctx, r, end, 2)
	require.Len(t, rows, 5)
	for i, row := range rows {
		require.Equal(t, end-int64(4-i)*60, row.End)
		require.True(t, row.Complete)
		if i < 4 {
			require.Empty(t, row.Channels)
		}
	}
	require.Equal(t, []routeCounts{{ID: 37, Requests: 6, Failed: 4, Limited: 1, Hard: 2, Weighted: 4, WeightedFailed: 3, WeightedLimited: 1, SameRetry: 1, Unknown: 2, Excluded: 1, Client: 5, ClientFailed: 4}}, rows[4].Channels)
	// A restarting worker cannot certify a complete minute, even at the expected fleet size.
	c := newRouteCounter(end - 4)
	require.NoError(t, c.publish(ctx, r, end+18))
	require.False(t, readRouteCounts(ctx, r, end, 2)[4].Complete)
	require.False(t, readRouteCounts(ctx, r, end, 3)[4].Complete)
	redisServer.FastForward(30 * time.Minute)
	require.Empty(t, redisServer.Keys())
	require.False(t, readRouteCounts(ctx, r, end, 2)[4].Complete)
	require.False(t, readRouteCounts(ctx, nil, end, 0)[4].Complete)
}

func BenchmarkRouteCounterRecord(b *testing.B) {
	c := newRouteCounter(1800000000)
	row := &routeSample{Channel: 1, Group: shadowGroup, Model: shadowModel, End: 1800000000001, Source: "weighted", Outcome: "success"}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			c.record(row)
		}
	})
}

func TestRouteCountsInvalidPayload(t *testing.T) {
	s := miniredis.RunT(t)
	r := redis.NewClient(&redis.Options{Addr: s.Addr()})
	defer r.Close()
	for _, bad := range []string{"null", "{}", `{"end":1800000000,"complete":true,"channels":[{}]}`} {
		s.HSet(routeCounterKey(1800000000), "invalid", bad)
		require.False(t, readRouteCounts(context.Background(), r, 1800000000, 1)[4].Complete)
	}
}
