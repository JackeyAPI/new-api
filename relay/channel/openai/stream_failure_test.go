package openai

import (
	"net/http"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failureHandler func(*gin.Context, *relaycommon.RelayInfo, *http.Response) (*dto.Usage, *types.NewAPIError)

func configureStreamTestTimeout(t *testing.T) {
	t.Helper()
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
}

func TestStreamFailureNoPhantomCharge(t *testing.T) {
	configureStreamTestTimeout(t)
	for _, frame := range []string{
		`{"error":{"code":"content_filter","message":"private diagnostic"}}`,
		`{"type":"error","code":"content_filter","message":"private diagnostic"}`,
		`{"type":"error","error":{"type":"content_filter","message":"private diagnostic"}}`,
		`{"type":"response.error","error":{"code":"content_filter","message":"private diagnostic"}}`,
		`{"type":"response.failed","response":{"status":"failed","error":{"code":"content_filter","message":"private diagnostic"}}}`,
	} {
		for _, tc := range []struct {
			name          string
			handler       failureHandler
			wantHTTPError bool
		}{
			{"direct Chat", OaiStreamHandler, false},
			{"direct Responses", OaiResponsesStreamHandler, false},
			{"client Chat via Responses", OaiResponsesToChatStreamHandler, true},
			{"buffered Chat via Responses", OaiResponsesToChatBufferedStreamHandler, true},
			{"client Responses via Chat", OaiChatToResponsesStreamHandler, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, rec, resp, info := newResponsesChatTestContext(t, "data: "+frame+"\n\ndata: [DONE]\n\n", true)
				info.SetEstimatePromptTokens(287000)
				info.RelayMode = relayconstant.RelayModeChatCompletions
				info.OriginModelName = "gpt-6.2-astra"
				info.Request = &dto.GeneralOpenAIRequest{Messages: []dto.Message{{Role: "user", Content: "hello"}}}
				info.PlanAstraRecount(400000, 286990, 287000)
				info.ChannelSetting.ForceFormat = true
				usage, apiErr := tc.handler(c, info, resp)
				if tc.wantHTTPError {
					require.NotNil(t, apiErr)
					assert.True(t, types.IsSkipRetryError(apiErr))
					assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
					assert.NotContains(t, apiErr.Error(), "private diagnostic")
					assert.Nil(t, usage)
				} else {
					require.Nil(t, apiErr)
					require.NotNil(t, usage)
					assert.Zero(t, usage.TotalTokens)
					assert.Zero(t, usage.PromptTokens)
					assert.Contains(t, rec.Body.String(), "content_filter")
				}
				if tc.name == "client Responses via Chat" {
					assert.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.failed"))
				}
				assert.True(t, info.StreamStatus.ResponseFailed())
				assert.False(t, info.PromptRecounted())
				assert.True(t, info.UsageEvidence.ContentFilter)
				assert.Equal(t, "none", info.UsageEvidence.Source())
				assert.NotContains(t, rec.Body.String(), `"finish_reason":"stop"`)
				assert.NotContains(t, rec.Body.String(), "event: response.completed")
				assert.NotContains(t, rec.Body.String(), "[DONE]")
				log := service.GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 1, 0, 1)
				assert.NotContains(t, log.JSONString(), "private diagnostic")
				assert.False(t, service.RequestPolicy(c).Successful)
			})
		}
	}
}

