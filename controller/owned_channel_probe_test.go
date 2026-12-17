package controller

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type probeTestTransport func(*http.Request) (*http.Response, error)

func (t probeTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }
func probeTestReply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}
}

const probeTestChatResponse = `{"choices":[{"message":{"role":"assistant","content":"Hi"}}]}`

func probeTestSuccess(*http.Request) (*http.Response, error) {
	return probeTestReply(200, probeTestChatResponse), nil
}

func TestOwnedProbeProtocolsAndUntrustedResponses(t *testing.T) {
	previous := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previous })
	for _, tc := range []struct {
		name, model                string
		channelType                int
		path, auth, body, response string
	}{
		{"OpenAI", "gpt-5.2", constant.ChannelTypeOpenAI, "/v1/chat/completions", "Authorization", "max_completion_tokens", probeTestChatResponse},
		{"Claude", "claude-test", constant.ChannelTypeAnthropic, "/v1/messages", "x-api-key", "max_tokens", `{"type":"message","role":"assistant","content":[{"type":"text","text":"Hi"}]}`},
		{"Gemini", "gemini-test", constant.ChannelTypeGemini, "/models/gemini-test:generateContent", "x-goog-api-key", "maxOutputTokens", `{"candidates":[{"content":{"parts":[{"text":"Hi"}]}}]}`},
		{"DeepSeek", "chat", constant.ChannelTypeDeepSeek, "/v1/chat/completions", "Authorization", "max_tokens", probeTestChatResponse},
		{"New API Responses", "gpt-codex", constant.ChannelTypeNewAPI, "/v1/responses", "Authorization", "max_output_tokens", `{"object":"response","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Hi"}]}]}`},
		{"Sub2API embedding", "text-embedding-3-small", constant.ChannelTypeSub2API, "/v1/embeddings", "Authorization", "input", `{"data":[{"embedding":[0.3]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := model.Channel{OwnerUserID: 21, Type: tc.channelType, Models: "alias", BaseURL: new("https://1.1.1.1"), ModelMapping: new(fmt.Sprintf(`{"alias":%q}`, tc.model)), Key: "secret-one\nsecret-two", ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeyStatusList: map[int]int{0: common.ChannelStatusManuallyDisabled}}}
			var checked atomic.Int32
			ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(r *http.Request) (*http.Response, error) {
				checked.Add(1)
				data, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Equal(t, "https", r.URL.Scheme)
				assert.True(t, strings.HasSuffix(r.URL.Path, tc.path), r.URL.Path)
				assert.Contains(t, r.Header.Get(tc.auth), "secret-two")
				assert.Contains(t, string(data), tc.body)
				assert.NotContains(t, string(data), "secret-")
				assert.Empty(t, r.Header.Get("Cookie"))
				return probeTestReply(200, tc.response), nil
			}))
			require.NoError(t, verifyOwnedChannel(ctx, &ch, nil))
			assert.EqualValues(t, 1, checked.Load())
		})
	}
	bad := model.Channel{OwnerUserID: 21, Type: constant.ChannelTypeOpenAI, Models: "alpha", BaseURL: new("https://1.1.1.1"), Key: "secret-value"}
	for _, tc := range []struct {
		status int
		body   string
	}{{401, `{"error":"secret-value"}`}, {200, `{"error":{"message":"secret-value"}}`}, {200, "<html>OK</html>"}, {200, `{"choices":[{"message":{"role":"assistant","content":""}}]}`}, {200, `{}`}, {200, strings.Repeat("x", (256<<10)+1)}, {302, ""}} {
		ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(*http.Request) (*http.Response, error) { return probeTestReply(tc.status, tc.body), nil }))
		err := verifyOwnedChannel(ctx, &bad, nil)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret-value")
	}
	bad.HeaderOverride = new(`{"Authorization":"Bearer platform-token"}`)
	noOutbound := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(*http.Request) (*http.Response, error) {
		t.Error("customized auth must not be verified")
		return nil, fmt.Errorf("unexpected")
	}))
	assert.ErrorContains(t, verifyOwnedChannel(noOutbound, &bad, nil), "without custom")
	bad.HeaderOverride = nil
	bad.ParamOverride = new(`{"max_tokens":99999}`)
	assert.ErrorContains(t, verifyOwnedChannel(noOutbound, &bad, nil), "without custom")
	bad.ParamOverride = nil
	bad.BaseURL = new("https://127.0.0.1")
	require.Error(t, verifyOwnedChannel(t.Context(), &bad, nil))
	bad.BaseURL = new("https://1.1.1.1")
	bad.Models = strings.Repeat("a,", 100)
	assert.ErrorContains(t, verifyOwnedChannel(t.Context(), &bad, []string{"k1", "k2", "k3"}), "256")
}

func TestOwnedProbeAstraAzureDeployment(t *testing.T) {
	previousRedis := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previousRedis })
	channel := &model.Channel{
		OwnerUserID:  62199,
		Type:         constant.ChannelTypeAzure,
		Models:       "gpt-6.2-astra",
		BaseURL:      new("https://1.1.1.1"),
		ModelMapping: new(`{"gpt-6.2-astra":"customer-deployment"}`),
		Key:          "fixture-azure-key",
		Other:        "2025-04-01-preview",
	}
	for _, tc := range []struct {
		name              string
		endpoint          constant.EndpointType
		path, body, reply string
	}{
		{
			name:  "automatic Chat",
			path:  "/openai/deployments/customer-deployment/chat/completions",
			body:  `{"model":"customer-deployment","messages":[{"role":"user","content":"Hi"}],"max_completion_tokens":256}`,
			reply: probeTestChatResponse,
		},
		{
			name:     "Responses",
			endpoint: constant.EndpointTypeOpenAIResponse,
			path:     "/openai/v1/responses",
			body:     `{"model":"customer-deployment","input":"Hi","max_output_tokens":256}`,
			reply:    `{"object":"response","status":"completed","output":[{"content":[{"text":"Hi"}]}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			transport := probeTestTransport(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				defer r.Body.Close()
				assert.Equal(t, tc.path, r.URL.Path)
				assert.Equal(t, channel.Key, r.Header.Get("api-key"))
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.JSONEq(t, tc.body, string(body))
				return probeTestReply(http.StatusOK, tc.reply), nil
			})
			if tc.endpoint == "" {
				ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, transport)
				require.NoError(t, verifyOwnedChannel(ctx, channel, nil))
			} else {
				reason := probeOwnedModel(t.Context(), &http.Client{Transport: transport}, channel, dto.ChannelSettings{}, dto.ChannelOtherSettings{}, channel.Models, channel.Key, tc.endpoint, false, false)
				require.Empty(t, reason)
			}
			assert.EqualValues(t, 1, calls.Load())
		})
	}
}

