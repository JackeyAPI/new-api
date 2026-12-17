package service

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/go-redis/redis/v8"
)

// Independent delivery path for the same normalized route outcomes. Never put
// a request ID, prompt, key or customer identifier in the counter store.
type routeCounts struct {
	ID              int `json:"id"`
	Requests        int `json:"requests"`
	Failed          int `json:"failed"`
	Limited         int `json:"limited"`
	Hard            int `json:"hard"`
	Weighted        int `json:"weighted"`
	WeightedFailed  int `json:"weighted_failed"`
	WeightedLimited int `json:"weighted_limited"`
	SameRetry       int `json:"same_retry"`
	Unknown         int `json:"unknown"`
	Excluded        int `json:"excluded"`
	Client          int `json:"client"`
	ClientFailed    int `json:"client_failed"`
}

type routeMinute struct {
	End      int64         `json:"end"`
	Complete bool          `json:"complete"`
	Channels []routeCounts `json:"channels"`
}

type routeCounter struct {
	mu      sync.Mutex
	started int64
	boot    string
	minutes map[int64]map[int]routeCounts
}

var activeRouteCounter atomic.Pointer[routeCounter]

func newRouteCounter(started int64) *routeCounter {
	return &routeCounter{started: started, boot: common.GetUUID(), minutes: make(map[int64]map[int]routeCounts)}
}

func (c *routeCounter) record(r *routeSample) {
	if r.Group != shadowGroup || r.Model != shadowModel || r.Channel <= 0 {
		return
	}
	end := (r.End/60000 + 1) * 60
	c.mu.Lock()
	defer c.mu.Unlock()
	bucket := c.minutes[end]
	if bucket == nil {
		bucket = make(map[int]routeCounts)
		c.minutes[end] = bucket
	}
	v := bucket[r.Channel]
	v.ID = r.Channel
	sourceOK := r.Source == "weighted" || r.Source == "affinity" || r.Source == "pinned" || r.Source == "retry"
	hard := r.Outcome == "key" || r.Outcome == "deployment"
	switch {
	case r.Outcome == "excluded":
		v.Excluded++
	case !sourceOK || !(hard || r.Outcome == "success" || r.Outcome == "limited" || r.Outcome == "failed"):
		v.Unknown++
	default:
		v.Requests++
		if hard {
			v.Hard++
		}
		if r.Outcome != "success" {
			v.Failed++
		}
		if r.Outcome == "limited" {
			v.Limited++
		}
		if r.SameRetry {
			v.SameRetry++
		}
		if r.Source == "weighted" {
			v.Weighted++
			if r.Outcome != "success" {
				v.WeightedFailed++
			}
			if r.Outcome == "limited" {
				v.WeightedLimited++
			}
		}
		if r.Last {
			v.Client++
			if r.Outcome != "success" {
				v.ClientFailed++
			}
		}
	}
	bucket[r.Channel] = v
}

func routeCounterKey(end int64) string { return "jackey:v7:route:v1:" + strconv.FormatInt(end, 10) }

// Seal only full closed minutes. A zero-traffic minute also needs a heartbeat.
// Republish cumulative snapshots for delayed events. One boot owns one hash
// field, so retries cannot inflate counts and overlapping deployments fail closed.
func (c *routeCounter) snapshots(now int64) []routeMinute {
	end := (now - 3) / 60 * 60
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.minutes {
		if k < end-300 {
			delete(c.minutes, k)
		}
	}
	var out []routeMinute
	for ts := end - 300; ts <= end; ts += 60 {
		if ts <= c.started {
			continue
		}
		m := routeMinute{End: ts, Complete: c.started <= ts-60, Channels: make([]routeCounts, 0, len(c.minutes[ts]))}
		for _, row := range c.minutes[ts] {
			m.Channels = append(m.Channels, row)
		}
		out = append(out, m)
	}
	return out
}

