package service

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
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
