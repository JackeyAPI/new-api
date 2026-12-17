package channel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPAttemptEvidenceSurvivesRetry(t *testing.T) {
	service.InitHttpClient()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(common.RequestIdKey, "legacy-id")
		w.Header().Set("x-ms-request-id", "azure-b")
		if r.URL.Path == "/limited" {
			w.Header().Set("apim-request-id", "azure-a")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("apim-request-id", "bad id?secret=foo")
	}))
	defer upstream.Close()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	state := service.RequestPolicy(c)
	ch := &model.Channel{Id: 42, Type: constant.ChannelTypeAzure}
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}
	var beforeRetry []service.PolicyEvent
	for i, path := range []string{"/limited", "/succeeded"} {
		state.BeginAttempt(ch, "default")
		require.Empty(t, c.GetString(common.UpstreamRequestIdKey))
		req, err := http.NewRequest(http.MethodPost, upstream.URL+path, nil)
		require.NoError(t, err)
		resp, err := doRequest(c, req, info)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.False(t, service.ShouldCopyUpstreamHeader(c, common.RequestIdKey, resp.Header.Values(common.RequestIdKey)))
		if i == 0 {
			require.Equal(t, "azure-a", c.GetString(common.UpstreamRequestIdKey))
			beforeRetry = state.Events()
			state.AddEvent(service.PolicyEvent{Decision: service.PolicyDecision{Action: "retry"}})
		}
	}
	events := state.Events()
	require.Len(t, events, 3)
	assert.Equal(t, "sent", events[0].UpstreamDispatched)
	assert.Equal(t, 429, events[0].UpstreamHTTPStatus)
	assert.Equal(t, "azure-a", events[0].UpstreamRequestID)
	assert.Empty(t, beforeRetry[0].UpstreamRequestID, "a retry must not mutate earlier log snapshots")
	assert.Empty(t, events[1].UpstreamDispatched)
	assert.Equal(t, 200, events[2].UpstreamHTTPStatus)
	assert.Equal(t, "azure-b", c.GetString(common.UpstreamRequestIdKey))
	assert.Empty(t, events[2].UpstreamRequestID, "the last ID is already in the log column")

	state.BeginAttempt(ch, "default")
	assert.Empty(t, c.GetString(common.UpstreamRequestIdKey))
	assert.Equal(t, "not_sent", state.Events()[3].UpstreamDispatched)
	for _, credential := range []string{"sk-mock-secret", "sK-PrOj-mock", "eYj.mock.mock", "mGk_LiVe_mock", "NaP_mock", "resp_sK-mock", "chatcmpl-nAp_mock"} {
		assert.False(t, service.ShouldCopyUpstreamHeader(c, common.RequestIdKey, []string{credential}))
		assert.Empty(t, c.GetString(common.UpstreamRequestIdKey))
		h := make(http.Header)
		h.Set("apim-request-id", credential)
		h.Set("x-ms-request-id", "azure-safe-fallback")
		assert.Equal(t, "azure-safe-fallback", service.UpstreamRequestID(h))
	}
}

type interruptedTransport func(*httptrace.ClientTrace)

func (interrupt interruptedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	interrupt(httptrace.ContextClientTrace(req.Context()))
	return nil, io.ErrUnexpectedEOF
}

func TestHTTPAttemptWithoutResponse(t *testing.T) {
	service.InitHttpClient()
	client := service.GetHttpClient()
	prev := client.Transport
	t.Cleanup(func() { client.Transport = prev })
	for _, tc := range []struct {
		name      string
		interrupt interruptedTransport
		want      string
	}{
		{"cancelled before send", nil, "not_sent"},
		{"dial failed", func(trace *httptrace.ClientTrace) { trace.GetConn("local") }, "not_sent"},
		{"partial write", func(trace *httptrace.ClientTrace) {
			trace.GotConn(httptrace.GotConnInfo{})
			trace.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrUnexpectedEOF})
		}, "unknown"},
		{"write completed", func(trace *httptrace.ClientTrace) { trace.WroteRequest(httptrace.WroteRequestInfo{}) }, "sent"},
		{"no trace hooks", func(*httptrace.ClientTrace) {}, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client.Transport = tc.interrupt
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			if tc.interrupt == nil {
				cancelled, cancel := context.WithCancel(c.Request.Context())
				cancel()
				c.Request = c.Request.WithContext(cancelled)
				client.Transport = interruptedTransport(func(*httptrace.ClientTrace) { t.Error("sent after cancellation") })
			}
			state := service.RequestPolicy(c)
			state.BeginAttempt(&model.Channel{Id: 42, Type: constant.ChannelTypeAzure}, "default")
			req, err := http.NewRequest(http.MethodPost, "https://upstream.test/", nil)
			require.NoError(t, err)
			_, err = doRequest(c, req, &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}})
			require.Error(t, err)
			event := state.Events()[0]
			assert.Equal(t, tc.want, event.UpstreamDispatched)
			assert.Zero(t, event.UpstreamHTTPStatus)
		})
	}
}

