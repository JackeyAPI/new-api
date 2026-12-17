package service

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/tokenkit"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesEstimateUsesFileReferencesWithoutFetchingOpaqueData(t *testing.T) {
	const model = "gpt-6.2-astra"
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(ctx, constant.ContextKeyOriginalModel, model)
	opaque := strings.Repeat("QUJD", 80000)
	request := &dto.OpenAIResponsesRequest{Model: model, Input: []byte(`[
		{"type":"message","content":[
		{"type":"input_image","detail":"low","file_id":"file_unavailable"},
		{"type":"input_file","file_data":"data:application/pdf;base64,` + opaque + `"}]},
		{"type":"reasoning","summary":[{"type":"summary_text","text":"OK"}],"encrypted_content":"` + opaque + `"}]`)}
	info := &relaycommon.RelayInfo{OriginModelName: model, Request: request, RelayMode: relayconstant.RelayModeResponses, RelayFormat: types.RelayFormatOpenAIResponses, IsStream: true}
	meta := request.GetTokenCountMeta()
	got, err := EstimateRequestToken(ctx, meta, info, operation_setting.EstimateFast)
	require.NoError(t, err)
	assert.Equal(t, 4096+tokenkit.ImageTokens(model, tokenkit.Image{Detail: "low"})+tokenkit.Estimate(model, "OK"), got)
	info.SetEstimatePromptTokens(got)
	assert.Equal(t, got, info.FallbackPromptTokens())
	assert.False(t, info.PromptRecounted())
}

func TestResponsesUsageAccumulatorTerminalAccounting(t *testing.T) {
	operation_setting.SetToolPriceForTest("responses_priced_fn", 5)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest("responses_priced_fn") })
	for _, tc := range []struct {
		eventType  string
		wantImages int
	}{
		{eventType: "response.completed", wantImages: 1},
		{eventType: "response.done", wantImages: 1},
		{eventType: "response.incomplete", wantImages: 1},
		{eventType: "response.failed", wantImages: 1},
		{eventType: "response.cancelled", wantImages: 1},
		{eventType: "response.canceled", wantImages: 1},
	} {
		t.Run(tc.eventType, func(t *testing.T) {
			info := &relaycommon.RelayInfo{OriginModelName: "gpt-5.1", StreamStatus: relaycommon.NewStreamStatus()}
			accumulator := NewResponsesUsageAccumulator(info)
			for _, item := range []dto.ResponsesOutput{
				{Type: dto.BuildInCallWebSearchCall},
				{Type: dto.BuildInCallWebSearchCall, Status: "cancelled"},
				{Type: dto.BuildInCallWebSearchCall, Status: "canceled"},
				{Type: dto.BuildInCallFileSearchCall},
				{Type: dto.BuildInCallFunctionCall, Name: "responses_priced_fn"},
				{Type: dto.BuildInCallFunctionCall, Name: "responses_unpriced_fn"},
			} {
				accumulator.Observe(&dto.ResponsesStreamResponse{Type: dto.ResponsesOutputTypeItemDone, Item: &item}, nil)
			}
			image := dto.ResponsesOutput{ID: "image-1", Type: dto.ResponsesOutputTypeImageGenerationCall, Status: "completed", Result: "image-data"}
			accumulator.Observe(&dto.ResponsesStreamResponse{Type: dto.ResponsesOutputTypeItemDone, Item: &image}, nil)
			upstream := &dto.Usage{InputTokens: 20, OutputTokens: 5, TotalTokens: 25, InputTokensDetails: &dto.InputTokenDetails{CachedTokens: 4}}
			upstream.BillingUsage = dto.NewOpenAIResponsesBillingUsage(upstream)
			terminal := &dto.ResponsesStreamResponse{
				Type: tc.eventType,
				Response: &dto.OpenAIResponsesResponse{
					Usage: upstream,
					Output: []dto.ResponsesOutput{
						image,
						{Type: dto.BuildInCallFileSearchCall, Status: "completed"},
						{Type: dto.BuildInCallFileSearchCall, Status: "cancelled"},
						{Type: dto.BuildInCallFileSearchCall, Status: "canceled"},
						{Type: dto.BuildInCallFunctionCall, Name: "responses_priced_fn", Status: "completed"},
						{Type: dto.BuildInCallFunctionCall, Name: "responses_priced_fn", Status: "canceled"},
					},
				},
			}
			accumulator.Observe(terminal, nil)
			accumulator.Observe(terminal, nil)
			usage := accumulator.Finish()
			assert.Equal(t, tc.eventType == "response.failed", info.StreamStatus.ResponseFailed())
			assert.NotEmpty(t, info.StreamStatus.ResponseOutcome())

			assert.Equal(t, 20, usage.PromptTokens)
			assert.Equal(t, 5, usage.CompletionTokens)
			assert.Equal(t, 25, usage.TotalTokens)
			assert.Equal(t, 4, usage.PromptTokensDetails.CachedTokens)
			require.NotNil(t, usage.BillingUsage)
			assert.Equal(t, upstream.BillingUsage, usage.BillingUsage)
			assert.NotSame(t, upstream.BillingUsage, usage.BillingUsage)
			tools := info.ResponsesUsageInfo.BuiltInTools
			for _, name := range []string{dto.BuildInToolWebSearchPreview, dto.BuildInToolFileSearch, "responses_priced_fn"} {
				require.Contains(t, tools, name)
				assert.Equal(t, 1, tools[name].CallCount)
			}
			assert.NotContains(t, tools, "responses_unpriced_fn")
			require.Contains(t, tools, dto.BuildInToolImageGeneration)
			assert.Equal(t, tc.wantImages, tools[dto.BuildInToolImageGeneration].CallCount)
		})
	}
}

