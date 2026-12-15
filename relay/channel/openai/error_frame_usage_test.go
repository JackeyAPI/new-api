package openai

import (
	"strings"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatStreamEmptyErrorIsHealthy(t *testing.T) {
	configureStreamTestTimeout(t)
	for _, shell := range []string{
		`null`, `""`, `"  "`, `{}`, `{"code":null,"type":"","message":""}`, `{"code":" ","type":null,"message":"\t\n"}`,
	} {
		for _, tc := range []struct {
			name    string
			handler failureHandler
		}{{"native", OaiStreamHandler}, {"converted", OaiChatToResponsesStreamHandler}} {
			t.Run(tc.name+"/"+shell, func(t *testing.T) {
				body := "data: " + `{"choices":[{"delta":{"content":"hello"}}],"error":` + shell + "}\n\n" +
					"data: " + `{"choices":[{"finish_reason":"stop","delta":{}}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}` + "\n\ndata: [DONE]\n\n"
				c, rec, resp, info := newResponsesChatTestContext(t, body, true)
				info.RelayMode = relayconstant.RelayModeChatCompletions
				u, err := tc.handler(c, info, resp)
				require.Nil(t, err)
				require.NotNil(t, u)
				assert.False(t, info.StreamStatus.ResponseFailed())
				assert.False(t, info.UsageEvidence.ErrorFrame)
				assert.Contains(t, rec.Body.String(), "hello")
				assert.NotContains(t, rec.Body.String(), "response.failed")
				assert.Equal(t, 11, u.TotalTokens)
			})
		}
	}
	for _, frame := range []string{
		`{"error":{"code":429,"type":null,"message":""}}`,
		`{"error":{"code":0}}`,
		`{"error":{"message":"failure"}}`,
		`{"error":{"type":"server_error"}}`,
		`{"error":"upstream is unavailable"}`,
		`{"type":"error","error":{"code":null,"type":"","message":""}}`,
		`{"type":"response.failed","response":{"error":{}}}`,
	} {
		info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus()}
		require.NotNil(t, chatStreamFailure(info, frame), frame)
		assert.True(t, info.StreamStatus.ResponseFailed(), frame)
	}
}

