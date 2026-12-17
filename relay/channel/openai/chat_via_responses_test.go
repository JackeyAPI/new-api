package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newResponsesChatTestContext(t testing.TB, body string, isStream bool) (*gin.Context, *httptest.ResponseRecorder, *http.Response, *relaycommon.RelayInfo) {
	t.Helper()

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set(common.RequestIdKey, "responses-test")

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
	}
	info := &relaycommon.RelayInfo{
		ChannelMeta:        &relaycommon.ChannelMeta{UpstreamModelName: "gpt-test"},
		IsStream:           isStream,
		RelayFormat:        types.RelayFormatOpenAI,
		ShouldIncludeUsage: true,
		DisablePing:        true,
	}
	return c, recorder, resp, info
}

func TestChatUsageEvidenceBeforeFallback(t *testing.T) {
	body := `{"id":"chatcmpl_partial","choices":[{"finish_reason":"length","message":{"role":"assistant","content":"refusal","refusal":null}}],"usage":{"prompt_tokens":0,"completion_tokens":11}}`
	c, recorder, resp, info := newResponsesChatTestContext(t, body, false)
	info.SetEstimatePromptTokens(70)
	usage, err := OpenaiHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	assert.Equal(t, 70, usage.PromptTokens)
	assert.Equal(t, 11, usage.CompletionTokens)
	assert.Contains(t, recorder.Body.String(), `"completion_tokens":11`)
	log := service.GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 1, 0, 1).Snapshot()
	admin, ok := log["admin_info"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "estimated_input", admin["usage_source"])
	assert.NotContains(t, admin, "refusal")
	assert.Equal(t, "length", info.UsageEvidence.IncompleteReason)
}

func TestChatStreamEvidenceUsesUpstreamFrameWithoutSavingRefusalBody(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	body := strings.Join([]string{
		`data: {"id":"chatcmpl_refusal","choices":[{"delta":{"refusal":"private-refusal-body"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"content_filter"}],"usage":{"prompt_tokens":50,"completion_tokens":2,"total_tokens":52}}`,
		`data: {"choices":[]}`,
		`data: [DONE]`,
		``,
	}, "\n")
	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
	info.RelayMode = relayconstant.RelayModeChatCompletions
	usage, err := OaiStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	assert.Equal(t, 52, usage.TotalTokens)
	assert.Contains(t, recorder.Body.String(), "private-refusal-body")
	assert.Equal(t, "chatcmpl_refusal", info.UsageEvidence.ResponseID)
	log := service.GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 1, 0, 1)
	admin, ok := log.Snapshot()["admin_info"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "upstream", admin["usage_source"])
	assert.Equal(t, true, admin["refusal"])
	assert.Equal(t, true, admin["content_filter"])
	assert.NotContains(t, log.JSONString(), "private-refusal-body")
}

func TestOaiResponsesToChatStreamHandlerConvertsSSEOrderAndUsage(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	body := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-test","created_at":1710000000}}`,
		`data: {"type":"response.output_text.delta","delta":"hello"}`,
		`data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup"}}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"q\":\"x\"}"}`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)

	usage, err := OaiResponsesToChatStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	require.Equal(t, 2, usage.PromptTokens)
	require.Equal(t, 3, usage.CompletionTokens)
	require.Equal(t, 5, usage.TotalTokens)
	assert.Equal(t, "resp_1", info.UsageEvidence.ResponseID)
	assert.Equal(t, "upstream", info.UsageEvidence.Source())

	got := recorder.Body.String()
	require.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	require.Contains(t, got, `"role":"assistant"`)
	require.Contains(t, got, `"content":"hello"`)
	require.Contains(t, got, `"name":"lookup"`)
	require.Contains(t, got, `"arguments":"{\"q\":\"x\"}"`)
	require.Contains(t, got, `"finish_reason":"tool_calls"`)
	require.Contains(t, got, `"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5`)
	require.Contains(t, got, `data: [DONE]`)
	requireOrderedSubstrings(t, got,
		`"role":"assistant"`,
		`"content":"hello"`,
		`"name":"lookup"`,
		`"arguments":"{\"q\":\"x\"}"`,
		`"finish_reason":"tool_calls"`,
		`"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5`,
		`data: [DONE]`,
	)
}