func TestResponsesUsageAccumulatorInterruptedTextFallback(t *testing.T) {
	for _, withUsage := range []bool{false, true} {
		name := "disconnect without terminal usage"
		if withUsage {
			name = "failed response preserves native billing usage"
		}
		t.Run(name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
			info.SetEstimatePromptTokens(100)
			accumulator := NewResponsesUsageAccumulator(info)
			accumulator.Observe(&dto.ResponsesStreamResponse{Type: "response.output_text.delta", Delta: "hello"}, nil)
			if withUsage {
				upstream := &dto.Usage{InputTokens: 20, InputTokensDetails: &dto.InputTokenDetails{CachedTokens: 4}}
				upstream.BillingUsage = dto.NewOpenAIResponsesBillingUsage(upstream)
				accumulator.Observe(&dto.ResponsesStreamResponse{Type: "response.failed", Response: &dto.OpenAIResponsesResponse{Usage: upstream}}, nil)
			}
			usage := accumulator.Finish()
			assert.Equal(t, 1, usage.CompletionTokens)
			if withUsage {
				assert.Equal(t, 20, usage.PromptTokens)
				assert.Equal(t, 21, usage.TotalTokens)
				require.NotNil(t, usage.BillingUsage)
				assert.Equal(t, dto.BillingUsageSourceOAIResponses, usage.BillingUsage.Source)
				assert.True(t, usage.BillingUsage.Estimated)
				canonical, ok := usage.BillingUsage.CanonicalUsage()
				require.True(t, ok)
				assert.Equal(t, 4, canonical.PromptTokensDetails.CachedTokens)
				assert.Equal(t, 1, canonical.CompletionTokens)
			} else {
				assert.Equal(t, 100, usage.PromptTokens)
				assert.Equal(t, 101, usage.TotalTokens)
			}
			accumulator.Observe(&dto.ResponsesStreamResponse{Type: "response.output_text.delta", Delta: " late output"}, nil)
			assert.Equal(t, usage, accumulator.Finish())
			assert.Equal(t, 1, usage.CompletionTokens)
		})
	}
}