func TestOwnedProbeRotationIsManualAndRejectsStaleTargets(t *testing.T) {
	t.Setenv("OWNED_CHANNEL_PROBES_PER_MINUTE", "1000")
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "10000")
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_MINUTE", "10000")
	type invocationTransportKey struct{}
	db, router := ownedConfigFixture(t, probeTestTransport(func(r *http.Request) (*http.Response, error) {
		return r.Context().Value(invocationTransportKey{}).(probeTestTransport)(r)
	}))
	created := ownedConfigRequest(router, "POST", "/", 21, `{"name":"rotation","keys":"old-key","base_url":"https://1.1.1.1","models":"alpha,beta"}`)
	require.Contains(t, created.Body.String(), `"success":true`)
	var ch model.Channel
	require.NoError(t, db.Where("owner_user_id = ?", 21).Take(&ch).Error)
	path := "/" + strconv.Itoa(ch.Id) + "/keys"
	call := func(owner int, body string, transport probeTestTransport) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		ctx := context.WithValue(t.Context(), invocationTransportKey{}, transport)
		req := httptest.NewRequestWithContext(ctx, "PATCH", path, strings.NewReader(body))
		req.Header.Set("test-owner", strconv.Itoa(owner))
		router.ServeHTTP(rec, req)
		return rec
	}
	const replace = `{"action":"replace","keys":"candidate-a\ncandidate-b","expected_base_url":"https://1.1.1.1","expected_type":1}`
	neverCalled := func(*http.Request) (*http.Response, error) {
		t.Error("unexpected probe")
		return nil, fmt.Errorf("unexpected")
	}
	require.Equal(t, 404, call(22, replace, neverCalled).Code)
	stale := call(21, strings.Replace(replace, "1.1.1.1", "8.8.8.8", 1), neverCalled)
	require.Contains(t, stale.Body.String(), `"success":false`)
	var key string
	require.NoError(t, db.Model(&ch).Select("key").Scan(&key).Error)
	require.Equal(t, "old-key", key)
	t.Setenv("OWNED_CHANNEL_PROBES_PER_MINUTE", "1")
	for range 2 {
		ok := call(21, replace, neverCalled)
		require.Contains(t, ok.Body.String(), `"success":true`)
		require.NotContains(t, ok.Body.String(), "candidate-b")
	}
	require.NoError(t, db.Model(&ch).Select("key").Scan(&key).Error)
	assert.Equal(t, "candidate-a\ncandidate-b", key)
	disable := fmt.Sprintf(`{"action":"disable","key_id":%q}`, ownedChannelKeyID(ch.Id, "candidate-a"))
	require.Contains(t, call(21, disable, neverCalled).Body.String(), `"success":true`)
	var billed int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("channel_id = ? AND type = ?", ch.Id, model.LogTypeConsume).Count(&billed).Error)
	assert.Zero(t, billed)

}