func TestStreamFailureAfterStartPreservesDeliveredOutput(t *testing.T) {
	configureStreamTestTimeout(t)
	const (
		created      = "data: " + `{"type":"response.created","response":{"id":"resp_a","status":"in_progress"}}` + "\n\n"
		text         = "data: " + `{"type":"response.output_text.delta","delta":"hello world"}` + "\n\n"
		chat         = "data: " + `{"id":"chatcmpl_a","choices":[{"delta":{"content":"hello world"}}]}` + "\n\n"
		terminal     = "data: " + `{"type":"response.done","response":{"status":"failed","error":{"code":"server_error","message":"sensitive"},"usage":{"input_tokens":40,"output_tokens":2}}}` + "\n\n"
		chatTerminal = "data: " + `{"error":{"code":"server_error","message":"sensitive"},"usage":{"prompt_tokens":40,"completion_tokens":2}}` + "\n\n"
		errFrame     = "data: " + `{"type":"error","code":"server_error","message":"sensitive"}` + "\n\n"
	)
	for _, tc := range []struct {
		name         string
		handler      failureHandler
		body, source string
		wantInput    int
	}{
		{"metadata only", OaiResponsesToChatStreamHandler, created + errFrame, "none", 0},
		{"text Responses", OaiResponsesToChatStreamHandler, created + text + errFrame, "estimated_both", 84},
		{"text Chat", OaiStreamHandler, chat + errFrame, "estimated_both", 84},
		{"text converted Chat", OaiChatToResponsesStreamHandler, chat + errFrame, "estimated_both", 84},
		{"reported Responses", OaiResponsesToChatStreamHandler, created + text + terminal, "upstream", 40},
		{"output-only snapshot", OaiResponsesToChatStreamHandler, created + text + strings.Replace(terminal, `"input_tokens":40,`, "", 1), "partial", 0},
		{"reported Chat", OaiStreamHandler, chat + chatTerminal, "upstream", 40},
		{"reported converted Chat", OaiChatToResponsesStreamHandler, chat + chatTerminal, "upstream", 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec, resp, info := newResponsesChatTestContext(t, tc.body+"data: [DONE]\n\n", true)
			info.RelayMode = relayconstant.RelayModeChatCompletions
			info.SetEstimatePromptTokens(84)
			usage, err := tc.handler(c, info, resp)
			require.Nil(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, tc.source, info.UsageEvidence.Source())
			assert.Equal(t, tc.wantInput, usage.PromptTokens)
			if tc.source == "none" {
				assert.Zero(t, usage.CompletionTokens)
			} else if tc.source == "upstream" || tc.source == "partial" {
				assert.Equal(t, 2, usage.CompletionTokens)
				if usage.BillingUsage != nil {
					canonical, ok := usage.BillingUsage.CanonicalUsage()
					require.True(t, ok)
					assert.Equal(t, tc.wantInput, canonical.PromptTokens)
					assert.Equal(t, 2, canonical.CompletionTokens)
				}
			} else {
				assert.Positive(t, usage.CompletionTokens)
			}
			assert.True(t, info.StreamStatus.ResponseFailed())
			assert.Contains(t, rec.Body.String(), "server_error")
			assert.NotContains(t, rec.Body.String(), "sensitive")
			assert.NotContains(t, rec.Body.String(), `"finish_reason":"stop"`)
			assert.NotContains(t, rec.Body.String(), "event: response.completed")
			assert.NotContains(t, rec.Body.String(), "[DONE]")
			status, ok := common.GetContextKeyType[*relaycommon.StreamStatus](c, constant.ContextKeyResponseStreamStatus)
			assert.True(t, ok)
			assert.True(t, status.ResponseFailed())
		})
	}
}