func TestObserveResponsesOutcomeRecordsProtocolFacts(t *testing.T) {
	for _, tc := range []struct {
		name        string
		event       string
		wantOutcome relaycommon.ResponseOutcome
		wantCode    string
		wantType    string
		wantIncompl string
	}{
		{"untyped empty envelope", `{"error":{}}`, relaycommon.ResponseOutcomeUnknown, "", "", ""},
		{"untyped blank details", `{"error":{"code":null,"type":" ","message":"\t"}}`, relaycommon.ResponseOutcomeUnknown, "", "", ""},
		{"untyped blank string", `{"error":"  "}`, relaycommon.ResponseOutcomeUnknown, "", "", ""},
		{"untyped nested code", `{"error":{"code":0}}`, relaycommon.ResponseOutcomeFailed, "0", "", ""},
		{"untyped type only", `{"error":{"type":"server_error"}}`, relaycommon.ResponseOutcomeFailed, "", "server_error", ""},
		{"untyped message only", `{"error":{"message":"blocked"}}`, relaycommon.ResponseOutcomeFailed, "", "", ""},
		{"untyped string", `{"error":"blocked"}`, relaycommon.ResponseOutcomeFailed, "", "", ""},
		{"untyped flat code", `{"code":"server_error","error":{}}`, relaycommon.ResponseOutcomeFailed, "server_error", "", ""},
		{"typed empty error", `{"type":"error","error":{}}`, relaycommon.ResponseOutcomeFailed, "", "", ""},
		{"failed status with empty envelope", `{"response":{"status":"failed"},"error":{}}`, relaycommon.ResponseOutcomeFailed, "", "", ""},
		{"flat sse error", `{"type":"error","code":"context_length_exceeded","message":"too long"}`, relaycommon.ResponseOutcomeFailed, "context_length_exceeded", "", ""},
		{"nested sse error", `{"type":"error","error":{"code":"rate_limit_exceeded","type":"rate_limit_error","message":"try again"}}`, relaycommon.ResponseOutcomeFailed, "rate_limit_exceeded", "rate_limit_error", ""},
		{"non-object sse error preserves flat code", `{"type":"error","code":"server_error","error":"detail"}`, relaycommon.ResponseOutcomeFailed, "server_error", "", ""},
		{"done with failed status", `{"type":"response.done","response":{"status":"failed","error":{"code":"invalid_api_key","type":"invalid_request_error","message":"bad key"}}}`, relaycommon.ResponseOutcomeFailed, "invalid_api_key", "invalid_request_error", ""},
		{"incomplete keeps reason", `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`, relaycommon.ResponseOutcomeIncomplete, "", "", "max_output_tokens"},
		{"in progress is not terminal", `{"type":"response.created","response":{"status":"in_progress"}}`, relaycommon.ResponseOutcomeUnknown, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var event dto.ResponsesStreamResponse
			require.NoError(t, common.UnmarshalJsonStr(tc.event, &event))
			info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus()}
			ObserveResponsesOutcome(info, &event)
			outcome := info.StreamStatus.OutcomeSnapshot()
			assert.Equal(t, tc.wantOutcome, outcome.Response)
			assert.Equal(t, tc.wantCode, outcome.ErrorCode)
			assert.Equal(t, tc.wantType, outcome.ErrorType)
			assert.Equal(t, tc.wantIncompl, outcome.IncompleteReason)
		})
	}
}