func TestStandaloneErrorUsageEvidence(t *testing.T) {
	configureStreamTestTimeout(t)
	const (
		chatError       = `{"error":{"code":"server_error","message":"private diagnostic"},"usage":{"prompt_tokens":40,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":10,"cache_write_tokens":0}}}`
		responsesUsage  = `{"input_tokens":40,"output_tokens":2,"input_tokens_details":{"cached_tokens":10,"cache_write_tokens":0}}`
		flatError       = `{"type":"error","code":"server_error","usage":` + responsesUsage + "}"
		nestedError     = `{"type":"response.error","response":{"usage":` + responsesUsage + `},"usage":{"input_tokens":999,"output_tokens":99}}`
		chatRole        = `{"choices":[{"delta":{"role":"assistant","content":""}}]}`
		created         = `{"type":"response.created","response":{"status":"in_progress"}}`
		chatEarlier     = `{"choices":[],"usage":{"prompt_tokens":17,"completion_tokens":1,"total_tokens":18}}`
		chatMetadata    = `{"choices":[],"usage":{}}`
		responseEarlier = `{"type":"response.incomplete","response":{"status":"incomplete","usage":{"input_tokens":17,"output_tokens":1}}}`
		chatReasoning   = `{"choices":[{"delta":{"reasoning_content":"thought"}}]}`
		chatTool        = `{"choices":[{"delta":{"tool_calls":[{"id":"call_A","index":0,"type":"function","function":{"name":"get_time","arguments":""}}]}}]}`
	)
	for _, tc := range []struct {
		name    string
		handler failureHandler
		frames  []string
		in, out int
	}{
		{"Chat alone", OaiStreamHandler, []string{chatError}, 0, 0},
		{"Chat role", OaiStreamHandler, []string{chatRole, chatError}, 0, 0},
		{"converted Chat alone", OaiChatToResponsesStreamHandler, []string{chatError}, 0, 0},
		{"converted Chat role", OaiChatToResponsesStreamHandler, []string{chatRole, chatError}, 0, 0},
		{"native Responses flat", OaiResponsesStreamHandler, []string{flatError}, 0, 0},
		{"native Responses nested", OaiResponsesStreamHandler, []string{created, nestedError}, 0, 0},
		{"converted Responses flat", OaiResponsesToChatStreamHandler, []string{created, flatError}, 0, 0},
		{"converted Responses nested", OaiResponsesToChatStreamHandler, []string{created, nestedError}, 0, 0},
		{"Chat earlier", OaiStreamHandler, []string{chatEarlier, chatMetadata, chatError}, 17, 1},
		{"converted Chat earlier", OaiChatToResponsesStreamHandler, []string{chatEarlier, chatMetadata, chatError}, 17, 1},
		{"Responses earlier", OaiResponsesStreamHandler, []string{responseEarlier, flatError}, 17, 1},
		{"converted Responses earlier", OaiResponsesToChatStreamHandler, []string{responseEarlier, nestedError}, 17, 1},
		{"Chat reasoning", OaiStreamHandler, []string{chatReasoning, chatError}, 40, 2},
		{"converted Chat reasoning", OaiChatToResponsesStreamHandler, []string{chatReasoning, chatError}, 40, 2},
		{"Chat tool", OaiStreamHandler, []string{chatTool, chatError}, 40, 2},
		{"converted Chat tool", OaiChatToResponsesStreamHandler, []string{chatTool, chatError}, 40, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := "data: " + strings.Join(tc.frames, "\n\ndata: ") + "\n\ndata: [DONE]\n\n"
			c, _, resp, info := newResponsesChatTestContext(t, body, true)
			info.RelayMode = relayconstant.RelayModeChatCompletions
			info.OriginModelName = "gpt-6.2-astra"
			info.SetEstimatePromptTokens(290000)
			info.Request = &dto.GeneralOpenAIRequest{Messages: []dto.Message{{Role: "user", Content: "hello"}}}
			info.PlanAstraRecount(400000, 289994, 290000)
			u, err := tc.handler(c, info, resp)
			require.Nil(t, err)
			require.NotNil(t, u)
			assert.Equal(t, tc.in, u.PromptTokens)
			assert.Equal(t, tc.out, u.CompletionTokens)
			if tc.in == 0 {
				assert.Zero(t, u.TotalTokens)
				assert.Zero(t, u.PromptTokensDetails.CachedTokens)
				assert.Nil(t, u.BillingUsage)
			}
			if u.BillingUsage != nil {
				actual, ok := u.BillingUsage.CanonicalUsage()
				require.True(t, ok)
				assert.Equal(t, tc.in, actual.PromptTokens)
				assert.Equal(t, tc.out, actual.CompletionTokens)
			}
			assert.True(t, info.StreamStatus.ResponseFailed())
			assert.False(t, info.PromptRecounted())
			assert.True(t, info.UsageEvidence.ErrorFrame)
			other := service.GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 1, 0, 1)
			admin := other.Snapshot()["admin_info"].(map[string]any)
			assert.Equal(t, true, admin["usage_on_error_frame"])
			assert.Equal(t, map[string]any{"input_tokens": 40, "output_tokens": 2, "cached_tokens": 10, "cache_write_tokens": 0}, admin["upstream_usage"])
			assert.NotContains(t, other.JSONString(), "private diagnostic")
		})
	}
}