func TestOaiResponsesToChatStreamHandlerConvertsClaudeSSETerminalsAndUsage(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	body := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-test","created_at":1710000000}}`,
		`data: {"type":"response.output_text.delta","delta":"hello"}`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
	info.RelayFormat = types.RelayFormatClaude

	usage, err := OaiResponsesToChatStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	assert.Equal(t, 2, usage.PromptTokens)
	assert.Equal(t, 3, usage.CompletionTokens)
	assert.Equal(t, 5, usage.TotalTokens)

	got := recorder.Body.String()
	assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	assert.Equal(t, 1, strings.Count(got, "event: message_start\n"))
	assert.Equal(t, 1, strings.Count(got, "event: content_block_stop\n"))
	assert.Equal(t, 1, strings.Count(got, "event: message_delta\n"))
	assert.Equal(t, 1, strings.Count(got, "event: message_stop\n"))

	messageDeltaFrame := ""
	for frame := range strings.SplitSeq(got, "\n\n") {
		if strings.HasPrefix(frame, "event: message_delta\n") {
			messageDeltaFrame = frame
			break
		}
	}
	require.NotEmpty(t, messageDeltaFrame)
	assert.Contains(t, messageDeltaFrame, `"type":"message_delta"`)
	assert.Contains(t, messageDeltaFrame, `"stop_reason":"end_turn"`)
	assert.Contains(t, messageDeltaFrame, `"input_tokens":2`)
	assert.Contains(t, messageDeltaFrame, `"output_tokens":3`)
	requireOrderedSubstrings(t, got,
		"event: message_start\n",
		"event: content_block_stop\n",
		"event: message_delta\n",
		"event: message_stop\n",
	)
}