func TestResponsesUsageAccumulatorDisconnectBillsCompletedImage(t *testing.T) {
	info := &relaycommon.RelayInfo{OriginModelName: "gpt-5.1", StreamStatus: relaycommon.NewStreamStatus()}
	accumulator := NewResponsesUsageAccumulator(info)
	accumulator.Observe(&dto.ResponsesStreamResponse{
		Type: dto.ResponsesOutputTypeItemDone,
		Item: &dto.ResponsesOutput{ID: "complete-image", Type: dto.ResponsesOutputTypeImageGenerationCall, Status: "completed", Result: "final-image-data"},
	}, nil)
	accumulator.Observe(&dto.ResponsesStreamResponse{
		Type: dto.ResponsesOutputTypeItemDone,
		Item: &dto.ResponsesOutput{ID: "partial-image", Type: dto.ResponsesOutputTypeImageGenerationCall, Status: "partial", Result: "partial-image-data"},
	}, nil)
	usage := accumulator.Finish()
	assert.Zero(t, usage.TotalTokens)
	require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, dto.BuildInToolImageGeneration)
	assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolImageGeneration].CallCount)
	accumulator.Finish()
	assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolImageGeneration].CallCount)
}

func TestApplyResponsesUsageCopiesTokenDetails(t *testing.T) {
	dst := &dto.Usage{}
	src := &dto.Usage{
		InputTokens:  11,
		OutputTokens: 7,
		TotalTokens:  18,
		InputTokensDetails: &dto.InputTokenDetails{
			CachedTokens:         3,
			CachedCreationTokens: 2,
			TextTokens:           6,
			AudioTokens:          4,
			ImageTokens:          5,
		},
		OutputTokensDetails: &dto.OutputTokenDetails{
			TextTokens:      1,
			AudioTokens:     2,
			ImageTokens:     3,
			ReasoningTokens: 4,
		},
		PromptCacheHitTokens: 3,
		UsageSemantic:        "openai",
		UsageSource:          "upstream",
	}

	ApplyResponsesUsage(dst, src)

	assert.Equal(t, 11, dst.PromptTokens)
	assert.Equal(t, 7, dst.CompletionTokens)
	assert.Equal(t, 18, dst.TotalTokens)
	require.NotNil(t, dst.InputTokensDetails)
	assert.Equal(t, *src.InputTokensDetails, dst.PromptTokensDetails)
	assert.Equal(t, src.InputTokensDetails, dst.InputTokensDetails)
	assert.NotSame(t, src.InputTokensDetails, dst.InputTokensDetails)
	assert.Equal(t, *src.OutputTokensDetails, dst.CompletionTokenDetails)
	require.NotNil(t, dst.OutputTokensDetails)
	assert.Equal(t, *src.OutputTokensDetails, *dst.OutputTokensDetails)
	assert.NotSame(t, src.OutputTokensDetails, dst.OutputTokensDetails)
	assert.Equal(t, 3, dst.PromptCacheHitTokens)
	assert.Equal(t, "openai", dst.UsageSemantic)
	assert.Equal(t, "upstream", dst.UsageSource)
}

func TestApplyResponsesUsageFallsBackToCompletionTokenDetails(t *testing.T) {
	dst := &dto.Usage{}
	src := &dto.Usage{
		CompletionTokenDetails: dto.OutputTokenDetails{
			ReasoningTokens: 9,
		},
	}

	ApplyResponsesUsage(dst, src)

	assert.Equal(t, 9, dst.CompletionTokenDetails.ReasoningTokens)
	require.NotNil(t, dst.OutputTokensDetails)
	assert.Equal(t, 9, dst.OutputTokensDetails.ReasoningTokens)
}

