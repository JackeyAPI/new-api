package middleware

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOwnedProbeBudgetLocalReservation(t *testing.T) {
	var w ownedProbeWindow
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for i := range 30 {
		wg.Go(func() {
			if w.take(1, i%2+1, 3, 9, 12) {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 4, admitted.Load())
	assert.True(t, w.take(2, 1, 9, 9, 12))
	assert.False(t, w.take(2, 1, 1, 9, 12))
	assert.True(t, w.take(2, 2, 3, 9, 12))
}

func TestOwnedProbeDefaultRequestBudgets(t *testing.T) {
	for _, key := range []string{"OWNED_CHANNEL_PROBES_PER_MINUTE", "OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "OWNED_CHANNEL_PROBE_REQUESTS_PER_MINUTE"} {
		t.Setenv(key, "")
	}
	server, _ := useRateLimitMiniRedis(t)
	route := gin.New()
	route.GET("/test", func(c *gin.Context) {
		c.Set("id", 1)
		if AllowOwnedChannelProbe(c) {
			c.Status(http.StatusNoContent)
		}
	})
	for range 60 {
		require.Equal(t, http.StatusNoContent, performRateLimitRequest(route, "/test", "192.0.2.20:12345").Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, performRateLimitRequest(route, "/test", "192.0.2.20:12345").Code)
	ctx := t.Context()
	for _, owner := range []int{1, 2, 3} {
		require.NoError(t, ReserveOwnedProbeRequests(ctx, owner, 600))
		require.Error(t, ReserveOwnedProbeRequests(ctx, owner, 1))
	}
	require.Error(t, ReserveOwnedProbeRequests(ctx, 4, 1))
	server.FastForward(time.Minute)
	assert.Equal(t, http.StatusNoContent, performRateLimitRequest(route, "/test", "192.0.2.20:12345").Code)
	assert.NoError(t, ReserveOwnedProbeRequests(ctx, 1, 600))
}

func TestOwnedProbeBudgetRedisReservations(t *testing.T) {
	redis, _ := useRateLimitMiniRedis(t)
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "5")
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_MINUTE", "7")
	ctx := t.Context()
	require.NoError(t, ReserveOwnedProbeRequests(ctx, 1, 4))
	assert.Error(t, ReserveOwnedProbeRequests(ctx, 1, 2))
	assert.NoError(t, ReserveOwnedProbeRequests(ctx, 2, 3))
	assert.Error(t, ReserveOwnedProbeRequests(ctx, 3, 1))
	redis.FastForward(time.Minute)
	assert.NoError(t, ReserveOwnedProbeRequests(ctx, 1, 5))
	redis.Close()
	assert.Error(t, ReserveOwnedProbeRequests(ctx, 3, 1))
}

// Opt in with a disposable Valkey DB 14; the shared counter must be unused.
func TestOwnedProbeBudgetTwoProcesses(t *testing.T) {
	addr := os.Getenv("TEST_OWNED_PROBE_VALKEY_ADDR")
	if addr == "" {
		t.Skip("no disposable Valkey server")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	client := redis.NewClient(&redis.Options{Addr: addr, DB: 14})
	t.Cleanup(func() { client.Close() })
	require.NoError(t, client.Ping(ctx).Err())
	const prefix = redisRateLimitNamespace + ":{owned-channel-probes}:"
	const ownerA, ownerB = 555001, 555002
	keys := []string{prefix + strconv.Itoa(ownerA), prefix + strconv.Itoa(ownerB), prefix + "total"}
	if dir := os.Getenv("TEST_OWNED_PROBE_WORK_DIR"); dir != "" {
		prev, oldDB := common.RedisEnabled, common.RDB
		common.RedisEnabled, common.RDB = true, client
		defer func() { common.RedisEnabled, common.RDB = prev, oldDB }()
		t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "6")
		t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_MINUTE", "10")
		n := os.Getenv("TEST_OWNED_PROBE_PROCESS")
		require.NoError(t, os.WriteFile(filepath.Join(dir, n), nil, 0600))
		require.Eventually(t, func() bool { _, err := os.Stat(filepath.Join(dir, "go")); return err == nil }, 6*time.Second, 5*time.Millisecond)
		var success atomic.Int32
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				id := ownerA + i%2
				if ReserveOwnedProbeRequests(ctx, id, 2) == nil {
					success.Add(1)
				}
			})
		}
		wg.Wait()
		t.Logf("node %s accepted %d two-call reservations", n, success.Load())
		return
	}
	count, err := client.Exists(ctx, keys...).Result()
	require.NoError(t, err)
	require.Zero(t, count, "disposable DB 14 is already in use")
	t.Cleanup(func() { client.Del(context.Background(), keys...) })
	dir := t.TempDir()
	var children [2]*exec.Cmd
	var logs [2]bytes.Buffer
	for i := range children {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run=^TestOwnedProbeBudgetTwoProcesses$")
		cmd.Env = append(os.Environ(), "TEST_OWNED_PROBE_WORK_DIR="+dir, fmt.Sprintf("TEST_OWNED_PROBE_PROCESS=%d", i))
		cmd.Stdout = &logs[i]
		cmd.Stderr = &logs[i]
		require.NoError(t, cmd.Start())
		children[i] = cmd
	}
	require.Eventually(t, func() bool {
		for i := range children {
			if _, err := os.Stat(filepath.Join(dir, strconv.Itoa(i))); err != nil {
				return false
			}
		}
		return true
	}, 8*time.Second, 10*time.Millisecond)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0600))
	for i, cmd := range children {
		err := cmd.Wait()
		t.Log(logs[i].String())
		require.NoError(t, err)
	}
	read := func(key string) int { n, err := client.Get(ctx, key).Int(); require.NoError(t, err); return n }
	a, b, total := read(keys[0]), read(keys[1]), read(keys[2])
	assert.LessOrEqual(t, a, 6)
	assert.LessOrEqual(t, b, 6)
	assert.Equal(t, 10, total)
	assert.Equal(t, total, a+b)
	info, err := client.Info(ctx, "server").Result()
	require.NoError(t, err)
	for _, line := range strings.Split(info, "\n") {
		if strings.HasPrefix(line, "valkey_version:") || strings.HasPrefix(line, "redis_version:") {
			t.Log(strings.TrimSpace(line))
		}
	}
	t.Logf("owner A=%d owner B=%d cluster=%d; actual requests reserved out of 48 attempted", a, b, total)
}