func TestChatUsageSourceOnlyMarksPositiveFallback(t *testing.T) {
	configureStreamTestTimeout(t)
	for _, tc := range []struct {
		name    string
		handler failureHandler
		body    string
		prompt  int
		source  string
	}{
		{"zero estimate, reported output", OpenaiHandler, `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":11}}`, 0, "upstream"},
		{"zero estimate, missing input", OpenaiHandler, `{"choices":[],"usage":{"completion_tokens":11}}`, 0, "partial"},
		{"empty nonstream", OpenaiHandler, `{"choices":[]}`, 0, "none"},
		{"empty stream", OaiStreamHandler, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, 0, "none"},
		{"empty stream estimated input", OaiStreamHandler, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, 10, "estimated_input"},
		{"error in metadata", OaiStreamHandler, `{"metadata":{"error":{"code":"content_filter"}},"choices":[{"delta":{"content":"error"},"finish_reason":"stop"}]}`, 0, "estimated_output"},
		{"incomplete", OaiResponsesToChatStreamHandler, `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`, 10, "estimated_input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body
			isStream := strings.Contains(body, `"delta"`) || strings.Contains(body, "response.incomplete")
			if isStream {
				body = "data: " + body + "\n\ndata: [DONE]\n\n"
			}
			c, _, resp, info := newResponsesChatTestContext(t, body, isStream)
			info.SetEstimatePromptTokens(tc.prompt)
			info.RelayMode = relayconstant.RelayModeChatCompletions
			usage, err := tc.handler(c, info, resp)
			require.Nil(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, tc.source, info.UsageEvidence.Source())
			assert.False(t, info.StreamStatus.ResponseFailed())
			if strings.HasPrefix(tc.name, "zero estimate") {
				assert.Equal(t, 11, usage.CompletionTokens)
			}
		})
	}
}

func TestEvidenceCacheWriteAliases(t *testing.T) {
	for _, tc := range []struct {
		details string
		count   int
	}{
		{`{}`, -1},
		{`{"cached_creation_tokens":0}`, 0},
		{`{"cached_creation_tokens":11}`, 11},
		{`{"cache_creation_input_tokens":12}`, 12},
		{`{"cache_write_tokens":13}`, 13},
		{`{"cache_write_tokens":12,"cache_creation_input_tokens":14,"cached_creation_tokens":10,"cached_tokens":1}`, 14},
	} {
		t.Run(tc.details, func(t *testing.T) {
			var evidence relaycommon.UsageEvidence
			evidence.ObserveChat([]byte(`{"usage":{"prompt_tokens":19,"completion_tokens":2,"prompt_tokens_details":` + tc.details + `}}`))
			assert.Equal(t, tc.count, evidence.Write)
			raw := []byte(`{"usage":{"input_tokens":19,"output_tokens":2,"input_tokens_details":` + tc.details + `}}`)
			var res dto.OpenAIResponsesResponse
			require.NoError(t, common.Unmarshal(raw, &res))
			evidence.ObserveResponses(raw, false, &res)
			assert.Equal(t, tc.count, evidence.Write)
			evidence.ObserveResponses(nil, false, &res)
			if tc.count > 0 {
				assert.Equal(t, tc.count, evidence.Write)
			} else {
				assert.Equal(t, -1, evidence.Write)
			}
		})
	}
}

func TestNonStreamEmptyFailureNeverEstimates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		handler   failureHandler
		responses bool
	}{
		{"Chat", OpenaiHandler, false},
		{"Responses", OaiResponsesHandler, true},
		{"Chat via Responses", OaiResponsesToChatHandler, true},
		{"Responses via Chat", OaiChatToResponsesHandler, false},
	} {
		bodies := []string{
			`{"error":{"message":"private diagnostic"}}`,
			`{"error":{"code":"content_filter"},"choices":[{"message":{"role":"assistant","content":""}}],"usage":{"total_tokens":0}}`,
		}
		if tc.responses {
			bodies = append(bodies, `{"status":"failed","output":[{"type":"message","content":[]}]}`)
		}
		for _, body := range bodies {
			t.Run(tc.name, func(t *testing.T) {
				c, rec, resp, info := newResponsesChatTestContext(t, body, false)
				info.SetEstimatePromptTokens(287000)
				info.RelayMode = relayconstant.RelayModeChatCompletions
				info.OriginModelName = "gpt-6.2-astra"
				info.Request = &dto.GeneralOpenAIRequest{Messages: []dto.Message{{Role: "user", Content: "hello"}}}
				info.PlanAstraRecount(400000, 286990, 287000)
				usage, apiErr := tc.handler(c, info, resp)
				require.NotNil(t, apiErr)
				assert.Nil(t, usage)
				assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
				assert.True(t, types.IsSkipRetryError(apiErr))
				assert.NotContains(t, apiErr.Error(), "private diagnostic")
				assert.Empty(t, rec.Body.String())
				assert.False(t, info.PromptRecounted())
				assert.Equal(t, strings.Contains(body, "content_filter"), info.UsageEvidence.ContentFilter)
			})
		}
	}
}