func TestApplyResponsesUsagePreservesBillingSnapshotAcrossPartialUpdates(t *testing.T) {
	dst := &dto.Usage{}
	src := &dto.Usage{
		InputTokens:  20,
		OutputTokens: 10,
		TotalTokens:  30,
		InputTokensDetails: &dto.InputTokenDetails{
			CachedTokens: 3,
			AudioTokens:  2,
		},
		CompletionTokenDetails: dto.OutputTokenDetails{AudioTokens: 4},
		UsageSemantic:          "openai",
		UsageSource:            "upstream",
	}
	src.BillingUsage = dto.NewOpenAIResponsesBillingUsage(src)
	ApplyResponsesUsage(dst, src)
	ApplyResponsesUsage(dst, &dto.Usage{
		OutputTokens:        12,
		InputTokensDetails:  &dto.InputTokenDetails{},
		OutputTokensDetails: &dto.OutputTokenDetails{ReasoningTokens: 5},
	})

	assert.Equal(t, 20, dst.PromptTokens)
	assert.Equal(t, 12, dst.CompletionTokens)
	assert.Equal(t, 32, dst.TotalTokens)
	assert.Equal(t, 3, dst.PromptTokensDetails.CachedTokens)
	assert.Equal(t, 2, dst.PromptTokensDetails.AudioTokens)
	assert.Equal(t, 4, dst.CompletionTokenDetails.AudioTokens)
	assert.Equal(t, 5, dst.CompletionTokenDetails.ReasoningTokens)
	require.NotNil(t, dst.OutputTokensDetails)
	assert.Equal(t, dst.CompletionTokenDetails, *dst.OutputTokensDetails)
	assert.Equal(t, "openai", dst.UsageSemantic)
	assert.Equal(t, "upstream", dst.UsageSource)
	require.NotNil(t, dst.BillingUsage)
	assert.Equal(t, src.BillingUsage, dst.BillingUsage)
	assert.NotSame(t, src.BillingUsage, dst.BillingUsage)
}

func TestResponsesUsageAccumulatorMissingUsageEstimation(t *testing.T) {
	const model = "gpt-4o"
	const summary = "Inspect the repository before editing."
	const arguments = `{"command":["bash","-lc","ls"]}`
	inProgress := &dto.OpenAIResponsesResponse{Status: []byte(`"in_progress"`)}
	for _, tc := range []struct {
		name           string
		events         []dto.ResponsesStreamResponse
		wantPrompt     int
		wantCompletion int
	}{
		{
			name: "tool call stream cut before terminal usage",
			events: []dto.ResponsesStreamResponse{
				{Type: "response.created", Response: inProgress},
				{Type: "response.reasoning_summary_text.delta", Delta: summary},
				{Type: "response.function_call_arguments.delta", Delta: arguments},
				{Type: dto.ResponsesOutputTypeItemDone, Item: &dto.ResponsesOutput{Type: dto.BuildInCallFunctionCall, Name: "shell"}},
			},
			wantPrompt:     100,
			wantCompletion: tokenkit.Count(model, summary+arguments),
		},
		{
			name: "created only then disconnect bills the prompt",
			events: []dto.ResponsesStreamResponse{
				{Type: "response.created", Response: inProgress},
			},
			wantPrompt: 100,
		},
		{
			name: "incomplete without usage bills the prompt",
			events: []dto.ResponsesStreamResponse{
				{Type: "response.created", Response: inProgress},
				{Type: "response.incomplete", Response: &dto.OpenAIResponsesResponse{Status: []byte(`"incomplete"`)}},
			},
			wantPrompt: 100,
		},
		{
			name: "completed without usage estimates from terminal output",
			events: []dto.ResponsesStreamResponse{
				{Type: "response.completed", Response: &dto.OpenAIResponsesResponse{
					Status: []byte(`"completed"`),
					Output: []dto.ResponsesOutput{{
						Type:    "message",
						Role:    "assistant",
						Content: []dto.ResponsesOutputContent{{Type: "output_text", Text: "final answer"}},
					}},
				}},
			},
			wantPrompt:     100,
			wantCompletion: tokenkit.Count(model, "final answer"),
		},
		{
			name: "explicit failure without usage bills nothing",
			events: []dto.ResponsesStreamResponse{
				{Type: "response.created", Response: inProgress},
				{Type: "response.failed", Response: &dto.OpenAIResponsesResponse{Status: []byte(`"failed"`)}},
			},
		},
		{
			name: "flat error event bills nothing",
			events: []dto.ResponsesStreamResponse{
				{Type: "response.created", Response: inProgress},
				{Type: "error", Code: "server_error"},
			},
		},
		{
			name: "no upstream events bills nothing",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{
				ChannelMeta:  &relaycommon.ChannelMeta{UpstreamModelName: model},
				StreamStatus: relaycommon.NewStreamStatus(),
			}
			info.SetEstimatePromptTokens(100)
			accumulator := NewResponsesUsageAccumulator(info)
			for i := range tc.events {
				accumulator.Observe(&tc.events[i], nil)
			}
			usage := accumulator.Finish()
			assert.Equal(t, tc.wantPrompt, usage.PromptTokens)
			assert.Equal(t, tc.wantCompletion, usage.CompletionTokens)
			assert.Equal(t, tc.wantPrompt+tc.wantCompletion, usage.TotalTokens)
		})
	}
}

