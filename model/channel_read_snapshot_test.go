package model

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/stretchr/testify/require"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestR16RelaySnapshot(t *testing.T) {
	ch := &Channel{Id: 888, Key: "first\nblocked\nlast", ParamOverride: common.GetPointer(`{"nested":[{"flag":true}]}`), ChannelInfo: ChannelInfo{IsMultiKey: true, MultiKeyMode: constant.MultiKeyModePolling, MultiKeyStatusList: map[int]int{1: common.ChannelStatusManuallyDisabled}}, pollingCursor: &atomic.Int64{}}
	ch.prepareRelaySnapshot()
	_, _, params, _ := ch.RelaySettings()
	params["nested"].([]any)[0].(map[string]any)["flag"] = false
	_, _, params, _ = ch.RelaySettings()
	require.Equal(t, true, params["nested"].([]any)[0].(map[string]any)["flag"])
	lock := GetChannelPollingLock(ch.Id)
	lock.Lock()
	defer lock.Unlock()
	var hits [4]atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				for range 50 {
					k, i, err := ch.GetNextEnabledKey()
					if err != nil || i < 0 || i > 2 || k == "blocked" {
						hits[3].Add(1)
						continue
					}
					hits[i].Add(1)
				}
			})
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("relay polling blocked by management lock")
	}
	require.Equal(t, int32(250), hits[0].Load())
	require.Equal(t, int32(250), hits[2].Load())
	require.Zero(t, hits[1].Load())
	require.Zero(t, hits[3].Load())
}