func TestOaiResponsesToChatBufferedStreamHandlerReturnsJSONFromSSE(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	body := strings.Join([]string{
		`data: {"type":"response.output_text.delta","delta":"buffered text"}`,
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup"}}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"q\":\"x\"}"}`,
		`data: {"type":"response.done","response":{"model":"gpt-test","status":"completed","usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, false)

	usage, err := OaiResponsesToChatBufferedStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	require.Equal(t, 3, usage.TotalTokens)

	got := recorder.Body.String()
	require.NotContains(t, got, `data:`)
	require.Contains(t, got, `"object":"chat.completion"`)
	require.Contains(t, got, `"content":"buffered text"`)
	require.Contains(t, got, `"name":"lookup"`)
	require.Contains(t, got, `"arguments":"{\"q\":\"x\"}"`)
	require.Contains(t, got, `"finish_reason":"tool_calls"`)
}

func TestOaiResponsesToChatBufferedStreamHandlerPreservesInterleavedClaudeContent(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	body := strings.Join([]string{
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`,
		`data: {"type":"response.reasoning_summary_text.delta","output_index":0,"item_id":"rs_1","delta":"**Planning file inspection**"}`,
		`data: {"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","content":[]}}`,
		`data: {"type":"response.output_text.delta","output_index":1,"item_id":"msg_1","delta":"I’ll inspect the starter repository."}`,
		`data: {"type":"response.output_item.added","output_index":2,"item":{"type":"reasoning","id":"rs_2","summary":[]}}`,
		`data: {"type":"response.reasoning_summary_text.delta","output_index":2,"item_id":"rs_2","delta":"**Clarifying environment task requirements**"}`,
		`data: {"type":"response.output_item.added","output_index":3,"item":{"type":"message","id":"msg_2","role":"assistant","content":[]}}`,
		`data: {"type":"response.output_text.delta","output_index":3,"item_id":"msg_2","delta":"What would you like me to build?"}`,
		`data: {"type":"response.done","response":{"id":"resp_1","model":"gpt-test","status":"completed","usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, false)
	info.RelayFormat = types.RelayFormatClaude

	usage, apiErr := OaiResponsesToChatBufferedStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	assert.Equal(t, 3, usage.TotalTokens)

	var claudeResponse dto.ClaudeResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &claudeResponse))
	require.Len(t, claudeResponse.Content, 4)
	assert.Equal(t, []string{"thinking", "text", "thinking", "text"}, []string{
		claudeResponse.Content[0].Type,
		claudeResponse.Content[1].Type,
		claudeResponse.Content[2].Type,
		claudeResponse.Content[3].Type,
	})
	require.NotNil(t, claudeResponse.Content[0].Thinking)
	require.NotNil(t, claudeResponse.Content[2].Thinking)
	assert.Equal(t, "**Planning file inspection**", *claudeResponse.Content[0].Thinking)
	assert.Equal(t, "I’ll inspect the starter repository.", claudeResponse.Content[1].GetText())
	assert.Equal(t, "**Clarifying environment task requirements**", *claudeResponse.Content[2].Thinking)
	assert.Equal(t, "What would you like me to build?", claudeResponse.Content[3].GetText())
}

func TestOaiChatToResponsesStreamHandlerConvertsSSEOrderAndUsage(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	body := strings.Join([]string{
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup"}}]},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":\"x\"}"}}]},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	usage, err := OaiChatToResponsesStreamHandler(c, info, resp)
	require.Nil(t, err)
	require.NotNil(t, usage)
	require.Equal(t, 2, usage.PromptTokens)
	require.Equal(t, 3, usage.CompletionTokens)
	require.Equal(t, 5, usage.TotalTokens)

	got := recorder.Body.String()
	require.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	require.Contains(t, got, `event: response.created`)
	require.Contains(t, got, `event: response.output_text.delta`)
	require.Contains(t, got, `"delta":"hello"`)
	require.Contains(t, got, `event: response.function_call_arguments.delta`)
	require.Contains(t, got, `"delta":"{\"q\":\"x\"}"`)
	require.Contains(t, got, `event: response.completed`)
	require.Contains(t, got, `"input_tokens":2`)
	require.Contains(t, got, `"output_tokens":3`)
	requireOrderedSubstrings(t, got,
		`event: response.created`,
		`event: response.output_item.added`,
		`event: response.output_text.delta`,
		`event: response.output_item.added`,
		`event: response.function_call_arguments.delta`,
		`event: response.output_text.done`,
		`event: response.function_call_arguments.done`,
		`event: response.completed`,
	)
}

func TestOaiChatToResponsesStreamHandlerRestoresCodexCustomToolCall(t *testing.T) {
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	t.Cleanup(func() { gin.SetMode(oldMode) })

	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	body := strings.Join([]string{
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_exec","type":"function","function":{"name":"exec","arguments":"{\"input\":"}}]},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls -la\"}"}}]},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: [DONE]`,
		``,
	}, "\n")

	c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	tools, marshalErr := common.Marshal([]map[string]any{
		{"type": "custom", "name": "exec", "description": "Run a shell command", "format": map[string]any{"type": "text"}},
	})
	require.NoError(t, marshalErr)
	converted, convertErr := service.ConvertRequestByID(c, info, relayconvert.ConverterOpenAIResponsesToOpenAIChat, &dto.OpenAIResponsesRequest{
		Model: "gpt-test",
		Input: []byte(`"list files"`),
		Tools: tools,
	})
	require.NoError(t, convertErr)
	chatRequest, ok := converted.Value.(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	require.Len(t, chatRequest.Tools, 1)
	assert.Equal(t, "function", chatRequest.Tools[0].Type)
	assert.Equal(t, "exec", chatRequest.Tools[0].Function.Name)

	_, err := OaiChatToResponsesStreamHandler(c, info, resp)
	require.Nil(t, err)
	assert.Equal(t, "chatcmpl_1", info.UsageEvidence.ResponseID)
	assert.Equal(t, "estimated_output", info.UsageEvidence.Source())

	got := recorder.Body.String()
	assert.NotContains(t, got, `event: response.function_call_arguments`)
	assert.Contains(t, got, `"delta":"ls -la"`)
	assert.Contains(t, got, `"input":"ls -la"`)
	requireOrderedSubstrings(t, got,
		`event: response.output_item.added`,
		`"type":"custom_tool_call"`,
		`event: response.custom_tool_call_input.delta`,
		`event: response.custom_tool_call_input.done`,
		`event: response.output_item.done`,
		`event: response.completed`,
		`"type":"custom_tool_call"`,
	)
}

func requireOrderedSubstrings(t *testing.T, s string, parts ...string) {
	t.Helper()

	offset := 0
	for _, part := range parts {
		idx := strings.Index(s[offset:], part)
		require.NotEqualf(t, -1, idx, "missing %q after byte offset %d", part, offset)
		offset += idx + len(part)
	}
}

func TestResponsesReconciliationConvertedError(t *testing.T) {
	for _, eventType := range []string{"response.error", "error"} {
		t.Run(eventType, func(t *testing.T) {
			const frame = `{"response":{"id":"mGk_LiVe_fixture","usage":{"input_tokens":70,"output_tokens":0,"input_tokens_details":{"cached_tokens":50}}}}`
			var event dto.ResponsesStreamResponse
			require.NoError(t, common.UnmarshalJsonStr(frame, &event))
			event.Type = eventType
			c, _, resp, info := newResponsesChatTestContext(t, "", true)
			defer resp.Body.Close()
			observeConvertedResponse(info, &event, frame)
			other := service.GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 1, 0, 1)
			admin := other.Snapshot()["admin_info"].(map[string]any)
			assert.NotContains(t, other.JSONString(), "mGk_LiVe_fixture")
			assert.Equal(t, map[string]any{"input_tokens": 70, "output_tokens": 0, "cached_tokens": 50, "cache_write_tokens": nil}, admin["upstream_usage"])
		})
	}
}

func TestBufferedResponsesDisconnectAndStall(t *testing.T) {
	configureStreamTestTimeout(t)
	for _, tc := range []struct {
		name             string
		cancel, complete bool
		end              relaycommon.StreamEndReason
	}{
		{"idle", false, false, relaycommon.StreamEndReasonTimeout},
		{"cancel", true, false, relaycommon.StreamEndReasonClientGone},
		{"final usage", true, true, relaycommon.StreamEndReasonDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, _, resp, info := newResponsesChatTestContext(t, "", false)
				ctx, cancel := context.WithCancel(c.Request.Context())
				defer cancel()
				c.Request = c.Request.WithContext(ctx)
				reader, writer := io.Pipe()
				defer writer.Close()
				resp.Body = reader
				done := make(chan struct{})
				go func() {
					defer close(done)
					u, err := OaiResponsesToChatBufferedStreamHandler(c, info, resp)
					if tc.complete {
						assert.Nil(t, err)
						if assert.NotNil(t, u) {
							assert.Equal(t, 37, u.TotalTokens)
						}
					} else {
						assert.Nil(t, u)
						assert.NotNil(t, err)
					}
				}()
				_, err := io.WriteString(writer, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")
				require.NoError(t, err)
				synctest.Wait()
				limit := 31 * time.Second
				if tc.cancel {
					cancel()
					limit = 3 * time.Second
				}
				if tc.complete {
					<-time.After(100 * time.Millisecond)
					_, err = io.WriteString(writer, "data: {\"type\":\"response.done\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":35,\"output_tokens\":2,\"total_tokens\":37}}}\n\n")
					require.NoError(t, err)
				}
				select {
				case <-done:
					require.Equal(t, tc.end, info.StreamStatus.EndReason)
					require.Equal(t, tc.complete, info.UsageEvidence.HasUsage)
					if tc.complete {
						require.Equal(t, 35, info.UsageEvidence.Input)
						require.Equal(t, 2, info.UsageEvidence.Output)
					}
				case <-time.After(limit):
					t.Fatal("buffered upstream reader did not stop")
				}
			})
		})
	}
}
func TestResponsesThroughChatToolUsage(t *testing.T) {
	orig := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = orig })
	const image = `{"id":"img","type":"image_generation_call","status":"completed","result":"b64bytes"}`
	const search = `{"id":"ws","type":"web_search_call","status":"completed"}`
	const file = `{"id":"fs","type":"file_search_call","status":"completed"}`
	const response = `{"id":"resp_123","status":"completed","model":"gpt-5","tool_usage":{"web_search":{"num_requests":3}},"output":[` + search + `,` + image + `,` + file + `,{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":8,"output_tokens":1,"total_tokens":9}}`
	const events = "data: " + `{"type":"response.output_item.done","output_index":0,"item":` + search + `}` + "\n\ndata: " + `{"type":"response.output_item.done","output_index":1,"item":` + image + `}` + "\n\ndata: " + `{"type":"response.completed","response":` + response + `}` + "\n\n"
	for _, format := range []types.RelayFormat{types.RelayFormatOpenAI, types.RelayFormatClaude} {
		for _, test := range []struct {
			name, body string
			handler    func(*gin.Context, *relaycommon.RelayInfo, *http.Response) (*dto.Usage, *types.NewAPIError)
		}{{"json", response, OaiResponsesToChatHandler}, {"stream", events, OaiResponsesToChatStreamHandler}, {"buffered", events, OaiResponsesToChatBufferedStreamHandler}} {
			t.Run(string(format)+"/"+test.name, func(t *testing.T) {
				c, _, resp, info := newResponsesChatTestContext(t, test.body, test.name == "stream")
				info.ChannelType = constant.ChannelTypeAzure
				info.RelayFormat = format
				info.RelayMode = relayconstant.RelayModeChatCompletions
				adaptor := &Adaptor{}
				adaptor.Init(info)
				info.RelayMode = relayconstant.RelayModeResponses
				_, convertErr := adaptor.ConvertOpenAIResponsesRequest(c, info, dto.OpenAIResponsesRequest{Model: info.UpstreamModelName})
				require.NoError(t, convertErr)
				usage, err := test.handler(c, info, resp)
				require.Nil(t, err)
				require.NotNil(t, usage)
				require.Equal(t, 9, usage.TotalTokens)
				require.NotNil(t, info.ResponsesUsageInfo)
				tools := info.ResponsesUsageInfo.BuiltInTools
				for name, count := range map[string]int{"bing_web_search": 3, dto.BuildInToolWebSearchPreview: 0, dto.BuildInToolFileSearch: 1, dto.BuildInToolImageGeneration: 1} {
					require.Contains(t, tools, name)
					require.Equal(t, count, tools[name].CallCount, name)
				}
			})
		}
	}
}

func TestChatPartialUsageAndToolFallback(t *testing.T) {
	for _, tc := range []struct {
		usage  string
		output int
	}{
		{`{"prompt_tokens":77}`, -1},
		{`{"prompt_tokens":77,"completion_tokens":0,"total_tokens":77}`, 0},
		{`{"prompt_tokens":77,"completion_tokens":11,"total_tokens":88}`, 11},
	} {
		body := `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"call","type":"function","function":{"name":"lookup","arguments":"{\"key\":\"hello\"}"}}]}}],"usage":` + tc.usage + "}"
		c, _, resp, info := newResponsesChatTestContext(t, body, false)
		info.OriginModelName = "gpt-6.2-astra"
		info.UpstreamModelName = "deployment-id"
		usage, err := OpenaiHandler(c, info, resp)
		require.Nil(t, err)
		require.Equal(t, 77, usage.PromptTokens)
		require.Equal(t, tc.output < 0, info.UsageEvidence.EstimatedOutput)
		if tc.output < 0 {
			require.Positive(t, usage.CompletionTokens)
		} else {
			require.Equal(t, tc.output, usage.CompletionTokens)
		}
		require.Equal(t, 77+usage.CompletionTokens, usage.TotalTokens)
	}
}

func TestAudioStreamTokenDetails(t *testing.T) {
	orig := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = orig })
	c, _, resp, info := newResponsesChatTestContext(t, "data: "+`{"type":"speech.audio.done","usage":{"input_tokens":8,"output_tokens":13,"total_tokens":21}}`+"\n\ndata: [DONE]\n\n", true)
	usage := OpenaiTTSHandler(c, resp, info)
	require.Equal(t, 8, usage.PromptTokensDetails.TextTokens)
	require.Equal(t, 13, usage.CompletionTokenDetails.AudioTokens)
	require.Equal(t, 21, usage.TotalTokens)
}