func TestNonStreamEmptyFailurePreservesPartialAndUsage(t *testing.T) {
	info := &relaycommon.RelayInfo{}
	for _, body := range []string{
		`{"choices":[{"message":{"content":"ok"}}],"error":{"code":"failed"}}`,
		`{"error":{"message":"warning"},"usage":{"prompt_tokens":9}}`,
		`{"error":{}}`,
	} {
		var chat dto.OpenAITextResponse
		require.NoError(t, common.UnmarshalJsonStr(body, &chat))
		require.Nil(t, chatReplyError(info, &chat, http.StatusOK))
	}
	for _, body := range []string{
		`{"status":"failed","output":[{"type":"function_call","name":"f"}]}`,
		`{"status":"failed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`,
		`{"status":"failed","usage":{"input_tokens":9}}`,
		`{"status":"incomplete","error":null}`,
	} {
		var r dto.OpenAIResponsesResponse
		require.NoError(t, common.UnmarshalJsonStr(body, &r))
		require.Nil(t, responsesReplyError(info, &r, http.StatusOK))
	}
}

// Observe the point at which the gateway has obtained the fallback
// tokenizer and starts reconstructing the prompt.
type checkedRecount struct {
	dto.Request
	check func()
}

func (r checkedRecount) GetTokenCountMeta() *types.TokenCountMeta {
	r.check()
	return &types.TokenCountMeta{CombineText: "hello"}
}