func (c *routeCounter) publish(ctx context.Context, r *redis.Client, now int64) error {
	snapshots := c.snapshots(now)
	_, err := r.TxPipelined(ctx, func(p redis.Pipeliner) error {
		for _, m := range snapshots {
			data, err := common.Marshal(m)
			if err != nil {
				return err
			}
			key := routeCounterKey(m.End)
			p.HSet(ctx, key, c.boot, data)
			p.Expire(ctx, key, 15*time.Minute)
		}
		return nil
	})
	return err
}

func StartRouteCounters() func() {
	r := common.RDB
	if r == nil || !constant.RouteV22Enabled || !common.GetEnvOrDefaultBool("JACKEY_V7_COUNTER_WRITER", false) {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	counter := newRouteCounter(time.Now().Unix() + 1)
	activeRouteCounter.Store(counter)
	go func() {
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				call, stop := context.WithTimeout(ctx, 3*time.Second)
				err := counter.publish(call, r, now.Unix())
				stop()
				if err != nil && ctx.Err() == nil {
					common.SysError("V7 route counts could not be published")
				}
			}
		}
	}()
	return func() { activeRouteCounter.CompareAndSwap(counter, nil); cancel() }
}

func mergeRouteCounts(end int64, expected int, fields map[string]string) routeMinute {
	m := routeMinute{End: end, Channels: []routeCounts{}}
	if expected <= 0 || len(fields) != expected {
		return m
	}
	total := make(map[int]routeCounts)
	for _, raw := range fields {
		var node routeMinute
		if common.UnmarshalJsonStr(raw, &node) != nil || node.End != end || !node.Complete || node.Channels == nil {
			return m
		}
		seen := make(map[int]bool, len(node.Channels))
		for _, v := range node.Channels {
			if v.ID <= 0 || seen[v.ID] || min(v.Requests, v.Failed, v.Limited, v.Hard, v.Weighted, v.WeightedFailed, v.WeightedLimited, v.SameRetry, v.Unknown, v.Excluded, v.Client, v.ClientFailed) < 0 ||
				v.Requests+v.Unknown+v.Excluded <= 0 || v.Failed > v.Requests || v.Limited+v.Hard > v.Failed || v.Weighted > v.Requests || v.WeightedFailed > min(v.Weighted, v.Failed) || v.WeightedLimited > min(v.WeightedFailed, v.Limited) || v.SameRetry > v.Requests || v.Client > v.Requests || v.ClientFailed > min(v.Client, v.Failed) {
				return m
			}
			seen[v.ID] = true
			t := total[v.ID]
			t.ID = v.ID
			t.Requests += v.Requests
			t.Failed += v.Failed
			t.Limited += v.Limited
			t.Hard += v.Hard
			t.Weighted += v.Weighted
			t.WeightedFailed += v.WeightedFailed
			t.WeightedLimited += v.WeightedLimited
			t.SameRetry += v.SameRetry
			t.Unknown += v.Unknown
			t.Excluded += v.Excluded
			t.Client += v.Client
			t.ClientFailed += v.ClientFailed
			total[v.ID] = t
		}
	}
	for _, v := range total {
		m.Channels = append(m.Channels, v)
	}
	sort.Slice(m.Channels, func(i, j int) bool { return m.Channels[i].ID < m.Channels[j].ID })
	m.Complete = true
	return m
}

func readRouteCounts(ctx context.Context, r *redis.Client, end int64, expected int) []routeMinute {
	rows := make([]routeMinute, 5)
	for i := range rows {
		rows[i] = routeMinute{End: end - int64(4-i)*60, Channels: []routeCounts{}}
	}
	if r == nil || expected <= 0 {
		return rows
	}
	cmds := make([]*redis.StringStringMapCmd, len(rows))
	_, err := r.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, m := range rows {
			cmds[i] = p.HGetAll(ctx, routeCounterKey(m.End))
		}
		return nil
	})
	if err != nil {
		return rows
	}
	for i, cmd := range cmds {
		rows[i] = mergeRouteCounts(rows[i].End, expected, cmd.Val())
	}
	return rows
}

func RouteCounts(ctx context.Context, end int64) []routeMinute {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return readRouteCounts(ctx, common.RDB, end, common.GetEnvOrDefault("JACKEY_V7_COUNTER_REPLICAS", 0))
}
