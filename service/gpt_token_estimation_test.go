package service

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/tokenkit"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGPTTokenEstimationModes(t *testing.T) {
	original := operation_setting.GPTTokenEstimationMode()
	t.Cleanup(func() { require.NoError(t, operation_setting.ApplyGPTTokenEstimation(string(original))) })
	const model = "gpt-6.2-astra"
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyOriginalModel, model)
	info := &relaycommon.RelayInfo{
		OriginModelName: model, RelayMode: relayconstant.RelayModeChatCompletions, RelayFormat: types.RelayFormatOpenAI,
		ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "deployment-alias"},
	}
	meta := &types.TokenCountMeta{CombineText: strings.Repeat("test_12345678901234567890\n", 20), MessagesCount: 2, ToolsCount: 1}
	const overhead = 2*3 + 8 + 3
	exact := tokenkit.Count(model, meta.CombineText) + overhead
	fast := tokenkit.Estimate(model, meta.CombineText) + overhead
	require.NotEqual(t, exact, fast)

	for _, tc := range []struct {
		mode string
		want int
	}{{"exact", exact}, {"fast", fast}, {"off", 0}, {"exact", exact}} {
		require.NoError(t, operation_setting.ApplyGPTTokenEstimation(tc.mode))
		mode := RequestTokenEstimationMode(info)
		// A reload between metadata collection and counting must not change this request.
		require.NoError(t, operation_setting.ApplyGPTTokenEstimation("off"))
		got, err := EstimateRequestToken(c, meta, info, mode)
		require.NoError(t, err)
		require.Equal(t, tc.want, got)
		got, err = CountRequestToken(c, meta, info)
		require.NoError(t, err)
		require.Equal(t, exact, got, "explicit count endpoint")
	}
}

func TestGPTTokenEstimationScope(t *testing.T) {
	original, enabled := operation_setting.GPTTokenEstimationMode(), constant.CountToken
	t.Cleanup(func() {
		constant.CountToken = enabled
		require.NoError(t, operation_setting.ApplyGPTTokenEstimation(string(original)))
	})
	require.NoError(t, operation_setting.ApplyGPTTokenEstimation("fast"))
	for _, tc := range []struct {
		model string
		route int
		gpt   bool
	}{
		{"GPT-6.2-astra", relayconstant.RelayModeResponses, true},
		{"openai/gpt-4o", relayconstant.RelayModeChatCompletions, true},
		{"gpt-6.2-astra", relayconstant.RelayModeEmbeddings, false},
		{"gpt-image-1", relayconstant.RelayModeImagesGenerations, false},
		{"claude-opus-4-7", relayconstant.RelayModeChatCompletions, false},
		{"gemini-3-pro", relayconstant.RelayModeResponses, false},
		{"o3", relayconstant.RelayModeResponses, false},
	} {
		info := &relaycommon.RelayInfo{OriginModelName: tc.model, RelayMode: tc.route}
		for _, active := range []bool{true, false} {
			constant.CountToken = active
			want := operation_setting.DefaultTokenEstimationMode()
			if tc.gpt {
				want = operation_setting.EstimateFast
			}
			require.Equal(t, want, RequestTokenEstimationMode(info), tc.model)
		}
	}
}

func TestGPTTokenEstimationResponsesUsage(t *testing.T) {
	original := operation_setting.GPTTokenEstimationMode()
	t.Cleanup(func() { require.NoError(t, operation_setting.ApplyGPTTokenEstimation(string(original))) })
	const model = "gpt-6.2-astra"
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyOriginalModel, model)
	for _, mode := range []string{"exact", "fast", "off"} {
		info := &relaycommon.RelayInfo{OriginModelName: model, RelayMode: relayconstant.RelayModeResponses, RelayFormat: types.RelayFormatOpenAIResponses, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "deployment-alias"}}
		require.NoError(t, operation_setting.ApplyGPTTokenEstimation(mode))
		meta := &types.TokenCountMeta{CombineText: strings.Repeat("1234567890123456789 ", 100)}
		n, err := EstimateRequestToken(c, meta, info, RequestTokenEstimationMode(info))
		require.NoError(t, err)
		info.SetEstimatePromptTokens(n)
		require.NoError(t, operation_setting.ApplyGPTTokenEstimation("exact"))
		for _, withUsage := range []bool{true, false} {
			acc := NewResponsesUsageAccumulator(info)
			acc.Observe(&dto.ResponsesStreamResponse{Type: "response.output_text.delta", Delta: "hello"}, nil)
			if withUsage {
				usage := &dto.Usage{InputTokens: 272001, OutputTokens: 9, TotalTokens: 272010, InputTokensDetails: &dto.InputTokenDetails{CachedTokens: 252000}}
				usage.BillingUsage = dto.NewOpenAIResponsesBillingUsage(usage)
				acc.Observe(&dto.ResponsesStreamResponse{Type: "response.completed", Response: &dto.OpenAIResponsesResponse{Usage: usage}}, nil)
			}
			got := acc.Finish()
			if withUsage {
				require.Equal(t, 272001, got.PromptTokens)
				require.Equal(t, 9, got.CompletionTokens)
				require.Equal(t, 252000, got.PromptTokensDetails.CachedTokens)
			} else {
				require.Equal(t, n, got.PromptTokens)
			}
		}
	}
}

