package openai

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/tokenkit"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

func OaiResponsesHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	// read response body
	var responsesResponse dto.OpenAIResponsesResponse
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	err = common.Unmarshal(responseBody, &responsesResponse)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	info.UsageEvidence.ObserveResponses(responseBody, false, &responsesResponse)
	if replyErr := responsesReplyError(info, &responsesResponse, resp.StatusCode); replyErr != nil {
		return nil, replyErr
	}

	info.ObserveResponseModel(responsesResponse.Model)
	responseBody = rewriteSGLangResponsesCreatedAt(info, responseBody, "created_at", responsesResponse.CreatedAt)

	// 写入新的 response body
	service.IOCopyBytesGracefully(c, resp, responseBody)

	// compute usage
	usage := &dto.Usage{}
	service.ApplyResponsesUsage(usage, responsesResponse.Usage)
	if usage.BillingUsage == nil && (usage.PromptTokens == 0 || usage.CompletionTokens == 0) {
		fillResponsesUsage(c, info, &responsesResponse, responseBody, usage)
	}
	// Count actual tool invocations from Output (not tool declarations).
	for _, output := range responsesResponse.Output {
		switch output.Type {
		case dto.BuildInCallWebSearchCall:
			info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
		case dto.BuildInCallFileSearchCall:
			info.CountBillableToolCall(dto.BuildInCallFileSearchCall, "")
		case dto.BuildInCallFunctionCall:
			info.CountBillableToolCall(dto.BuildInCallFunctionCall, output.Name)
		}
	}
	info.ApplyVendorToolUsage(responseBody)

	imageCounter := &relaycommon.ImageGenerationCallCounter{}
	for i := range responsesResponse.Output {
		imageCounter.Observe(&responsesResponse.Output[i], &i)
	}
	imageCounter.Commit(info)

	return usage, nil
}

// A Go int cannot distinguish a missing counter from an upstream zero. Inspect
// the actual fields before filling either side, without rewriting the reply.
func fillResponsesUsage(c *gin.Context, info *relaycommon.RelayInfo, response *dto.OpenAIResponsesResponse, raw []byte, usage *dto.Usage) {
	wire := ojson.GetBytesNoCopy(raw, "usage")
	missingInput := wire.Get("input_tokens").Type == ojson.Null
	missingOutput := wire.Get("output_tokens").Type == ojson.Null
	if !missingInput && !missingOutput {
		if usage.PromptTokens == 0 && usage.CompletionTokens == 0 {
			_, observed := generatedResponseText(response, raw)
			info.UsageEvidence.Review = &relaycommon.UsageReview{Reason: "explicit_zero", OutputObserved: observed}
		}
		return
	}
	review := &relaycommon.UsageReview{Reason: "partial_usage"}
	info.UsageEvidence.Review = review
	if missingInput && missingOutput {
		review.Reason = "missing_usage"
	}
	switch string(response.Status) {
	case "", "null", `"completed"`, `"incomplete"`:
	default:
		review.Reason = "no_completed_result"
		return
	}
	if e := response.GetOpenAIError(); e != nil && (e.Code != nil || e.Type != "" || e.Message != "") {
		review.Reason = "response_error"
		return
	}

	text, observed := generatedResponseText(response, raw)
	review.OutputObserved = observed
	if !observed && usage.CompletionTokens <= 0 {
		review.Reason = "no_output"
		return
	}
	if missingInput {
		usage.PromptTokens = info.FallbackPromptTokens()
		info.UsageEvidence.EstimatedInput = usage.PromptTokens > 0
	}
	if missingOutput && text != "" {
		model := cmp.Or(info.GetOriginModelName(), info.GetUpstreamModelName())
		usage.CompletionTokens = tokenkit.Count(model, text)
		info.UsageEvidence.EstimatedOutput = usage.CompletionTokens > 0
	}
	if info.UsageEvidence.EstimatedInput || info.UsageEvidence.EstimatedOutput {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		common.SetContextKey(c, constant.ContextKeyLocalCountTokens, true)
	}
}