func TestRelayClientDisconnect(t *testing.T) {
	service.InitHttpClient()
	for _, tc := range []struct {
		name              string
		headers, complete bool
	}{
		{"during headers", false, false},
		{"draining usage", true, true},
		{"body stalled", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/relay", nil)
			release := make(chan struct{})
			closed := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(closed)
				if tc.headers {
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
				} else {
					cancel()
				}
				select {
				case <-release:
					_, _ = io.WriteString(w, `{"usage":{"total_tokens":123}}`)
				case <-r.Context().Done():
				}
			}))
			defer upstream.Close()
			releaseBody := sync.OnceFunc(func() { close(release) })
			defer releaseBody()
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}
			deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			req, err := http.NewRequestWithContext(deadline, http.MethodPost, upstream.URL, nil)
			require.NoError(t, err)
			resp, err := doRequest(c, req, info)
			if tc.headers {
				require.NoError(t, err)
				defer resp.Body.Close()
				cancel()
				if tc.complete {
					releaseBody()
					body, err := io.ReadAll(resp.Body)
					require.NoError(t, err)
					require.Contains(t, string(body), "123")
				} else {
					_, err := io.ReadAll(resp.Body)
					require.ErrorIs(t, err, context.Canceled)
				}
			} else {
				require.ErrorIs(t, err, context.Canceled)
			}
			require.NoError(t, deadline.Err(), "must cancel before the independent upstream deadline")
			select {
			case <-closed:
			case <-deadline.Done():
				t.Fatal("upstream not released")
			}
		})
	}
}

func TestNewTaskAPIRequestInheritsClientCancellation(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	requestContext, cancel := context.WithCancel(context.Background())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(requestContext)

	upstream, err := newTaskAPIRequest(c, "https://provider.example/tasks", nil)
	require.NoError(t, err)
	cancel()

	require.ErrorIs(t, upstream.Context().Err(), context.Canceled)
}

func TestProcessHeaderOverride_ChannelTestSkipsPassthroughRules(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Request.Header.Set("X-Trace-Id", "trace-123")

	info := &relaycommon.RelayInfo{
		IsChannelTest: true,
		ChannelMeta: &relaycommon.ChannelMeta{
			HeadersOverride: map[string]any{
				"*": "",
			},
		},
	}

	headers, err := processHeaderOverride(info, ctx)
	require.NoError(t, err)
	require.Empty(t, headers)
}

func TestProcessHeaderOverride_ChannelTestSkipsClientHeaderPlaceholder(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Request.Header.Set("X-Trace-Id", "trace-123")

	info := &relaycommon.RelayInfo{
		IsChannelTest: true,
		ChannelMeta: &relaycommon.ChannelMeta{
			HeadersOverride: map[string]any{
				"X-Upstream-Trace": "{client_header:X-Trace-Id}",
			},
		},
	}

	headers, err := processHeaderOverride(info, ctx)
	require.NoError(t, err)
	_, ok := headers["x-upstream-trace"]
	require.False(t, ok)
}

func TestProcessHeaderOverride_NonTestKeepsClientHeaderPlaceholder(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Request.Header.Set("X-Trace-Id", "trace-123")

	info := &relaycommon.RelayInfo{
		IsChannelTest: false,
		ChannelMeta: &relaycommon.ChannelMeta{
			HeadersOverride: map[string]any{
				"X-Upstream-Trace": "{client_header:X-Trace-Id}",
			},
		},
	}

	headers, err := processHeaderOverride(info, ctx)
	require.NoError(t, err)
	require.Equal(t, "trace-123", headers["x-upstream-trace"])
}