func TestOwnedProbeFullBatch(t *testing.T) {
	// Run with a fresh local request budget so the 256 model/key checks do not
	// consume the allowance of other tests executing in the same package.
	if os.Getenv("TEST_OWNED_PROBE_FULL_BATCH") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOwnedProbeFullBatch$", "-test.v")
		cmd.Env = append(os.Environ(), "TEST_OWNED_PROBE_FULL_BATCH=1")
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, string(output))
		t.Log(string(output))
		return
	}
	common.RedisEnabled = false
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "256")
	names := make([]string, 64)
	for i := range names {
		names[i] = fmt.Sprintf("m%d", i)
	}
	channel := model.Channel{OwnerUserID: 91, Type: constant.ChannelTypeOpenAI, Models: strings.Join(names, ","), BaseURL: new("https://1.1.1.1")}
	keys := []string{"candidate-1", "candidate-2", "candidate-3", "candidate-4"}
	var calls atomic.Int32
	var active, peak atomic.Int32
	var pairs sync.Map
	transport := probeTestTransport(func(r *http.Request) (*http.Response, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); old < n && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var body struct{ Model string }
		if err := common.Unmarshal(data, &body); err != nil {
			return nil, err
		}
		_, dup := pairs.LoadOrStore(r.Header.Get("Authorization")+"/"+body.Model, true)
		assert.False(t, dup)
		calls.Add(1)
		return probeTestSuccess(r)
	})
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, transport)
	require.NoError(t, verifyOwnedChannel(ctx, &channel, keys))
	assert.EqualValues(t, 256, calls.Load())
	assert.LessOrEqual(t, peak.Load(), int32(4))
	require.ErrorContains(t, verifyOwnedChannel(ctx, &channel, append(keys, "extra")), "256")
	assert.EqualValues(t, 256, calls.Load())
	t.Logf("256 distinct candidate/model pairs verified, maximum concurrently executing requests=%d, oversized batch sent zero requests", peak.Load())
}

func TestOwnedProbeRejectsEmptySuccess(t *testing.T) {
	for _, tc := range []struct {
		protocol constant.EndpointType
		body     string
	}{
		{constant.EndpointTypeOpenAI, `{"choices":[{"message":{"role":"assistant","content":""}}]}`},
		{constant.EndpointTypeAnthropic, `{"type":"message","role":"assistant","content":[{"type":"text","text":""}]}`},
		{constant.EndpointTypeGemini, `{"candidates":[{"content":{"parts":[{}]},"finishReason":"MAX_TOKENS"}]}`},
		{constant.EndpointTypeOpenAIResponse, `{"object":"response","status":"completed","output":[]}`},
		{constant.EndpointTypeEmbeddings, `{"data":[{"embedding":[null]}]}`},
	} {
		assert.False(t, validOwnedProbeResponse([]byte(tc.body), tc.protocol, constant.ChannelTypeOpenAI), tc.protocol)
	}
}

