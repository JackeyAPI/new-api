package openai

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel/openrouter"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/tokenkit"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

func sendStreamData(c *gin.Context, info *relaycommon.RelayInfo, data string, decoded *dto.ChatCompletionsStreamResponse, forceFormat bool, thinkToContent bool) error {
	// Preserve the provider's exact wire representation (including unknown
	// fields) on native streams. Converted streams already have a DTO.
	if data != "" && !forceFormat && !thinkToContent {
		return helper.StringData(c, data)
	}
	if decoded == nil {
		return fmt.Errorf("missing decoded stream response")
	}
	lastStreamResponse := *decoded
	if !thinkToContent {
		return helper.ObjectData(c, lastStreamResponse)
	}

	hasThinkingContent := false
	hasContent := false
	var thinkingContent strings.Builder
	for _, choice := range lastStreamResponse.Choices {
		if len(choice.Delta.GetReasoningContent()) > 0 {
			hasThinkingContent = true
			thinkingContent.WriteString(choice.Delta.GetReasoningContent())
		}
		if len(choice.Delta.GetContentString()) > 0 {
			hasContent = true
		}
	}

	// Handle think to content conversion
	if info.ThinkingContentInfo.IsFirstThinkingContent {
		if hasThinkingContent {
			response := lastStreamResponse.Copy()
			for i := range response.Choices {
				// send `think` tag with thinking content
				response.Choices[i].Delta.SetContentString("<think>\n" + thinkingContent.String())
				response.Choices[i].Delta.ReasoningContent = nil
				response.Choices[i].Delta.Reasoning = nil
			}
			info.ThinkingContentInfo.IsFirstThinkingContent = false
			info.ThinkingContentInfo.HasSentThinkingContent = true
			return helper.ObjectData(c, response)
		}
	}

	if lastStreamResponse.Choices == nil || len(lastStreamResponse.Choices) == 0 {
		return helper.ObjectData(c, lastStreamResponse)
	}

	// Process each choice
	for i, choice := range lastStreamResponse.Choices {
		// Handle transition from thinking to content
		// only send `</think>` tag when previous thinking content has been sent
		if hasContent && !info.ThinkingContentInfo.SendLastThinkingContent && info.ThinkingContentInfo.HasSentThinkingContent {
			response := lastStreamResponse.Copy()
			for j := range response.Choices {
				response.Choices[j].Delta.SetContentString("\n</think>\n")
				response.Choices[j].Delta.ReasoningContent = nil
				response.Choices[j].Delta.Reasoning = nil
			}
			info.ThinkingContentInfo.SendLastThinkingContent = true
			helper.ObjectData(c, response)
		}

		// Convert reasoning content to regular content if any
		if len(choice.Delta.GetReasoningContent()) > 0 {
			lastStreamResponse.Choices[i].Delta.SetContentString(choice.Delta.GetReasoningContent())
			lastStreamResponse.Choices[i].Delta.ReasoningContent = nil
			lastStreamResponse.Choices[i].Delta.Reasoning = nil
		} else if !hasThinkingContent && !hasContent {
			// flush thinking content
			lastStreamResponse.Choices[i].Delta.ReasoningContent = nil
			lastStreamResponse.Choices[i].Delta.Reasoning = nil
		}
	}

	return helper.ObjectData(c, lastStreamResponse)
}

func OaiStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		logger.LogError(c, common.LogText("invalid response or response body"))
		return nil, types.NewOpenAIError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}

	defer service.CloseResponseBodyGracefully(resp)

	info.UsageEvidence.Observed = true
	model := info.UpstreamModelName
	var responseId string
	var createAt int64 = 0
	var systemFingerprint string
	var containStreamUsage bool
	var failure *types.NewAPIError
	var progress service.StreamProgress
	var responseTextBuilder strings.Builder
	var toolCount int
	var usage = &dto.Usage{}
	var lastStreamData string
	var lastChunk *dto.ChatCompletionsStreamResponse
	var reportedUsageFrame string
	var secondLastStreamData string // 保留倒数第二个stream data；部分兼容网关把完整usage放在倒数第二个事件
	seenStreamToolCalls := make(map[string]struct{})
	var streamFunctionCallNames []string

	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		if lastStreamData != "" {
			if err := HandleStreamFormat(c, info, lastStreamData, lastChunk, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent); err != nil {
				common.SysLog(common.LogText("error handling stream format: %s", err.Error()))
				sr.Error(err)
			}
		}
		if len(data) > 0 {
			if lastStreamData != "" {
				secondLastStreamData = lastStreamData
			}

			lastStreamData = data
			if failure = chatStreamFailure(info, data); failure != nil {
				progress.Frames++
				sr.Stop(nil)
				return
			}
			var decodeErr error
			lastChunk, decodeErr = observeStreamChoices(info, data, seenStreamToolCalls, &streamFunctionCallNames)
			var chunkUsage *dto.Usage
			if decodeErr == nil {
				chunkUsage = lastChunk.Usage
			} else if info.RelayMode == relayconstant.RelayModeChatCompletions {
				sr.Error(decodeErr)
				return
			}
			if !progress.Output && strings.Contains(data, `"refusal"`) {
				progress.Output = hasChatRefusal(common.StringToByteSlice(data), "delta.refusal")
			}
			if chunkUsage != nil && (reportedUsageFrame == "" || service.ValidUsage(chunkUsage)) {
				reportedUsageFrame = data
			}
			if err := processTokenData(info, data, lastChunk, &responseTextBuilder, &toolCount); err != nil {
				sr.Error(err)
			} else {
				progress.Frames++
			}
		}
	})

	info.StreamStatus.RequireTerminal()

	// 处理最后的响应
	shouldSendLastResp := true
	usageFrame := lastStreamData
	if failure != nil {
		// Prior, separately reported usage wins over any trailing error.
		// Without delivered output the error cannot supply billable usage,
		// including cache details read during vendor-specific postprocessing.
		usageFrame = reportedUsageFrame
		billable := chatFrameUsage(usageFrame)
		if billable == nil && (responseTextBuilder.Len() > 0 || toolCount > 0) {
			usageFrame = lastStreamData
			billable = chatFrameUsage(usageFrame)
		}
		if billable != nil {
			usage, containStreamUsage = billable, true
		}
	} else if lastStreamData != "" {
		if err := handleLastResponse(lastChunk, &responseId, &createAt, &systemFingerprint, &model, &usage,
			&containStreamUsage, info, &shouldSendLastResp); err != nil {
			shouldSendLastResp = false
		}
	}

	// 部分兼容网关把完整的累计usage附在倒数第二个事件上，随后发送一个空的最后事件。
	// 仅当最后一个事件没有有效usage时，回退到倒数第二个事件的完整快照。
	if failure == nil && !containStreamUsage && secondLastStreamData != "" {
		var streamResp struct {
			Usage *dto.Usage `json:"usage"`
		}
		err := common.Unmarshal([]byte(secondLastStreamData), &streamResp)
		if err == nil && streamResp.Usage != nil &&
			streamResp.Usage.PromptTokens > 0 &&
			(streamResp.Usage.CompletionTokens > 0 || streamResp.Usage.TotalTokens > 0) {
			usage = dto.MergeUsageNonZero(usage, streamResp.Usage)
			containStreamUsage = true
			usageFrame = secondLastStreamData

			if common.DebugEnabled {
				logger.LogDebug(c, "usage extracted from second last SSE: PromptTokens=%d, CompletionTokens=%d, TotalTokens=%d, InputTokens=%d, OutputTokens=%d",
					usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens,
					usage.InputTokens, usage.OutputTokens)
			}
		}
	}

	if failure == nil && info.RelayFormat == types.RelayFormatOpenAI {
		if shouldSendLastResp {
			_ = sendStreamData(c, info, lastStreamData, lastChunk, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent)
		}
	}

	// Observe the frame actually used by the relay. If settlement had to
	// estimate both totals, retain any partial upstream counters as evidence.
	if containStreamUsage {
		reportedUsageFrame = usageFrame
	}
	if reportedUsageFrame != "" && !info.UsageEvidence.ErrorFrame {
		info.UsageEvidence.ObserveChat(common.StringToByteSlice(reportedUsageFrame))
	}
	// A valid independent snapshot can precede the last two frames when
	// the connection ends without a final usage event.
	if !containStreamUsage && failure == nil && info.StreamStatus.ResponseOutcome() == "" {
		if reported := chatFrameUsage(reportedUsageFrame); reported != nil {
			usage, containStreamUsage, usageFrame = reported, true, reportedUsageFrame
		}
	}
	progress.Output = progress.Output || responseTextBuilder.Len() > 0 || toolCount > 0
	truncated, allowEstimate := progress.Finish(info, true, containStreamUsage)
	if truncated {
		failure = streamFailure(info)
		// Notify before a burst of interrupted requests can queue for recount.
		writeChatStreamFailure(c, info, failure)
	}
	// Do not invent prompt usage for a stream containing only an error.
	// Text, reasoning and tool output already delivered remain billable.
	if !containStreamUsage && allowEstimate {
		usage = estimatedTextUsage(c, info, responseTextBuilder.String())
		if toolCount > 0 {
			usage.CompletionTokens += toolCount * 7
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
			info.UsageEvidence.EstimatedOutput = true
		}
	}

	applyUsagePostProcessing(info, usage, common.StringToByteSlice(usageFrame))

	for _, name := range streamFunctionCallNames {
		info.CountBillableToolCall(dto.BuildInCallFunctionCall, name)
	}

	if failure != nil {
		if !truncated {
			writeChatStreamFailure(c, info, failure)
		}
		return usage, nil
	}
	if info.StreamStatus.EndReason == relaycommon.StreamEndReasonClientGone {
		return usage, nil
	}
	HandleFinalResponse(c, info, lastChunk, responseId, createAt, model, systemFingerprint, usage, containStreamUsage)

	return usage, nil
}