// Cover both directions of a tier crossing. Oversized digit runs form one
// word to the heuristic but one token per three digits to the GPT tokenizer.
func TestAstraFastFallbackRechecksLongInputs(t *testing.T) {
	const model = "gpt-6.2-astra"
	expr, ok := billing_setting.GetBillingExpr(model)
	require.True(t, ok)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyOriginalModel, model)
	var text strings.Builder
	for i := 0; i < 6000; i++ {
		fmt.Fprintf(&text, "请分析以下运行记录，按地区汇总每小时的请求数量和成功率，检查第 %d 行是否重复，并简要解释变化原因。\n", i)
	}
	prepare := func(t *testing.T, prompt string) *relaycommon.RelayInfo {
		input, err := common.Marshal(prompt)
		require.NoError(t, err)
		req := &dto.OpenAIResponsesRequest{Model: model, Input: input}
		info := &relaycommon.RelayInfo{Request: req, OriginModelName: model, RelayMode: relayconstant.RelayModeResponses, RelayFormat: types.RelayFormatOpenAIResponses, StreamStatus: relaycommon.NewStreamStatus(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "azure-deployment"}}
		count, err := EstimateRequestToken(c, req.GetTokenCountMeta(), info, operation_setting.EstimateFast)
		require.NoError(t, err)
		info.SetEstimatePromptTokens(count)
		return info
	}
	for _, tc := range []struct {
		name, prompt, tier string
		tokens, units      int
	}{
		{"overestimate", text.String(), "standard", 203000, 812000},
		{"exact boundary", strings.Repeat("123", 272000), "standard", 272000, 1088000},
		{"above boundary", strings.Repeat("123", 272001), "long_context", 272001, 2176008},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := prepare(t, tc.prompt)
			initial := info.GetEstimatePromptTokens()
			if tc.name == "overestimate" {
				require.Greater(t, initial, 272000)
			} else {
				require.Equal(t, tc.tokens, initial)
			}
			require.False(t, info.PromptRecounted())
			acc := NewResponsesUsageAccumulator(info)
			acc.Observe(&dto.ResponsesStreamResponse{Type: "response.created"}, nil)
			info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonClientGone, nil)
			usage := acc.Finish()
			require.True(t, info.PromptRecounted())
			require.Equal(t, initial, info.GetEstimatePromptTokens())
			require.Equal(t, tc.tokens, usage.PromptTokens)
			require.Equal(t, tc.tokens, info.FallbackPromptTokens())
			require.Equal(t, "estimated_input", info.UsageEvidence.Source())
			result, err := billingexpr.ComputeTieredQuota(&billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: expr, ExprHash: billingexpr.ExprHashString(expr), QuotaPerUnit: 500000, GroupRatio: 1}, BuildTieredTokenParams(usage, false, billingexpr.UsedVars(expr)))
			require.NoError(t, err)
			require.Equal(t, tc.tier, result.MatchedTier)
			require.Equal(t, tc.units, result.ActualQuotaAfterGroup)
			t.Logf("fast=%d fallback=%d tier=%s units=%d", initial, usage.PromptTokens, result.MatchedTier, tc.units)
		})
	}
	for _, event := range []string{"error", "response.completed"} {
		t.Run(event, func(t *testing.T) {
			info := prepare(t, text.String())
			acc := NewResponsesUsageAccumulator(info)
			e := &dto.ResponsesStreamResponse{Type: event}
			want := 0
			if event == "response.completed" {
				want = 202999
				e.Response = &dto.OpenAIResponsesResponse{Usage: &dto.Usage{InputTokens: want, OutputTokens: 100, TotalTokens: want + 100}}
			}
			acc.Observe(e, nil)
			require.Equal(t, want, acc.Finish().PromptTokens)
			require.False(t, info.PromptRecounted())
		})
	}
	small := prepare(t, "hello world")
	require.Equal(t, small.GetEstimatePromptTokens(), small.FallbackPromptTokens())
	require.False(t, small.PromptRecounted())
	chat := &dto.GeneralOpenAIRequest{Model: model, Messages: []dto.Message{{Role: "user", Content: text.String()}}}
	info := &relaycommon.RelayInfo{Request: chat, OriginModelName: model, RelayMode: relayconstant.RelayModeChatCompletions, RelayFormat: types.RelayFormatOpenAI}
	meta := chat.GetTokenCountMeta()
	n, err := EstimateRequestToken(c, meta, info, operation_setting.EstimateFast)
	require.NoError(t, err)
	info.SetEstimatePromptTokens(n)
	require.Equal(t, tokenkit.Count(model, meta.CombineText)+6, info.FallbackPromptTokens())
	require.True(t, info.PromptRecounted())
}