func TestOwnedProbeManualSplitAndBudget(t *testing.T) {
	previous := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previous })
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "257")
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_MINUTE", "10000")
	ch := model.Channel{OwnerUserID: 82691, Type: constant.ChannelTypeOpenAI, Models: "a,b,c", BaseURL: new("https://1.1.1.1")}
	keys := make([]string, 86)
	for i := range keys {
		keys[i] = fmt.Sprintf("key-%d", i)
	}
	var calls, active atomic.Int32
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(r *http.Request) (*http.Response, error) {
		assert.LessOrEqual(t, active.Add(1), int32(4))
		defer active.Add(-1)
		calls.Add(1)
		deadline, ok := r.Context().Deadline()
		assert.True(t, ok)
		assert.InDelta(t, 15, time.Until(deadline).Seconds(), 1)
		return probeTestSuccess(r)
	}))
	results, err := runOwnedChannelProbes(ctx, &ch, keys, ch.GetModels())
	require.NoError(t, err)
	require.Len(t, results, 3)
	assert.EqualValues(t, 257, calls.Load())
	for i, result := range results {
		assert.Equal(t, ch.GetModels()[i], result.Model)
		raw, err := common.Marshal(result)
		require.NoError(t, err)
		assert.Contains(t, string(raw), `"total":86`)
		if i < 2 {
			assert.Empty(t, result.Error)
			assert.Contains(t, string(raw), `"succeeded":86`)
		} else {
			assert.NotEmpty(t, result.Error)
			assert.Contains(t, string(raw), `"succeeded":85`)
			assert.Contains(t, string(raw), `"failed":0`)
			assert.Contains(t, string(raw), `"skipped":1`)
			assert.Contains(t, string(raw), `"error_code":"budget_exhausted"`)
		}
	}
}

func TestOwnedProbeManualErrorsAndTimeoutScope(t *testing.T) {
	db, identity := setupSupplierDirect(t)
	ch := supplierOpsFixture(t, db, identity.UserID)
	for _, tc := range []struct {
		code   string
		status int
		body   string
		err    error
	}{
		{"timeout", 0, "", context.DeadlineExceeded},
		{"network", 0, "", fmt.Errorf("secret-host")},
		{"rate_limit", 429, "secret-upstream", nil},
		{"rate_limit", 200, `{"error":{"code":"rate_limit_exceeded"}}`, nil},
		{"authentication", 401, "", nil},
		{"deployment", 404, `{"error":{"code":"DeploymentNotFound"}}`, nil},
		{"upstream_http", 404, "", nil},
		{"invalid_response", 200, "secret-body", nil},
	} {
		ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(r *http.Request) (*http.Response, error) {
			deadline, ok := r.Context().Deadline()
			assert.True(t, ok)
			assert.InDelta(t, 15, time.Until(deadline).Seconds(), 1)
			if tc.err != nil {
				return nil, tc.err
			}
			return probeTestReply(tc.status, tc.body), nil
		}))
		rec := supplierSessionCall(ctx, identity, common.RoleChannelAdminUser, SupplierTestChannel, "GET", ch.Id, "", "")
		data := rec.Body.String()
		assert.Contains(t, data, `"success":false`)
		assert.Contains(t, data, `"error_code":"`+tc.code+`"`)
		assert.NotContains(t, data, "secret-")
	}
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		assert.True(t, ok)
		assert.InDelta(t, 10, time.Until(deadline).Seconds(), 1)
		if r.Header.Get("Accept") == "text/event-stream" {
			return probeTestReply(429, ""), nil
		}
		return probeTestSuccess(r)
	}))
	require.NoError(t, verifyOwnedChannel(ctx, ch, nil))
	require.ErrorIs(t, probeSupplierStream(ctx, ch), errSupplierProbeLimited)
}