func TestProcessHeaderOverride_RuntimeOverrideIsFinalHeaderMap(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	info := &relaycommon.RelayInfo{
		IsChannelTest:             false,
		UseRuntimeHeadersOverride: true,
		RuntimeHeadersOverride: map[string]any{
			"x-static":  "runtime-value",
			"x-runtime": "runtime-only",
		},
		ChannelMeta: &relaycommon.ChannelMeta{
			HeadersOverride: map[string]any{
				"X-Static": "legacy-value",
				"X-Legacy": "legacy-only",
			},
		},
	}

	headers, err := processHeaderOverride(info, ctx)
	require.NoError(t, err)
	require.Equal(t, "runtime-value", headers["x-static"])
	require.Equal(t, "runtime-only", headers["x-runtime"])
	_, exists := headers["x-legacy"]
	require.False(t, exists)
}

func TestProcessHeaderOverride_PassthroughSkipsAcceptEncoding(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Request.Header.Set("X-Trace-Id", "trace-123")
	ctx.Request.Header.Set("Accept-Encoding", "gzip")

	info := &relaycommon.RelayInfo{
		IsChannelTest: false,
		ChannelMeta: &relaycommon.ChannelMeta{
			HeadersOverride: map[string]any{
				"*": "",
			},
		},
	}

	headers, err := processHeaderOverride(info, ctx)
	require.NoError(t, err)
	require.Equal(t, "trace-123", headers["x-trace-id"])

	_, hasAcceptEncoding := headers["accept-encoding"]
	require.False(t, hasAcceptEncoding)
}

func TestProcessHeaderOverride_PassHeadersTemplateSetsRuntimeHeaders(t *testing.T) {
	t.Parallel()

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	ctx.Request.Header.Set("Originator", "Codex CLI")
	ctx.Request.Header.Set("Session_id", "sess-123")

	info := &relaycommon.RelayInfo{
		IsChannelTest: false,
		RequestHeaders: map[string]string{
			"Originator": "Codex CLI",
			"Session_id": "sess-123",
		},
		ChannelMeta: &relaycommon.ChannelMeta{
			ParamOverride: map[string]any{
				"operations": []any{
					map[string]any{
						"mode":  "pass_headers",
						"value": []any{"Originator", "Session_id", "X-Codex-Beta-Features"},
					},
				},
			},
			HeadersOverride: map[string]any{
				"X-Static": "legacy-value",
			},
		},
	}

	_, err := relaycommon.ApplyParamOverrideWithRelayInfo([]byte(`{"model":"gpt-4.1"}`), info)
	require.NoError(t, err)
	require.True(t, info.UseRuntimeHeadersOverride)
	require.Equal(t, "Codex CLI", info.RuntimeHeadersOverride["originator"])
	require.Equal(t, "sess-123", info.RuntimeHeadersOverride["session_id"])
	_, exists := info.RuntimeHeadersOverride["x-codex-beta-features"]
	require.False(t, exists)
	require.Equal(t, "legacy-value", info.RuntimeHeadersOverride["x-static"])

	headers, err := processHeaderOverride(info, ctx)
	require.NoError(t, err)
	require.Equal(t, "Codex CLI", headers["originator"])
	require.Equal(t, "sess-123", headers["session_id"])
	_, exists = headers["x-codex-beta-features"]
	require.False(t, exists)

	upstreamReq := httptest.NewRequest(http.MethodPost, "https://example.com/v1/responses", nil)
	applyHeaderOverrideToRequest(upstreamReq, headers)
	require.Equal(t, "Codex CLI", upstreamReq.Header.Get("Originator"))
	require.Equal(t, "sess-123", upstreamReq.Header.Get("Session_id"))
	require.Empty(t, upstreamReq.Header.Get("X-Codex-Beta-Features"))
}

func TestToWebSocketURL(t *testing.T) {
	for input, want := range map[string]string{
		"https://api.openai.com/v1/responses":             "wss://api.openai.com/v1/responses",
		"http://127.0.0.1:3000/v1/responses":              "ws://127.0.0.1:3000/v1/responses",
		"wss://chatgpt.com/backend-api/codex/responses":   "wss://chatgpt.com/backend-api/codex/responses",
		"ws://127.0.0.1:3000/backend-api/codex/responses": "ws://127.0.0.1:3000/backend-api/codex/responses",
	} {
		assert.Equal(t, want, toWebSocketURL(input), input)
	}
}
