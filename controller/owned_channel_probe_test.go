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

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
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
				reason := probeOwnedModel(t.Context(), &http.Client{Transport: transport}, channel, dto.ChannelSettings{}, dto.ChannelOtherSettings{}, channel.Models, channel.Key, tc.endpoint, false)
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