func TestAutomationLocalProbeDeferral(t *testing.T) {
	previous, redis := common.RedisEnabled, common.RDB
	common.RedisEnabled, common.RDB = false, nil
	t.Cleanup(func() { common.RedisEnabled, common.RDB = previous, redis })
	ch := model.Channel{OwnerUserID: 69227, Type: constant.ChannelTypeOpenAI, Models: skuRecoveryModel, Key: "fixture-key", BaseURL: new("https://1.1.1.1")}
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(*http.Request) (*http.Response, error) {
		t.Error("local deferrals must never reach the upstream")
		return nil, fmt.Errorf("unexpected")
	}))
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "1")
	require.NoError(t, middleware.ReserveOwnedProbeRequests(ctx, ch.OwnerUserID, 1))
	budget := probeSupplierStream(ctx, &ch)
	common.RedisEnabled = true
	unavailable := probeSupplierStream(ctx, &ch)
	for range cap(platformProbeBatches) {
		platformProbeBatches <- struct{}{}
	}
	busy := probeSupplierStream(ctx, &ch)
	for range cap(platformProbeBatches) {
		<-platformProbeBatches
	}
	row := automationRow{Status: common.ChannelStatusManuallyDisabled, Phase: "isolated", Baseline: 100, NextProbeAt: 1000, Probes: 1, CooldownStep: 2}
	info := map[string]any{"automation_transient": "1"}
	for i, err := range []error{busy, budget, unavailable} {
		require.Error(t, err)
		now := int64(1000 + 60*i)
		row.probe(now, info, err)
		require.Equal(t, "isolated", row.Phase)
		assert.Equal(t, now+60, row.NextProbeAt)
		assert.Equal(t, 1, row.Probes)
		assert.Equal(t, 2, row.CooldownStep)
		assert.Equal(t, "1", info["automation_transient"])
	}
	row.expireProbes(1840)
	assert.Zero(t, row.Probes, "local delays cannot extend the life of a prior success")
	row.probe(1840, info, fmt.Errorf("real network failure"))
	assert.Equal(t, "manual", row.Phase)
}

func TestOwnedProbeManualBatchDeadline(t *testing.T) {
	// Repeated runs share the same virtual minute in synctest.
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "10000")
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_MINUTE", "10000")
	previous := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previous })
	synctest.Test(t, func(t *testing.T) {
		ch := model.Channel{OwnerUserID: 82692, Type: constant.ChannelTypeOpenAI, Key: "key", Models: "first,b,c,d,e,f,g,h,i,j,k,l,m,last", BaseURL: new("https://1.1.1.1")}
		ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(func(r *http.Request) (*http.Response, error) {
			data, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			if strings.Contains(string(data), `"model":"first"`) {
				return probeTestSuccess(r)
			}
			assert.NotContains(t, string(data), `"model":"last"`, "queued check must not start after the deadline")
			<-r.Context().Done()
			return nil, r.Context().Err()
		}))
		began := time.Now()
		results, err := runOwnedChannelProbes(ctx, &ch, nil, ch.GetModels())
		require.NoError(t, err)
		require.Len(t, results, 14)
		assert.Equal(t, 45*time.Second, time.Since(began))
		assert.Equal(t, 1, results[0].Succeeded)
		assert.Empty(t, results[0].Error)
		assert.Equal(t, "timeout", results[1].ErrorCode)
		assert.Equal(t, 1, results[1].Failed)
		assert.Equal(t, "batch_timeout", results[13].SkippedReason)
		assert.NotEmpty(t, results[13].Error)
		assert.Equal(t, 1, results[13].Skipped)
		assert.Zero(t, results[13].Failed)
	})
}

func TestOwnedProbeSupplierSlotsDoNotBlockPlatform(t *testing.T) {
	previous := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previous })
	const owner = 82998
	ch := &model.Channel{OwnerUserID: owner, Type: constant.ChannelTypeOpenAI, BaseURL: new("https://1.1.1.1"), Key: "fixture", Models: "gpt-5.2"}
	release, ok := acquireProbeBatch(ownedProbeManual, owner)
	require.True(t, ok)
	defer release()
	_, ok = acquireProbeBatch(ownedProbeBackground, owner)
	require.False(t, ok)
	releaseSecond, ok := acquireProbeBatch(ownedProbeBackground, owner+1)
	require.True(t, ok)
	defer releaseSecond()
	_, ok = acquireProbeBatch(ownedProbeManual, owner+2)
	require.False(t, ok)
	ctx := context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(probeTestSuccess))
	results, err := runOwnedChannelProbes(ctx, ch, nil, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "busy", results[0].SkippedReason)
	releaseV7, ok := acquireProbeBatch(ownedProbeRecovery, owner)
	require.True(t, ok)
	defer releaseV7()
	require.NoError(t, verifyOwnedChannel(ctx, ch, nil))
}