// Only re-read a usage frame on the failure path.
func chatFrameUsage(data string) *dto.Usage {
	var frame struct {
		Usage *dto.Usage `json:"usage"`
	}
	if data == "" || common.UnmarshalJsonStr(data, &frame) != nil || !service.ValidUsage(frame.Usage) {
		return nil
	}
	return frame.Usage
}

// The Chat DTOs omit refusal. Check its exact path only on candidate payloads
// and keep a boolean, never the refusal text.
func hasChatRefusal(data []byte, path string) bool {
	if !bytes.Contains(data, []byte(`"refusal"`)) {
		return false
	}
	refusal := false
	ojson.GetBytesNoCopy(data, "choices").ForEach(func(_, choice ojson.Result) bool {
		value := choice.Get(path)
		refusal = value.Type == ojson.String && value.Str != ""
		return !refusal
	})
	return refusal
}

func observeChatFinish(info *relaycommon.RelayInfo, reason string) {
	switch reason {
	case constant.FinishReasonContentFilter:
		info.UsageEvidence.ContentFilter = true
		info.UsageEvidence.IncompleteReason = "content_filter"
	case constant.FinishReasonLength:
		if !info.UsageEvidence.ContentFilter {
			info.UsageEvidence.IncompleteReason = "length"
		}
	}
}

func observeChatChunk(info *relaycommon.RelayInfo, chunk *dto.ChatCompletionsStreamResponse, data string) {
	evidence := &info.UsageEvidence
	if evidence.ResponseID == "" {
		evidence.ResponseID = relaycommon.UpstreamLogID(chunk.Id)
	}
	if !evidence.Refusal && hasChatRefusal(common.StringToByteSlice(data), "delta.refusal") {
		evidence.Refusal = true
	}
	// Standalone Chat SSE errors have no choices or finish reason. Inspect
	// only their code and type, without retaining the message or changing billing.
	if len(chunk.Choices) == 0 && !evidence.ContentFilter && strings.Contains(data, `"error"`) {
		apiErr := ojson.GetBytesNoCopy(common.StringToByteSlice(data), "error")
		evidence.ContentFilter = apiErr.Get("code").Str == constant.FinishReasonContentFilter ||
			apiErr.Get("type").Str == constant.FinishReasonContentFilter
	}
	for _, choice := range chunk.Choices {
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			info.StreamStatus.MarkCompleted()
			observeChatFinish(info, *choice.FinishReason)
		}
	}
}

func observeChatReply(info *relaycommon.RelayInfo, response *dto.OpenAITextResponse, body []byte) {
	evidence := &info.UsageEvidence
	evidence.ResponseID = relaycommon.UpstreamLogID(response.Id)
	evidence.ObserveChat(body)
	evidence.Refusal = hasChatRefusal(body, "message.refusal")
	for _, choice := range response.Choices {
		observeChatFinish(info, choice.FinishReason)
	}
}

// observeStreamChoices collects billable function call names and health facts,
// and shares the decoded chunk with accounting and rendering.
func observeStreamChoices(info *relaycommon.RelayInfo, data string, seen map[string]struct{}, names *[]string) (*dto.ChatCompletionsStreamResponse, error) {
	var streamResponse dto.ChatCompletionsStreamResponse
	if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
		return nil, err
	}
	observeChatChunk(info, &streamResponse, data)
	for _, choice := range streamResponse.Choices {
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			if *choice.FinishReason == constant.FinishReasonContentFilter {
				info.PerformanceBusinessRejection = true
			}
		}
		for i, tc := range choice.Delta.ToolCalls {
			name := strings.TrimSpace(tc.Function.Name)
			if name == "" {
				continue
			}
			toolIdx := i
			if tc.Index != nil {
				toolIdx = *tc.Index
			}
			fallbackKey := fmt.Sprintf("index\x00%d\x00%d\x00%s", choice.Index, toolIdx, name)
			activeKey := fmt.Sprintf("active\x00%d\x00%d\x00%s", choice.Index, toolIdx, name)
			callID := strings.TrimSpace(tc.ID)
			if callID != "" {
				idKey := fmt.Sprintf("id\x00%d\x00%s", choice.Index, callID)
				if _, ok := seen[idKey]; ok {
					continue
				}
				seen[idKey] = struct{}{}
				seen[activeKey] = struct{}{}
				if _, delayedID := seen[fallbackKey]; delayedID {
					delete(seen, fallbackKey)
					continue
				}
			} else {
				if _, ok := seen[fallbackKey]; ok {
					continue
				}
				if _, ok := seen[activeKey]; ok {
					continue
				}
				seen[fallbackKey] = struct{}{}
				seen[activeKey] = struct{}{}
			}
			*names = append(*names, name)
		}
	}
	return &streamResponse, nil
}

func OpenaiHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	var simpleResponse dto.OpenAITextResponse
	responseBody, err := service.ReadUpstreamResponseBody(resp)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	logger.LogDebug(c, "upstream response body: %s", responseBody)
	// Unmarshal to simpleResponse
	if info.ChannelType == constant.ChannelTypeOpenRouter && info.ChannelOtherSettings.IsOpenRouterEnterprise() {
		// 尝试解析为 openrouter enterprise
		var enterpriseResponse openrouter.OpenRouterEnterpriseResponse
		err = common.Unmarshal(responseBody, &enterpriseResponse)
		if err != nil {
			return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
		if enterpriseResponse.Success {
			responseBody = enterpriseResponse.Data
		} else {
			logger.LogError(c, common.LogText("openrouter enterprise response success=false, data: %s", enterpriseResponse.Data))
			return nil, types.NewOpenAIError(fmt.Errorf("openrouter response success=false"), types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
	}

	err = common.Unmarshal(responseBody, &simpleResponse)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	observeChatReply(info, &simpleResponse, responseBody)
	if replyErr := chatReplyError(info, &simpleResponse, resp.StatusCode); replyErr != nil {
		return nil, replyErr
	}

	info.ObserveResponseModel(simpleResponse.Model)
	for _, choice := range simpleResponse.Choices {
		if choice.FinishReason == constant.FinishReasonContentFilter {
			info.PerformanceBusinessRejection = true
			common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "openai_finish_reason=content_filter")
			break
		}
	}

	var generated strings.Builder
	missingOutput := simpleResponse.Usage.CompletionTokens == 0 && simpleResponse.Usage.BillingUsage == nil &&
		(!info.UsageEvidence.HasUsage || info.UsageEvidence.Output < 0)
	for _, choice := range simpleResponse.Choices {
		if missingOutput {
			generated.WriteString(choice.Message.StringContent())
			generated.WriteString(choice.Message.GetReasoningContent())
		}
		for _, tc := range choice.Message.ParseToolCalls() {
			if missingOutput {
				generated.WriteString(tc.Function.Name)
				generated.WriteString(tc.Function.Arguments)
			}
			info.CountBillableToolCall(dto.BuildInCallFunctionCall, tc.Function.Name)
		}
	}
	info.ApplyVendorToolUsage(responseBody)

	forceFormat := false
	if info.ChannelSetting.ForceFormat {
		forceFormat = true
	}

	usageModified := false
	if simpleResponse.Usage.PromptTokens == 0 && simpleResponse.Usage.BillingUsage == nil {
		simpleResponse.Usage.PromptTokens = info.FallbackPromptTokens()
		info.UsageEvidence.EstimatedInput = simpleResponse.Usage.PromptTokens > 0
		usageModified = true
	}
	if missingOutput && generated.Len() > 0 {
		simpleResponse.Usage.CompletionTokens = tokenkit.Count(service.ResponseTokenModel(info), generated.String())
		info.UsageEvidence.EstimatedOutput = simpleResponse.Usage.CompletionTokens > 0
		usageModified = true
	}
	if usageModified {
		simpleResponse.Usage.TotalTokens = simpleResponse.Usage.PromptTokens + simpleResponse.Usage.CompletionTokens
	}

	applyUsagePostProcessing(info, &simpleResponse.Usage, responseBody)

	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		if usageModified {
			usageJSON, err := common.Marshal(simpleResponse.Usage)
			if err != nil {
				return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
			}
			responseBody, err = ojson.SetRawBytes(responseBody, "usage", usageJSON)
			if err != nil {
				return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
			}
		}
		if forceFormat {
			responseBody, err = common.Marshal(simpleResponse)
			if err != nil {
				return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
			}
		} else {
			break
		}
	case types.RelayFormatClaude:
		convertResult, err := service.ConvertResponse(c, info, types.RelayFormatClaude, &simpleResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		claudeRespStr, err := common.Marshal(convertResult.Value)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responseBody = claudeRespStr
	case types.RelayFormatGemini:
		convertResult, err := service.ConvertResponse(c, info, types.RelayFormatGemini, &simpleResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		geminiRespStr, err := common.Marshal(convertResult.Value)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responseBody = geminiRespStr
	}

	service.IOCopyBytesGracefully(c, resp, responseBody)

	return &simpleResponse.Usage, nil
}