// Read only generated output. Never tokenize a tool's returned data,
// annotations, image bytes, hidden reasoning or the entire response JSON.
func generatedResponseText(response *dto.OpenAIResponsesResponse, raw []byte) (string, bool) {
	var text strings.Builder
	var observed bool
	for i := range response.Output {
		item := &response.Output[i]
		if item.Status == "failed" || item.Status == "cancelled" || item.Status == "in_progress" {
			continue
		}
		switch item.Type {
		case "message", "reasoning":
			if item.Role != "" && item.Role != "assistant" {
				continue
			}
			for j, part := range item.Content {
				switch part.Type {
				case "output_text", "reasoning_text":
					text.WriteString(part.Text)
				case "refusal":
					value := ojson.GetBytesNoCopy(raw, fmt.Sprintf("output.%d.content.%d.refusal", i, j))
					text.WriteString(value.Str)
				}
			}
			for _, part := range item.Summary {
				text.WriteString(part.Text)
			}
		case dto.BuildInCallFunctionCall, "mcp_call":
			text.WriteString(item.Name)
			text.WriteString(dto.ResponsesArgumentsString(item.Arguments))
		case "custom_tool_call":
			text.WriteString(item.Name)
			text.WriteString(dto.ResponsesArgumentsString(item.Input))
		case "code_interpreter_call":
			text.WriteString(dto.ResponsesArgumentsString(item.Code))
		case dto.BuildInCallWebSearchCall, dto.BuildInCallFileSearchCall, "computer_call":
			observed = true
		case dto.ResponsesOutputTypeImageGenerationCall:
			observed = observed || item.Status == "completed" && item.Result != ""
		}
	}
	return text.String(), observed || text.Len() != 0
}

func OaiResponsesStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		logger.LogError(c, common.LogText("invalid response or response body"))
		return nil, types.NewError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse)
	}

	defer service.CloseResponseBodyGracefully(resp)

	accumulator := service.NewResponsesUsageAccumulator(info)

	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {

		// 检查当前数据是否包含 completed 状态和 usage 信息
		var streamResponse dto.ResponsesStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
			sr.Error(err)
			return
		}
		if streamResponse.Response != nil {
			data = string(rewriteSGLangResponsesCreatedAt(info, []byte(data), "response.created_at", streamResponse.Response.CreatedAt))
		}
		accumulator.Observe(&streamResponse, common.StringToByteSlice(data))
		if err := helper.ResponseChunkData(c, streamResponse, data); err != nil {
			sr.Stop(err)
			return
		}
		if (streamResponse.Type == "response.completed" || streamResponse.Type == "response.done") &&
			streamResponse.Response != nil && info.StreamStatus.ResponseOutcome() == string(relaycommon.ResponseOutcomeCompleted) {
			sr.Done()
		}
	})

	common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, info.StreamStatus)
	info.StreamStatus.RequireTerminal()
	usage := accumulator.Finish()
	if accumulator.Truncated() {
		// The SSE transport is committed. Never append a success event or
		// replay this request merely because a terminal event was missing.
		_ = helper.ResponseChunkData(c, dto.ResponsesStreamResponse{Type: "error"},
			`{"type":"error","code":"upstream_stream_truncated","message":"Upstream response stream was interrupted"}`)
	}
	if outcome := info.StreamStatus.OutcomeSnapshot(); outcome.Response == relaycommon.ResponseOutcomeFailed {
		logger.LogWarn(c, "responses_stream_failed channel_id=%d upstream_http_status=%d end_reason=%q error_code=%q error_type=%q upstream_request_id=%q response_id=%q",
			info.GetChannelID(), resp.StatusCode, outcome.EndReason, relaycommon.StreamDiagnosticToken(outcome.ErrorCode),
			relaycommon.StreamDiagnosticToken(outcome.ErrorType), service.UpstreamRequestID(resp.Header), info.UsageEvidence.ResponseID)
	}
	return usage, nil
}

func rewriteSGLangResponsesCreatedAt(info *relaycommon.RelayInfo, payload []byte, path string, createdAt dto.IntValue) []byte {
	if info.GetChannelType() != constant.ChannelTypeSGLang {
		return payload
	}
	if !ojson.GetBytes(payload, path).Exists() {
		return payload
	}
	patched, err := ojson.SetBytes(payload, path, int(createdAt))
	if err != nil {
		return payload
	}
	return patched
}