func TestAstraFastFallbackModelScope(t *testing.T) {
	price, ok := billing_setting.GetBuiltinBillingExpr("gpt-6.2-astra")
	require.True(t, ok)
	oldPrice, ok := billing_setting.GetBuiltinBillingExpr("gpt-6-astra")
	require.True(t, ok)
	// Use ordinary runs here so the long-run guard cannot mask tier selection.
	prompt := strings.Repeat("1234567890123456789 ", 14000)
	input, err := common.Marshal(prompt)
	require.NoError(t, err)
	for _, tc := range []struct {
		model, expression string
		want              bool
	}{
		{"gpt-6-astra", oldPrice, true},
		{"gpt-6.2-astra-2026-12-01", price, true},
		{"openai/gpt-6.2-astra", price, true},
		{"openai/gpt-6-astra-2026-12-01", oldPrice, true},
		{"openai/gpt-6.2-astra-2026-12-01", `len > 272000 ? tier("long", p * 2) : tier("base", p)`, true},
		{"openai/gpt-6.2-astra", "", false},
		{"openai/gpt-6.2-astra", `tier("flat",fixed(0.01))`, false},
		{"openai/gpt-6.2-astra", `len <= 128000 ? tier("base",p) : tier("long", p * 2)`, false},
		{"gpt-6.2-astra-2026-15-70", price, false},
		{"gpt-6.2-astra-private", price, false},
		{"vendor/gpt-6.2-astra", price, false},
		{"gpt-6.2-sol", price, false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			common.SetContextKey(c, constant.ContextKeyOriginalModel, tc.model)
			req := &dto.OpenAIResponsesRequest{Model: tc.model, Input: input}
			info := &relaycommon.RelayInfo{Request: req, OriginModelName: tc.model, RelayMode: relayconstant.RelayModeResponses, RelayFormat: types.RelayFormatOpenAIResponses, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "azure-alias"}}
			n, err := EstimateRequestToken(c, req.GetTokenCountMeta(), info, operation_setting.EstimateFast)
			require.NoError(t, err)
			info.SetEstimatePromptTokens(n)
			require.Less(t, n, tokenkit.Count(tc.model, prompt))
			// Pricing is frozen after estimation. Never infer a price from a deployment name.
			if tc.expression != "" {
				info.TieredBillingSnapshot = &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: tc.expression, ExprHash: billingexpr.ExprHashString(tc.expression)}
			}
			want := n
			if tc.want {
				want = tokenkit.Count(tc.model, prompt)
			}
			require.Equal(t, want, info.FallbackPromptTokens())
			require.Equal(t, tc.want, info.PromptRecounted())
			require.Equal(t, n, info.GetEstimatePromptTokens())
		})
	}
}

func TestFastLongRunsUseEvidenceBeforeCounting(t *testing.T) {
	const model = "gpt-6.2-astra"
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyOriginalModel, model)
	for _, tt := range []struct {
		name, unit string
		n, want    int
		long       bool
	}{
		{"normal", "a", 32, 0, false}, {"numbers", "1", 30000, 10000, true}, {"letters", "x", 30000, 7500, true}, {"thai", "ก", 30000, 30000, true}, {"ordinary code", "const year = 2026; // 你好\n", 500, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			text := strings.Repeat(tt.unit, tt.n)
			raw, err := common.Marshal(text)
			require.NoError(t, err)
			req := &dto.OpenAIResponsesRequest{Model: model, Input: raw}
			info := &relaycommon.RelayInfo{Request: req, OriginModelName: model, RelayMode: relayconstant.RelayModeResponses, RelayFormat: types.RelayFormatOpenAIResponses, StreamStatus: relaycommon.NewStreamStatus()}
			n, err := EstimateRequestToken(c, req.GetTokenCountMeta(), info, operation_setting.EstimateFast)
			require.NoError(t, err)
			info.SetEstimatePromptTokens(n)
			if tt.long {
				require.Equal(t, tt.want, n)
			} else {
				require.Equal(t, tokenkit.Estimate(model, text), n)
			}
			acc := NewResponsesUsageAccumulator(info)
			acc.Observe(&dto.ResponsesStreamResponse{Type: "response.completed", Response: &dto.OpenAIResponsesResponse{Usage: &dto.Usage{InputTokens: 538, OutputTokens: 11, TotalTokens: 549}}}, nil)
			require.Equal(t, 538, acc.Finish().PromptTokens)
			require.False(t, info.PromptRecounted())
			expected := n
			if tt.long {
				expected = tokenkit.Count(model, text)
			}
			require.Equal(t, expected, info.FallbackPromptTokens())
			require.Equal(t, tt.long, info.PromptRecounted())
			req.Input = nil // the second call must use the scalar cached on the request
			require.Equal(t, expected, info.FallbackPromptTokens())
			require.Equal(t, n, info.GetEstimatePromptTokens())
		})
	}
}