func TestResponsesReconciliationEvidence(t *testing.T) {
	estimated := tokenkit.Count("gpt-4o", "hello")
	require.Positive(t, estimated)
	for _, tc := range []struct {
		name, terminal, delta, source, original string
		input, output                           int
	}{
		{"complete", `{"type":"response.completed","response":{"usage":{"input_tokens":70,"output_tokens":11,"input_tokens_details":{"cached_tokens":50,"cache_write_tokens":5}}}}`, "", "upstream", "", 70, 11},
		{"zero output reported", `{"type":"response.completed","response":{"usage":{"input_tokens":70,"output_tokens":0,"input_tokens_details":{"cached_tokens":0}}}}`, "", "upstream", "", 70, 0},
		{"missing output", `{"type":"response.completed","response":{"usage":{"input_tokens":70}}}`, "", "partial", `{"input_tokens":70,"output_tokens":null,"cached_tokens":null,"cache_write_tokens":null}`, 70, 0},
		{"zero input replaced", `{"type":"response.completed","response":{"usage":{"input_tokens":0,"output_tokens":11}}}`, "", "estimated_input", `{"input_tokens":0,"cached_tokens":null}`, 71, 11},
		{"zero output replaced", `{"type":"response.incomplete","response":{"usage":{"input_tokens":70,"output_tokens":0,"input_tokens_details":{"cached_tokens":0}}}}`, "hello", "estimated_output", `{"output_tokens":0}`, 70, estimated},
		{"error with unbilled counters", `{"type":"error","response":{"usage":{"input_tokens":70,"output_tokens":11,"input_tokens_details":{"cached_tokens":50,"cache_write_tokens":5}}}}`, "", "upstream", `{"input_tokens":70,"output_tokens":11,"cached_tokens":50,"cache_write_tokens":5}`, 0, 0},
		{"response.error with zero and absent counters", `{"type":"response.error","response":{"usage":{"input_tokens":70,"output_tokens":0,"input_tokens_details":{"cached_tokens":0}}}}`, "", "upstream", `{"input_tokens":70,"output_tokens":0,"cached_tokens":0,"cache_write_tokens":null}`, 0, 0},
		{"response.error after text", `{"type":"response.error","response":{"usage":{"input_tokens":70,"output_tokens":11,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}}`, "hello", "estimated_both", `{"input_tokens":70,"output_tokens":11,"cached_tokens":0,"cache_write_tokens":0}`, 71, estimated},
		{"no usage at disconnect", "", "hello", "estimated_both", "null", 71, estimated},
		{"failed", `{"type":"response.failed","response":{"usage":null}}`, "", "none", "null", 0, 0},
		{"empty usage", `{"type":"response.failed","response":{"usage":{}}}`, "", "none", `{"input_tokens":null,"output_tokens":null,"cached_tokens":null}`, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}, StreamStatus: relaycommon.NewStreamStatus()}
			info.SetEstimatePromptTokens(71)
			acc := NewResponsesUsageAccumulator(info)
			if tc.delta != "" {
				acc.Observe(&dto.ResponsesStreamResponse{Type: "response.output_text.delta", Delta: tc.delta}, nil)
			}
			if tc.terminal != "" {
				var event dto.ResponsesStreamResponse
				require.NoError(t, common.UnmarshalJsonStr(tc.terminal, &event))
				acc.Observe(&event, common.StringToByteSlice(tc.terminal))
			}
			usage := acc.Finish()
			assert.Equal(t, tc.input, usage.PromptTokens)
			assert.Equal(t, tc.output, usage.CompletionTokens)
			log := model.NewLogOther()
			appendUsageEvidence(log, &info.UsageEvidence, model.LogTypeConsume)
			admin := log.Snapshot()["admin_info"].(map[string]any)
			assert.Equal(t, tc.source, admin["usage_source"])
			if tc.original == "" {
				assert.NotContains(t, admin, "upstream_usage")
			} else {
				require.Contains(t, admin, "upstream_usage")
				raw, err := common.Marshal(admin["upstream_usage"])
				require.NoError(t, err)
				assert.JSONEq(t, tc.original, string(raw))
			}
			assert.NotContains(t, log.JSONString(), "hello")
		})
	}
}

