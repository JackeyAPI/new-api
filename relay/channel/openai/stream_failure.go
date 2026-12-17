package openai

import (
	"cmp"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// A protocol error is already a terminal event, even if upstream HTTP is 200.
// Never expose upstream free text via the status or the relay error log.
func streamFailure(info *relaycommon.RelayInfo) *types.NewAPIError {
	outcome := info.StreamStatus.OutcomeSnapshot()
	return types.WithOpenAIError(types.OpenAIError{
		Code:    cmp.Or(relaycommon.StreamDiagnosticToken(outcome.ErrorCode), relaycommon.StreamDiagnosticToken(outcome.ErrorType), "server_error"),
		Type:    cmp.Or(relaycommon.StreamDiagnosticToken(outcome.ErrorType), "upstream_error"),
		Message: "upstream response stream failed",
	}, http.StatusBadGateway, types.ErrOptionWithSkipRetry())
}

// Some compatible gateways serialize an empty error object on every delta.
// Null and whitespace are placeholders. Numeric error codes are meaningful.
func meaningfulErrorField(value ojson.Result) bool {
	return value.Type == ojson.Number || value.Type == ojson.String && strings.TrimSpace(value.Str) != ""
}

// Only inspect the top-level error envelope. Ordinary deltas, including tool
// payloads containing the word "error", must pass through unchanged.
func chatStreamFailure(info *relaycommon.RelayInfo, data string) *types.NewAPIError {
	if !strings.Contains(data, `"error"`) && !strings.Contains(data, `"response.error"`) && !strings.Contains(data, `"response.failed"`) {
		return nil
	}
	raw := common.StringToByteSlice(data)
	kind := ojson.GetBytesNoCopy(raw, "type").Str
	apiErr := ojson.GetBytesNoCopy(raw, "error")
	if kind == "response.failed" || kind == "response.error" {
		if nested := ojson.GetBytesNoCopy(raw, "response.error"); nested.IsObject() {
			apiErr = nested
		}
	} else if kind != "error" {
		hasError := apiErr.IsObject() && (meaningfulErrorField(apiErr.Get("type")) || meaningfulErrorField(apiErr.Get("code")) || meaningfulErrorField(apiErr.Get("message"))) ||
			meaningfulErrorField(apiErr)
		if !hasError {
			return nil
		}
	}
	if info.UsageEvidence.ResponseID == "" {
		info.UsageEvidence.ResponseID = relaycommon.UpstreamLogID(ojson.GetBytesNoCopy(raw, "id").Str)
	}
	info.UsageEvidence.ObserveErrorUsage(raw)
	code := cmp.Or(strings.TrimSpace(apiErr.Get("code").String()), strings.TrimSpace(ojson.GetBytesNoCopy(raw, "code").String()))
	errType := strings.TrimSpace(apiErr.Get("type").Str)
	if code == constant.FinishReasonContentFilter || errType == constant.FinishReasonContentFilter {
		info.UsageEvidence.ContentFilter = true
	}
	info.StreamStatus.MarkFailed(relaycommon.StreamDiagnosticToken(code), relaycommon.StreamDiagnosticToken(errType), 0)
	return streamFailure(info)
}

func writeChatStreamFailure(c *gin.Context, info *relaycommon.RelayInfo, failure *types.NewAPIError) {
	common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, info.StreamStatus)
	if info.RelayFormat == types.RelayFormatClaude {
		_ = helper.ClaudeData(c, dto.ClaudeResponse{Type: "error", Error: failure.ToClaudeError()})
		return
	}
	_ = helper.ObjectData(c, gin.H{"error": failure.ToOpenAIError()})
}

// This helper only replaces missing totals. Record the two sides independently:
// an empty output or disabled input estimate supplies no local tokens.
func estimatedTextUsage(c *gin.Context, info *relaycommon.RelayInfo, text string) *dto.Usage {
	u := service.ResponseText2Usage(c, text, service.ResponseTokenModel(info), info.FallbackPromptTokens())
	info.UsageEvidence.EstimatedInput = u.PromptTokens > 0
	info.UsageEvidence.EstimatedOutput = u.CompletionTokens > 0
	return u
}

// A provider may return HTTP 200 with an untyped error instead of a result.
// Preserve normal typed-error handling and any partial output or real usage.
// Reject only empty failures before conversion can synthesize a stop or usage.
func chatReplyError(info *relaycommon.RelayInfo, r *dto.OpenAITextResponse, status int) *types.NewAPIError {
	e := r.GetOpenAIError()
	if e != nil && e.Type != "" {
		return types.WithOpenAIError(*e, status)
	}
	if e == nil || e.Code == nil && e.Message == "" || hasReplyUsage(&r.Usage) || info.UsageEvidence.Refusal {
		return nil
	}
	for _, choice := range r.Choices {
		if choice.Message.StringContent() != "" || choice.Message.GetReasoningContent() != "" || len(choice.Message.ParseToolCalls()) > 0 {
			return nil
		}
	}
	return emptyReplyError(info, e)
}

func responsesReplyError(info *relaycommon.RelayInfo, r *dto.OpenAIResponsesResponse, status int) *types.NewAPIError {
	e := r.GetOpenAIError()
	if e != nil && e.Type != "" {
		return types.WithOpenAIError(*e, status)
	}
	if string(r.Status) != `"failed"` && (e == nil || e.Code == nil && e.Message == "") {
		return nil
	}
	if hasReplyUsage(r.Usage) || info.UsageEvidence.Refusal {
		return nil
	}
	for _, item := range r.Output {
		if item.Type != "message" || len(item.Summary) > 0 {
			return nil // includes tools and reasoning
		}
		for _, part := range item.Content {
			if part.Type != "output_text" || part.Text != "" {
				return nil
			}
		}
	}
	return emptyReplyError(info, e)
}

func hasReplyUsage(u *dto.Usage) bool {
	return u != nil && (u.TotalTokens > 0 || u.PromptTokens > 0 || u.CompletionTokens > 0 || u.InputTokens > 0 || u.OutputTokens > 0 || u.BillingUsage != nil)
}

func emptyReplyError(info *relaycommon.RelayInfo, e *types.OpenAIError) *types.NewAPIError {
	var code string
	if e != nil {
		code, _ = e.Code.(string)
	}
	if code == constant.FinishReasonContentFilter {
		info.UsageEvidence.ContentFilter = true
	}
	return types.WithOpenAIError(types.OpenAIError{
		Code:    cmp.Or(relaycommon.StreamDiagnosticToken(code), "server_error"),
		Type:    "upstream_error",
		Message: "upstream returned an empty failure",
	}, http.StatusBadGateway, types.ErrOptionWithSkipRetry())
}