func TestResponsesFailedTerminalVsStandalone(t *testing.T) {
	configureStreamTestTimeout(t)
	const (
		created    = `{"type":"response.created","response":{"status":"in_progress"}}`
		standalone = `{"type":"error","code":"server_error"}`
		usage      = `"usage":{"input_tokens":17,"output_tokens":1,"total_tokens":18}`
		incomplete = `{"type":"response.incomplete","response":{"status":"incomplete",` + usage + `}}`
		failed     = `{"type":"response.failed","response":{"status":"failed",` + usage + `}}`
	)
	for _, tc := range []struct {
		name    string
		handler failureHandler
	}{
		{"native", OaiResponsesStreamHandler},
		{"converted", OaiResponsesToChatStreamHandler},
	} {
		for _, frames := range [][]string{{created, failed}, {incomplete, standalone}} {
			t.Run(tc.name, func(t *testing.T) {
				c, _, resp, info := newResponsesChatTestContext(t, "data: "+strings.Join(frames, "\n\ndata: ")+"\n\n", true)
				info.SetEstimatePromptTokens(500)
				u, err := tc.handler(c, info, resp)
				require.Nil(t, err)
				require.NotNil(t, u)
				assert.Equal(t, 17, u.PromptTokens)
				assert.Equal(t, 1, u.CompletionTokens)
				assert.True(t, info.StreamStatus.ResponseFailed())
				assert.False(t, info.UsageEvidence.ErrorFrame)
				assert.Equal(t, 17, info.UsageEvidence.Input)
				assert.Equal(t, 1, info.UsageEvidence.Output)
			})
		}
	}
}

func TestResponsesErrorBeforeFirstWritePreservesEvidence(t *testing.T) {
	configureStreamTestTimeout(t)
	const raw = `{"type":"error","code":"server_error","usage":{"input_tokens":17,"output_tokens":0}}`
	c, rec, resp, info := newResponsesChatTestContext(t, "data: "+raw+"\n\n", true)
	info.SetEstimatePromptTokens(500)
	u, err := OaiResponsesToChatStreamHandler(c, info, resp)
	require.NotNil(t, err)
	assert.True(t, types.IsSkipRetryError(err))
	assert.Nil(t, u)
	assert.Empty(t, rec.Body.String())
	assert.True(t, info.UsageEvidence.ErrorFrame)
	assert.Equal(t, 17, info.UsageEvidence.Input)
	assert.Zero(t, info.UsageEvidence.Output)
	assert.Equal(t, -1, info.UsageEvidence.Cached)
}

func TestResponsesUntypedErrorBeforeAnswer(t *testing.T) {
	configureStreamTestTimeout(t)
	const answer = "data: " + `{"type":"response.created","response":{"id":"resp_test","status":"in_progress","model":"gpt-test"}}` + "\n\n" +
		"data: " + `{"type":"response.output_text.delta","delta":"visible-answer","output_index":0,"content_index":0}` + "\n\n" +
		"data: " + `{"type":"response.completed","response":{"id":"resp_test","status":"completed","model":"gpt-test","usage":{"input_tokens":17,"output_tokens":1,"total_tokens":18}}}` + "\n\ndata: [DONE]\n\n"
	for _, tc := range []struct {
		name, frame string
		failed      bool
	}{
		{"empty", `{"error":{}}`, false},
		{"blank", `{"error":{"type":" ","message":"","code":null}}`, false},
		{"null", `{"error":null}`, false},
		{"typed-delta", `{"type":"response.in_progress","error":{}}`, false},
		{"untyped-failure", `{"error":{"code":"content_filter","message":"blocked"}}`, true},
		{"typed-failure", `{"type":"error","error":{}}`, true},
	} {
		for _, mode := range []string{"native", "converted", "buffered"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				c, rec, resp, info := newResponsesChatTestContext(t, "data: "+tc.frame+"\n\n"+answer, true)
				fn := OaiResponsesToChatStreamHandler
				switch mode {
				case "native":
					info.RelayFormat = types.RelayFormatOpenAIResponses
					fn = OaiResponsesStreamHandler
				case "buffered":
					info.IsStream = false
					fn = OaiResponsesToChatBufferedStreamHandler
				}
				u, err := fn(c, info, resp)
				require.Equal(t, tc.failed, info.StreamStatus.ResponseFailed())
				if tc.failed {
					if mode == "native" {
						require.Contains(t, rec.Body.String(), "event: error")
					} else {
						require.NotNil(t, err)
						require.Equal(t, 502, err.StatusCode)
						require.NotContains(t, rec.Body.String(), "visible-answer")
					}
					return
				}
				require.Nil(t, err)
				require.NotNil(t, u)
				require.Equal(t, 17, u.PromptTokens)
				require.Equal(t, 1, u.CompletionTokens)
				require.Contains(t, rec.Body.String(), "visible-answer")
				require.NotContains(t, rec.Body.String(), "event: error")
			})
		}
	}
}