func TestResponsesReconciliationOutputLimit(t *testing.T) {
	const terminal = `{"type":"response.incomplete","response":{"id":"resp_incomplete","incomplete_details":{"reason":"content_filter"},"output":[{"type":"message","content":[{"type":"refusal","refusal":"private refusal"}]}],"usage":{"input_tokens":70,"output_tokens":11,"input_tokens_details":{"cached_tokens":0}}}}`
	var event dto.ResponsesStreamResponse
	require.NoError(t, common.UnmarshalJsonStr(terminal, &event))
	info := &relaycommon.RelayInfo{Request: &dto.OpenAIResponsesRequest{MaxOutputTokens: new(uint(64))}, StreamStatus: relaycommon.NewStreamStatus()}
	acc := NewResponsesUsageAccumulator(info)
	acc.Observe(&event, common.StringToByteSlice(terminal))
	require.Equal(t, 11, acc.Finish().CompletionTokens)
	body, closer, err := relaycommon.NewOutboundJSONBody([]byte(`{"input":"private request","max_output_tokens":16}`))
	require.NoError(t, err)
	defer closer.Close()
	require.NoError(t, body.(interface{ Close() error }).Close())
	info.CaptureOutputLimit(body)
	log := model.NewLogOther()
	appendUsageEvidence(log, &info.UsageEvidence, model.LogTypeConsume)
	assert.JSONEq(t, `{"admin_info":{"usage_source":"upstream","response_id":"resp_incomplete","incomplete_reason":"content_filter","content_filter":true,"refusal":true,"max_output_tokens":16,"client_max_output_tokens":64}}`, log.JSONString())
}

func TestUsageReviewTerminalMissingVersusDisconnect(t *testing.T) {
	for _, tc := range []struct{ frame, reason string }{
		{`{"type":"response.completed","response":{"status":"completed"}}`, "missing_usage"},
		{`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":12}}}`, "partial_usage"},
		{`{"type":"response.created","response":{"id":"resp_one"}}`, "upstream_truncated"},
	} {
		info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}, StreamStatus: relaycommon.NewStreamStatus()}
		info.SetEstimatePromptTokens(71)
		acc := NewResponsesUsageAccumulator(info)
		acc.Observe(&dto.ResponsesStreamResponse{Type: "response.output_text.delta", Delta: "ok"}, nil)
		var event dto.ResponsesStreamResponse
		require.NoError(t, common.UnmarshalJsonStr(tc.frame, &event))
		acc.Observe(&event, []byte(tc.frame))
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonEOF, nil)
		usage := acc.Finish()
		require.Positive(t, usage.CompletionTokens)
		require.NotNil(t, info.UsageEvidence.Review)
		require.Equal(t, tc.reason, info.UsageEvidence.Review.Reason)
		require.True(t, info.UsageEvidence.Review.OutputObserved)
		require.Equal(t, 2, info.UsageEvidence.Review.Frames)
	}
}
