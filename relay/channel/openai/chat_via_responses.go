package openai

import (
	"bufio"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

func OaiResponsesToChatHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		return nil, types.NewOpenAIError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}

	var responsesResp dto.OpenAIResponsesResponse
	body, err := service.ReadUpstreamResponseBody(resp)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}

	if err := common.Unmarshal(body, &responsesResp); err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	info.UsageEvidence.ObserveResponses(body, false, &responsesResp)
	if replyErr := responsesReplyError(info, &responsesResp, resp.StatusCode); replyErr != nil {
		return nil, replyErr
	}

	info.ObserveResponseModel(responsesResp.Model)
	responseValue, usage, err := convertResponsesResponseForClient(c, info, &responsesResp)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	responseBody, err := common.Marshal(responseValue)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeJsonMarshalFailed, http.StatusInternalServerError)
	}

	var tools service.ResponsesToolUsage
	tools.ObserveResult(info, &responsesResp, body)
	tools.Commit(info)
	service.IOCopyBytesGracefully(c, resp, responseBody)
	return usage, nil
}

// Inspect the original Responses events before conversion can replace the
// response ID or synthesize a terminal event and estimated usage.
func observeConvertedResponse(info *relaycommon.RelayInfo, event *dto.ResponsesStreamResponse, data string) *types.NewAPIError {
	if r := event.Response; r != nil {
		info.ObserveResponseModel(r.Model)
		if info.UsageEvidence.ResponseID == "" {
			info.UsageEvidence.ResponseID = relaycommon.UpstreamLogID(r.ID)
		}
	}
	// Do not inspect or lock the stream outcome on each ordinary text delta.
	if event.Response == nil && len(event.Error) == 0 {
		switch event.Type {
		case "response.output_text.delta", "response.function_call_arguments.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			return nil
		}
	}
	service.ObserveResponsesOutcome(info, event)
	switch event.Type {
	case "response.refusal.delta", "response.refusal.done":
		info.UsageEvidence.Refusal = true
	case "error", "response.error":
		info.UsageEvidence.ObserveResponsesError(common.StringToByteSlice(data), event.Response)
	case "response.completed", "response.done", "response.incomplete", "response.failed", "response.cancelled", "response.canceled":
		if event.Type == "response.incomplete" {
			info.UsageEvidence.Incomplete = true
		}
		if event.Response != nil {
			info.UsageEvidence.ObserveResponses(common.StringToByteSlice(data), true, event.Response)
		}
	}
	if info.StreamStatus.ResponseFailed() {
		return streamFailure(info)
	}
	return nil
}

func OaiResponsesToChatBufferedStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		return nil, types.NewOpenAIError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}
	// Buffered SSE bypasses the normal stream scanner. Bound idle reads and
	// close even a custom transport's blocked reader on client disconnect.
	closeBody := sync.OnceFunc(func() { service.CloseResponseBodyGracefully(resp) })
	defer closeBody()
	timeout := time.Duration(constant.StreamingTimeout) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	idle := time.NewTimer(timeout)
	defer idle.Stop()
	var timedOut atomic.Bool
	done := make(chan struct{})
	defer close(done)
	clientDone := c.Request.Context().Done()
	go func() {
		select {
		case <-done:
			return
		case <-clientDone:
			select {
			case <-done:
				return
			case <-idle.C:
			case <-time.After(service.UpstreamUsageGrace):
			}
		case <-idle.C:
			timedOut.Store(true)
		}
		closeBody()
	}()

	info.UsageEvidence.Observed = true
	info.StreamStatus = relaycommon.NewStreamStatus()
	info.StreamStatus.RequireTerminal()
	accumulator := relayconvert.NewResponsesBufferedAccumulator()
	var progress service.StreamProgress
	var tools service.ResponsesToolUsage
	var finalResponse *dto.OpenAIResponsesResponse
	var streamErr *types.NewAPIError

	scanner := helper.NewStreamScanner(resp.Body)
	scanner.Split(bufio.ScanLines)
	for scanner.Scan() {
		idle.Reset(timeout)
		line := scanner.Text()
		if len(line) < 6 || line[:5] != "data:" {
			continue
		}
		data := line[5:]
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			if data == "[DONE]" {
				break
			}
			continue
		}

		var streamResp dto.ResponsesStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResp); err != nil {
			info.StreamStatus.RecordError("invalid upstream event")
			break
		}
		progress.ObserveResponse(&streamResp)
		tools.Observe(info, &streamResp, common.StringToByteSlice(data))
		if streamErr = observeConvertedResponse(info, &streamResp, data); streamErr != nil {
			break
		}
		accumulator.ProcessEvent(&streamResp)
		switch streamResp.Type {
		case "response.completed", "response.done", "response.incomplete":
			finalResponse = streamResp.Response
			if streamResp.Type == "response.incomplete" {
				if finalResponse == nil {
					finalResponse = &dto.OpenAIResponsesResponse{}
				}
				if len(finalResponse.Status) == 0 {
					finalResponse.Status = []byte(`"incomplete"`)
				}
			}
		}
		if finalResponse != nil {
			break
		}
	}
	if streamErr != nil {
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonHandlerStop, nil)
		progress.Finish(info, false, false)
		return nil, streamErr
	}
	if finalResponse == nil {
		end := relaycommon.StreamEndReasonEOF
		if c.Request.Context().Err() != nil {
			end = relaycommon.StreamEndReasonClientGone
		} else if timedOut.Load() {
			end = relaycommon.StreamEndReasonTimeout
		} else if scanner.Err() != nil || info.StreamStatus.HasErrors() {
			end = relaycommon.StreamEndReasonScannerErr
		}
		info.StreamStatus.SetEndReason(end, nil)
		progress.Finish(info, false, false)
		err := fmt.Errorf("upstream response stream ended without a final response")
		if end == relaycommon.StreamEndReasonClientGone || c.Writer.Written() ||
			info.StreamStatus.ResponseOutcome() == string(relaycommon.ResponseOutcomeCancelled) {
			return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponse, http.StatusBadGateway, types.ErrOptionWithSkipRetry())
		}
		// Retry only if the current request policy allows a 502.
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponse, http.StatusBadGateway)
	}
	info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
	accumulator.SupplementResponseOutput(finalResponse)

	responseValue, usage, err := convertResponsesResponseForClient(c, info, finalResponse)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	responseBody, err := common.Marshal(responseValue)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeJsonMarshalFailed, http.StatusInternalServerError)
	}

	tools.Commit(info)
	service.IOCopyBytesGracefully(c, resp, responseBody)
	return usage, nil
}

func convertResponsesResponseForClient(c *gin.Context, info *relaycommon.RelayInfo, response *dto.OpenAIResponsesResponse) (any, *dto.Usage, error) {
	if responseID := helper.GetResponseID(c); responseID != "" {
		response.ID = responseID
	}

	usage := relayconvert.UsageFromResponsesUsage(response.Usage)
	if usage == nil || usage.TotalTokens == 0 {
		text := service.ExtractOutputTextFromResponses(response)
		usage = estimatedTextUsage(c, info, text)
		response.Usage = relayconvert.UsageFromChatUsage(usage)
	}

	result, err := service.ConvertResponse(c, info, info.RelayFormat, response)
	if err != nil {
		return nil, nil, err
	}
	if result.Usage != nil && result.Usage.TotalTokens != 0 {
		usage = result.Usage
	}
	return result.Value, usage, nil
}

func OaiResponsesToChatStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (resultUsage *dto.Usage, resultErr *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		return nil, types.NewOpenAIError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}

	defer service.CloseResponseBodyGracefully(resp)

	info.UsageEvidence.Observed = true
	responseId := helper.GetResponseID(c)
	createAt := time.Now().Unix()
	state, err := relayconvert.NewResponseStreamState(types.RelayFormatOpenAIResponses, info.RelayFormat, relayconvert.ResponseStreamOptions{
		ID:      responseId,
		Model:   info.UpstreamModelName,
		Created: createAt,
	})
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}
	streamErr := (*types.NewAPIError)(nil)
	var progress service.StreamProgress
	var tools service.ResponsesToolUsage
	defer func() {
		if resultUsage != nil && resultErr == nil {
			tools.Commit(info)
		}
	}()
	// upstreamFailed records a response.failed / response.error event and
	// failedUsage the usage it reported, if any.
	upstreamFailed := false
	var standaloneError bool
	var failedUsage *dto.Usage

	if info.RelayFormat == types.RelayFormatClaude && info.ClaudeConvertInfo == nil {
		info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{LastMessagesType: relaycommon.LastMessageTypeNone}
	}

	// writeFailed stops the stream after a failed client write. When the client
	// went away the upstream already produced output, so the request settles
	// normally instead of failing; any other write error stays a server error.
	writeFailed := func(err error) bool {
		if c.Request.Context().Err() != nil {
			info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonClientGone, err)
			return false
		}
		streamErr = types.NewOpenAIError(err, types.ErrorCodeBadResponse, http.StatusInternalServerError)
		return false
	}

	sendGeminiResponse := func(geminiResponse *dto.GeminiChatResponse) bool {
		if geminiResponse == nil {
			return true
		}
		geminiResponseStr, err := common.Marshal(geminiResponse)
		if err != nil {
			streamErr = types.NewOpenAIError(err, types.ErrorCodeJsonMarshalFailed, http.StatusInternalServerError)
			return false
		}
		c.Render(-1, common.CustomEvent{Data: "data: " + string(geminiResponseStr)})
		_ = helper.FlushWriter(c)
		return true
	}

	sendStreamResult := func(result relayconvert.ResponseResult) bool {
		switch value := result.Value.(type) {
		case dto.ChatCompletionsStreamResponse:
			if len(value.Choices) == 0 && value.Usage == nil {
				return true
			}
			if err := helper.ObjectData(c, &value); err != nil {
				return writeFailed(err)
			}
			return true
		case *dto.ChatCompletionsStreamResponse:
			if value == nil || (len(value.Choices) == 0 && value.Usage == nil) {
				return true
			}
			if err := helper.ObjectData(c, value); err != nil {
				return writeFailed(err)
			}
			return true
		case dto.ClaudeResponse:
			if err := helper.ClaudeData(c, value); err != nil {
				return writeFailed(err)
			}
			return true
		case *dto.ClaudeResponse:
			if value == nil {
				return true
			}
			if err := helper.ClaudeData(c, *value); err != nil {
				return writeFailed(err)
			}
			return true
		case dto.GeminiChatResponse:
			return sendGeminiResponse(&value)
		case *dto.GeminiChatResponse:
			return sendGeminiResponse(value)
		default:
			streamErr = types.NewOpenAIError(fmt.Errorf("unsupported converted stream response type %T", result.Value), types.ErrorCodeBadResponse, http.StatusInternalServerError)
			return false
		}
	}

	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		if streamErr != nil {
			stopStream(sr, streamErr)
			return
		}

		var streamResp dto.ResponsesStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResp); err != nil {
			sr.Error(err)
			return
		}
		progress.ObserveResponse(&streamResp)
		tools.Observe(info, &streamResp, common.StringToByteSlice(data))

		if streamErr = observeConvertedResponse(info, &streamResp, data); streamErr != nil {
			upstreamFailed = true
			standaloneError = streamResp.Type == "error" || streamResp.Type == "response.error"
			if streamResp.Response != nil {
				failedUsage = streamResp.Response.Usage
			}
			// The protocol failure is already recorded. Do not overwrite its
			// actual status with the synthetic HTTP status of an error reply.
			sr.Stop(nil)
			return
		}

		results, err := service.ConvertStreamResponseChunk(c, info, state, &streamResp)
		if err != nil {
			streamErr = types.NewOpenAIError(err, types.ErrorCodeBadResponse, http.StatusInternalServerError)
			stopStream(sr, streamErr)
			return
		}
		for _, result := range results {
			if !sendStreamResult(result) {
				stopStream(sr, streamErr)
				return
			}
		}
	})

	info.StreamStatus.RequireTerminal()
	progress.Output = progress.Output || state.UsageText() != ""
	truncated, allowEstimate := progress.Finish(info, false, service.ValidUsage(state.Usage()))
	if streamErr != nil {
		if !upstreamFailed || state.UsageText() == "" && !c.Writer.Written() {
			return nil, streamErr
		}
		// Already streaming: send one protocol error, never a successful stop
		// or a fresh JSON response. Empty role/metadata frames are not output.
		writeChatStreamFailure(c, info, streamErr)
		if standaloneError && service.ValidUsage(state.Usage()) {
			// An earlier independent usage snapshot remains authoritative.
			return state.Usage(), nil
		}
		if state.UsageText() == "" {
			// No delivered text or tool output. Preserve any actual terminal
			// usage, but do not bill unverified counters in a standalone error.
			if standaloneError {
				return &dto.Usage{}, nil
			}
			return relayconvert.UsageFromResponsesUsage(failedUsage), nil
		}
		usage := relayconvert.UsageFromResponsesUsage(failedUsage)
		if usage.TotalTokens == 0 {
			usage = state.Usage()
		}
		if usage == nil || usage.TotalTokens == 0 {
			usage = estimatedTextUsage(c, info, state.UsageText())
		} else if usage.CompletionTokens == 0 || usage.PromptTokens == 0 {
			if usage.CompletionTokens == 0 {
				estimate := service.ResponseText2Usage(c, state.UsageText(), service.ResponseTokenModel(info), 0)
				usage.CompletionTokens = estimate.CompletionTokens
				info.UsageEvidence.EstimatedOutput = usage.CompletionTokens > 0
			}
			// A converted upstream billing snapshot is authoritative at
			// settlement. A prompt guess on the outer DTO would be ignored
			// and would falsely label this bill as locally estimated.
			if usage.PromptTokens == 0 && usage.BillingUsage == nil {
				usage.PromptTokens = info.FallbackPromptTokens()
				info.UsageEvidence.EstimatedInput = usage.PromptTokens > 0
			}
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
			if usage.BillingUsage != nil {
				usage.BillingUsage = dto.CloneBillingUsageWithEstimatedCompletion(usage.BillingUsage, usage.CompletionTokens)
			}
		}
		return usage, nil
	}

	usage := state.Usage()
	if truncated {
		writeChatStreamFailure(c, info, streamFailure(info))
	}
	if usage == nil || usage.TotalTokens == 0 {
		if !allowEstimate {
			return &dto.Usage{}, nil
		}
		usage = estimatedTextUsage(c, info, state.UsageText())
		state.SetUsage(usage)
	}
	if truncated || info.StreamStatus.EndReason == relaycommon.StreamEndReasonClientGone {
		return usage, nil
	}

	if info.RelayFormat == types.RelayFormatClaude && info.ClaudeConvertInfo != nil {
		info.ClaudeConvertInfo.Usage = usage
	}
	finalResults, err := service.FinalizeStreamResponse(c, info, state)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}
	for _, result := range finalResults {
		if !sendStreamResult(result) {
			if streamErr != nil {
				return nil, streamErr
			}
			return usage, nil
		}
	}
	if info.RelayFormat == types.RelayFormatOpenAI && info.ShouldIncludeUsage && usage != nil {
		if err := helper.ObjectData(c, helper.GenerateFinalUsageResponse(responseId, createAt, info.UpstreamModelName, *usage)); err != nil {
			writeFailed(err)
			if streamErr != nil {
				return nil, streamErr
			}
			return usage, nil
		}
	}

	if info.RelayFormat == types.RelayFormatOpenAI {
		helper.Done(c)
	}
	return usage, nil
}