func TestOpenAIStreamMissingTerminalReconciliation(t *testing.T) {
	configureStreamTestTimeout(t)
	const (
		created = "data: " + `{"type":"response.created","response":{"id":"resp_review","status":"in_progress"}}` + "\n\n"
		delta   = "data: " + `{"type":"response.output_text.delta","delta":"sensitive response"}` + "\n\n"
		role    = "data: " + `{"id":"resp_review","choices":[{"delta":{"role":"assistant"}}]}` + "\n\n"
		chat    = "data: " + `{"choices":[{"delta":{"content":"sensitive response"}}]}` + "\n\n"
	)
	for _, tc := range []struct {
		name        string
		handler     failureHandler
		start, text string
	}{
		{"native Responses", OaiResponsesStreamHandler, created, delta},
		{"Chat via Responses", OaiResponsesToChatStreamHandler, created, delta},
		{"native Chat", OaiStreamHandler, role, chat},
		{"Responses via Chat", OaiChatToResponsesStreamHandler, role, chat},
	} {
		t.Run(tc.name+"/notify before recount", func(t *testing.T) {
			c, rec, resp, info := newResponsesChatTestContext(t, tc.start+tc.text, true)
			info.RelayMode = relayconstant.RelayModeChatCompletions
			info.OriginModelName = "gpt-6.2-astra"
			info.SetEstimatePromptTokens(71)
			checks := 0
			info.Request = checkedRecount{Request: &dto.OpenAIResponsesRequest{}, check: func() {
				checks++
				assert.Contains(t, rec.Body.String(), "upstream_stream_truncated")
				assert.True(t, rec.Flushed)
			}}
			info.PlanInputRecount(5, 71, 71, true)
			usage, err := tc.handler(c, info, resp)
			require.Nil(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, 1, checks)
			assert.True(t, info.PromptRecounted())
			assert.Equal(t, 1, usage.PromptTokens)
			if tc.name == "Responses via Chat" {
				// The converter emits both the error and the failed terminal.
				assert.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.failed"))
				assert.Equal(t, 1, strings.Count(rec.Body.String(), "event: error"))
			} else {
				assert.Equal(t, 1, strings.Count(rec.Body.String(), `"code":"upstream_stream_truncated"`))
			}
			assert.NotContains(t, rec.Body.String(), "[DONE]")
		})
		for _, stream := range []struct {
			name, body, reason, source string
			frames, prompt             int
		}{
			{"zero frames", "", "upstream_empty", "none", 0, 0},
			{"metadata only", tc.start, "upstream_empty", "none", 1, 0},
			{"partial output", tc.start + tc.text, "upstream_truncated", "estimated_both", 2, 47},
		} {
			t.Run(tc.name+"/"+stream.name, func(t *testing.T) {
				c, rec, resp, info := newResponsesChatTestContext(t, stream.body, true)
				info.RelayMode = relayconstant.RelayModeChatCompletions
				info.SetEstimatePromptTokens(47)
				info.ReceivedResponseCount = 23 // a previous attempt cannot prove output
				usage, err := tc.handler(c, info, resp)
				require.Nil(t, err)
				require.NotNil(t, usage)
				assert.Equal(t, stream.prompt, usage.PromptTokens)
				assert.Equal(t, stream.prompt > 0, usage.CompletionTokens > 0)
				assert.Equal(t, stream.prompt+usage.CompletionTokens, usage.TotalTokens)
				assert.Contains(t, rec.Body.String(), "upstream_stream_truncated")
				assert.NotContains(t, rec.Body.String(), "response.completed")
				assert.NotContains(t, rec.Body.String(), `"finish_reason":"stop"`)
				assert.NotContains(t, rec.Body.String(), "[DONE]")
				other := service.GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 1, 0, 1)
				metadata := other.Snapshot()
				admin := metadata["admin_info"].(map[string]any)
				assert.Equal(t, stream.source, admin["usage_source"])
				assert.Contains(t, admin, "upstream_usage")
				assert.Nil(t, admin["upstream_usage"])
				if stream.frames > 0 {
					assert.Equal(t, "resp_review", admin["response_id"])
				}
				assert.Equal(t, map[string]any{
					"reason": stream.reason, "frames": stream.frames, "prompt_estimate": 47, "output_observed": stream.prompt > 0,
					"input_estimated": stream.prompt > 0, "output_estimated": stream.prompt > 0,
					"end_reason": "eof", "response_status": "failed",
				}, admin["usage_review"])
				assert.NotContains(t, metadata, "usage_review")
				assert.False(t, service.RequestPolicy(c).Successful)
				assert.NotContains(t, other.JSONString(), "sensitive response")
			})
		}
	}
}

func TestBufferedResponsesTruncationNeverSynthesizesSuccess(t *testing.T) {
	const start = "data: " + `{"type":"response.created","response":{"id":"resp_review"}}` + "\n\n"
	for _, tc := range []struct {
		name, body string
		output     bool
	}{
		{"missing terminal", start, false},
		{"broken frame", start + "data: sensitive response\n\n", false},
		{"partial output", start + "data: " + `{"type":"response.output_text.delta","delta":"sensitive response"}` + "\n\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec, resp, info := newResponsesChatTestContext(t, tc.body, false)
			info.SetEstimatePromptTokens(12345)
			usage, err := OaiResponsesToChatBufferedStreamHandler(c, info, resp)
			require.NotNil(t, err)
			assert.Equal(t, http.StatusBadGateway, err.StatusCode)
			assert.False(t, types.IsSkipRetryError(err))
			assert.Nil(t, usage)
			assert.False(t, c.Writer.Written())
			assert.Empty(t, rec.Body.String())
			assert.NotContains(t, err.Error(), "sensitive response")
			require.NotNil(t, info.UsageEvidence.Review)
			assert.Equal(t, tc.output, info.UsageEvidence.Review.OutputObserved)
			assert.Equal(t, "resp_review", info.UsageEvidence.ResponseID)
			assert.True(t, info.StreamStatus.ResponseFailed())
		})
	}
}