func TestGeminiToAzureURL(t *testing.T) {
	_, _, _, info := newResponsesChatTestContext(t, "", true)
	info.RelayFormat = types.RelayFormatGemini
	info.ChannelType = constant.ChannelTypeAzure
	info.ApiVersion = "test"
	info.ChannelBaseUrl = "https://endpoint.example"
	info.RequestURLPath = "/v1beta/models/gemini:streamGenerateContent?alt=sse"
	got, err := (&Adaptor{}).GetRequestURL(info)
	require.NoError(t, err)
	require.Equal(t, "https://endpoint.example/openai/deployments/gpt-test/chat/completions?api-version=test", got)
}

func BenchmarkOpenAIChatSSEFrames(b *testing.B) {
	timeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	b.Cleanup(func() { constant.StreamingTimeout = timeout })
	body := strings.Repeat("data: "+`{"id":"chatcmpl-example","model":"gpt-6.2-astra","choices":[{"index":0,"delta":{"content":"hello world"}}],"custom":"preserve"}`+"\n\n", 128) + "data: " + `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":256,"total_tokens":266}}` + "\n\ndata: [DONE]\n\n"
	b.ReportAllocs()
	for b.Loop() {
		c, _, resp, info := newResponsesChatTestContext(b, body, true)
		info.RelayMode = relayconstant.RelayModeChatCompletions
		usage, err := OaiStreamHandler(c, info, resp)
		if err != nil || usage.TotalTokens != 266 {
			b.Fatal("invalid SSE result")
		}
	}
}
