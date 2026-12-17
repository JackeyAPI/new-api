package service

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/tokenkit"
)

// ResponseTokenModel prefers the model that actually generated the output.
// A provider-specific deployment ID may hide the tokenizer family.
func ResponseTokenModel(info *relaycommon.RelayInfo) string {
	upstream := info.GetUpstreamModelName()
	if upstream == "" || tokenkit.ModelFamily(upstream) == tokenkit.FamilyUnknown && tokenkit.ModelFamily(info.GetOriginModelName()) != tokenkit.FamilyUnknown {
		return info.GetOriginModelName()
	}
	return upstream
}

// StreamProgress belongs to one attempt, not the whole request. The scanner's
// raw line count includes malformed frames and may span multiple attempts.
type StreamProgress struct {
	Frames int
	Output bool
}

func (p *StreamProgress) ObserveResponse(event *dto.ResponsesStreamResponse) {
	p.Frames++
	if p.Output {
		return
	}
	switch event.Type {
	case "response.output_text.delta", "response.function_call_arguments.delta",
		"response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.refusal.delta",
		"response.custom_tool_call_input.delta", "response.audio.delta", "response.output_audio.delta":
		p.Output = event.Delta != ""
	case "response.output_text.done", "response.reasoning_summary_text.done", "response.reasoning_text.done":
		p.Output = event.Text != nil && *event.Text != ""
	case "response.function_call_arguments.done":
		p.Output = event.Arguments != nil && *event.Arguments != ""
	case dto.ResponsesOutputTypeItemAdded, dto.ResponsesOutputTypeItemDone:
		if item := event.Item; item != nil {
			switch item.Type {
			case dto.BuildInCallFunctionCall, "custom_tool_call":
				p.Output = item.Name != "" || len(item.Arguments) > 0 || len(item.Input) > 0
			case dto.BuildInCallWebSearchCall, dto.BuildInCallFileSearchCall, "mcp_call", "code_interpreter_call", "computer_call":
				p.Output = event.Type == dto.ResponsesOutputTypeItemDone && item.Status != "failed"
			case dto.ResponsesOutputTypeImageGenerationCall:
				p.Output = item.Status == "completed" && item.Result != ""
			case "message", "reasoning":
				for _, part := range item.Content {
					p.Output = p.Output || part.Text != ""
				}
				for _, part := range item.Summary {
					p.Output = p.Output || part.Text != ""
				}
			}
		}
	}
}

// A completed stream can still be missing its usage. Keep this separate from
// both transport truncation and an explicitly reported zero.
func (p StreamProgress) reviewTerminal(info *relaycommon.RelayInfo) {
	e := &info.UsageEvidence
	if e.Review != nil || !e.Observed {
		return
	}
	var reason string
	switch {
	case !e.HasUsage:
		reason = "missing_usage"
	case e.Input < 0 || e.Output < 0:
		reason = "partial_usage"
	case e.Input == 0 && e.Output == 0:
		reason = "explicit_zero"
	default:
		return
	}
	e.Review = &relaycommon.UsageReview{Reason: reason, Frames: p.Frames, OutputObserved: p.Output}
}

// Finish separates an interrupted upstream from a client leaving after
// generation started. It never treats a transport EOF as a protocol success.
// Chat also accepts [DONE] after actual output or a usage snapshot.
func (p StreamProgress) Finish(info *relaycommon.RelayInfo, chat, reported bool) (truncated, allowEstimate bool) {
	s := info.StreamStatus
	outcome := s.OutcomeSnapshot()
	allowEstimate = p.Output || p.Frames > 0
	var reason string
	switch {
	case outcome.Response == relaycommon.ResponseOutcomeFailed:
		reason = "upstream_failed"
		allowEstimate = p.Output
	case outcome.Response == relaycommon.ResponseOutcomeCancelled:
		reason = "response_cancelled"
	case outcome.Response != relaycommon.ResponseOutcomeUnknown:
		p.reviewTerminal(info)
		return false, allowEstimate
	case outcome.EndReason == relaycommon.StreamEndReasonNone:
		// No transport result yet (e.g. standalone accumulator).
		return false, allowEstimate
	case outcome.EndReason == relaycommon.StreamEndReasonClientGone:
		reason = "client_disconnect"
	case outcome.EndReason == relaycommon.StreamEndReasonPingFail || outcome.EndReason == relaycommon.StreamEndReasonHandlerStop:
		reason = "downstream_interrupted"
		allowEstimate = p.Output
	case chat && outcome.EndReason == relaycommon.StreamEndReasonDone && (p.Output || reported):
		s.MarkCompleted()
		p.reviewTerminal(info)
		return false, allowEstimate
	default:
		truncated, allowEstimate = true, p.Output
		reason = "upstream_truncated"
		if !p.Output && !reported {
			reason = "upstream_empty"
		}
		s.MarkFailed("upstream_stream_truncated", "upstream_error", 0)
	}
	if outcome.EndReason != relaycommon.StreamEndReasonNone {
		info.UsageEvidence.Review = &relaycommon.UsageReview{Reason: reason, Frames: p.Frames, OutputObserved: p.Output}
	}
	return truncated, allowEstimate
}

// ResponsesToolUsage is scoped to one upstream attempt. Keep only tool
// identities, counts and image digests, never arguments or the response body.
// Converted requests commit these counts only when the attempt is settled.
type ResponsesToolUsage struct {
	images   relaycommon.ImageGenerationCallCounter
	calls    map[responsesTool]int
	seen     map[string]struct{}
	vendor   map[string]int
	terminal bool
}

type responsesTool struct{ kind, name string }

func (u *ResponsesToolUsage) observeItem(item *dto.ResponsesOutput, index *int, terminal map[responsesTool]int) {
	if item == nil {
		return
	}
	switch item.Type {
	case dto.ResponsesOutputTypeImageGenerationCall:
		u.images.Observe(item, index)
	case dto.BuildInCallWebSearchCall, dto.BuildInCallFileSearchCall, dto.BuildInCallFunctionCall:
		switch item.Status {
		case "failed", "cancelled", "canceled", "in_progress":
			return
		}
		if u.calls == nil {
			u.calls = make(map[responsesTool]int)
		}
		key := responsesTool{item.Type, item.Name}
		if terminal != nil {
			// Final output can repeat streamed calls, also without id/index.
			terminal[key]++
			u.calls[key] = max(u.calls[key], terminal[key])
			return
		}
		id := cmp.Or(item.ID, item.CallId)
		if id == "" && index != nil {
			id = fmt.Sprintf("index:%d", *index)
		}
		if id != "" {
			if u.seen == nil {
				u.seen = make(map[string]struct{})
			}
			if _, ok := u.seen[id]; ok {
				return
			}
			u.seen[id] = struct{}{}
		}
		u.calls[key]++
	}
}

func (u *ResponsesToolUsage) Observe(info *relaycommon.RelayInfo, event *dto.ResponsesStreamResponse, raw []byte) {
	if u.terminal {
		return
	}
	switch event.Type {
	case dto.ResponsesOutputTypeItemDone:
		u.observeItem(event.Item, event.OutputIndex, nil)
	case "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
		u.ObserveResult(info, event.Response, raw)
	}
}

func (u *ResponsesToolUsage) ObserveResult(info *relaycommon.RelayInfo, response *dto.OpenAIResponsesResponse, raw []byte) {
	if u.terminal {
		return
	}
	u.terminal = true
	if response != nil {
		terminal := make(map[responsesTool]int)
		for i := range response.Output {
			u.observeItem(&response.Output[i], &i, terminal)
		}
	}
	if info.VendorToolUsage != nil && len(raw) > 0 {
		u.vendor = info.VendorToolUsage(raw)
	}
}

func (u *ResponsesToolUsage) Commit(info *relaycommon.RelayInfo) {
	for key, count := range u.calls {
		for range min(count, relaycommon.MaxBillableToolCallCount) {
			info.CountBillableToolCall(key.kind, key.name)
		}
	}
	for key, count := range u.vendor {
		info.SetBillableToolCount(key, count)
	}
	u.images.Commit(info)
}

// ResponsesUsageAccumulator owns the accounting facts for one Responses stream.
// HTTP SSE and WebSocket transports feed the same events into it, then settle
// Finish's usage through the normal text billing path, including interrupted
// streams. Observe and Finish must be called by the same stream owner.
type ResponsesUsageAccumulator struct {
	info       *relaycommon.RelayInfo
	usage      *dto.Usage
	outputText strings.Builder
	tools      ResponsesToolUsage
	progress   StreamProgress
	truncated  bool
	finished   bool
}

func NewResponsesUsageAccumulator(info *relaycommon.RelayInfo) *ResponsesUsageAccumulator {
	info.UsageEvidence.Observed = true
	return &ResponsesUsageAccumulator{info: info, usage: &dto.Usage{}}
}

// Observe feeds one decoded stream event. raw is the same event's wire bytes;
// the vendor tool-usage reader runs on it once, at the terminal event.
func (a *ResponsesUsageAccumulator) Observe(event *dto.ResponsesStreamResponse, raw []byte) {
	if a == nil || event == nil || a.finished {
		return
	}
	if event.Response != nil {
		a.info.ObserveResponseModel(event.Response.Model)
		if a.info.UsageEvidence.ResponseID == "" {
			a.info.UsageEvidence.ResponseID = relaycommon.UpstreamLogID(event.Response.ID)
		}
	}
	a.progress.ObserveResponse(event)
	a.tools.Observe(a.info, event, raw)
	ObserveResponsesOutcome(a.info, event)
	switch event.Type {
	case "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
		a.info.UsageEvidence.ObserveResponses(raw, true, event.Response)
		if event.Response != nil {
			ApplyResponsesUsage(a.usage, event.Response.Usage)
			if a.outputText.Len() == 0 {
				// Some upstreams carry the output only on the terminal event.
				a.outputText.WriteString(relayconvert.ExtractOutputTextFromResponses(event.Response))
			}
		}
	case "response.output_text.delta", "response.function_call_arguments.delta", "response.custom_tool_call_input.delta",
		"response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.refusal.delta":
		// Every delta kind here is generated output that upstream bills as
		// output tokens, so all of them feed the missing-usage estimate.
		if event.Type == "response.refusal.delta" {
			a.info.UsageEvidence.Refusal = true
		}
		a.outputText.WriteString(event.Delta)
	case "error", "response.error":
		a.info.UsageEvidence.ObserveResponsesError(raw, event.Response)
	case "response.refusal.done":
		a.info.UsageEvidence.Refusal = true

	}
}

func (a *ResponsesUsageAccumulator) Truncated() bool { return a.truncated }

func (a *ResponsesUsageAccumulator) Finish() *dto.Usage {
	return a.FinishWithTruncation(nil)
}

// FinishWithTruncation lets an already committed stream report its protocol
// error before waiting for missing-input tokenization. Settlement is still
// synchronous and calling Finish again never emits a second error.
func (a *ResponsesUsageAccumulator) FinishWithTruncation(notify func()) *dto.Usage {
	if a.finished {
		return a.usage
	}
	a.finished = true
	// A final image item can already have reached the client before the stream
	// disconnects, so completed tool usage is retained even without a terminal.
	a.tools.Commit(a.info)
	if a.usage.CompletionTokens == 0 {
		if output := a.outputText.String(); output != "" {
			a.usage.CompletionTokens = tokenkit.Count(ResponseTokenModel(a.info), output)
			a.info.UsageEvidence.EstimatedOutput = a.usage.CompletionTokens > 0
		}
	}
	a.progress.Output = a.progress.Output || a.outputText.Len() != 0
	var allowEstimate bool
	a.truncated, allowEstimate = a.progress.Finish(a.info, false, ValidUsage(a.usage))
	if a.truncated && notify != nil {
		notify()
	}
	billsPrompt := a.usage.CompletionTokens != 0 || allowEstimate
	if a.usage.PromptTokens == 0 && billsPrompt {
		a.usage.PromptTokens = a.info.FallbackPromptTokens()
		a.info.UsageEvidence.EstimatedInput = a.usage.PromptTokens > 0
	}
	a.usage.TotalTokens = a.usage.PromptTokens + a.usage.CompletionTokens
	if a.usage.BillingUsage != nil {
		a.usage.BillingUsage = dto.CloneBillingUsageWithEstimatedCompletion(a.usage.BillingUsage, a.usage.CompletionTokens)
	}
	return a.usage
}

// Some providers precede valid Responses deltas with an empty error envelope.
// Infer an omitted event type only from meaningful error fields. Explicit error
// events and failed response statuses are authoritative even without details.
func hasUntypedResponsesError(event *dto.ResponsesStreamResponse) bool {
	if len(event.Error) == 0 {
		return false
	}
	raw := ojson.GetBytesNoCopy(event.Error, "@this")
	if raw.Type == ojson.Null {
		return false
	}
	meaningful := func(v ojson.Result) bool {
		return v.Type == ojson.Number || v.Type == ojson.String && strings.TrimSpace(v.Str) != ""
	}
	return meaningful(raw) || strings.TrimSpace(event.Code) != "" || strings.TrimSpace(event.Message) != "" ||
		raw.IsObject() && (meaningful(raw.Get("code")) || meaningful(raw.Get("type")) || meaningful(raw.Get("message")))
}

// ObserveResponsesOutcome records the protocol outcome of one Responses event
// on the stream status for health classification. Only codes and types are
// kept; messages never leave the event.
func ObserveResponsesOutcome(info *relaycommon.RelayInfo, event *dto.ResponsesStreamResponse) {
	if info == nil || info.StreamStatus == nil || event == nil {
		return
	}
	// Some compatible endpoints omit the event type on a standalone error.
	// Normalize once so downstream SSE conversion also sees an error event.
	if event.Type == "" && hasUntypedResponsesError(event) {
		event.Type = "error"
	}
	var responseStatus string
	if event.Response != nil {
		_ = common.Unmarshal(event.Response.Status, &responseStatus)
	}
	switch {
	case event.Type == "error" || event.Type == "response.failed" || event.Type == "response.error" || responseStatus == "failed":
		code, errorType := event.Code, ""
		var oaiErr *types.OpenAIError
		if event.Response != nil {
			oaiErr = event.Response.GetOpenAIError()
		}
		if oaiErr == nil && len(event.Error) > 0 {
			var eventError types.OpenAIError
			if common.Unmarshal(event.Error, &eventError) == nil {
				oaiErr = &eventError
			}
		}
		if oaiErr != nil {
			if oaiErr.Code != nil {
				code = fmt.Sprint(oaiErr.Code)
			}
			errorType = oaiErr.Type
		}
		if code == "content_filter" || errorType == "content_filter" {
			info.UsageEvidence.ContentFilter = true
		}
		info.StreamStatus.MarkFailed(code, errorType, 0)
	case event.Type == "response.incomplete" || responseStatus == "incomplete":
		reason := ""
		if event.Response != nil && event.Response.IncompleteDetails != nil {
			reason = event.Response.IncompleteDetails.Reason
		}
		info.UsageEvidence.Incomplete = true
		info.UsageEvidence.IncompleteReason = relaycommon.StreamDiagnosticToken(reason)
		info.StreamStatus.MarkIncomplete(reason)
	case event.Type == "response.cancelled" || event.Type == "response.canceled" || responseStatus == "cancelled":
		info.StreamStatus.MarkCancelled()
	case event.Type == "response.completed" || event.Type == "response.done" || responseStatus == "completed":
		info.StreamStatus.MarkCompleted()
	}
}

func ApplyResponsesUsage(dst *dto.Usage, src *dto.Usage) {
	if dst == nil || src == nil {
		return
	}
	incoming := relayconvert.NormalizeResponsesUsage(src)
	if src.InputTokensDetails != nil {
		inputDetails := src.InputTokensDetails.Clone()
		incoming.InputTokensDetails = &inputDetails
	}
	if src.OutputTokensDetails != nil {
		incoming.CompletionTokenDetails = *src.OutputTokensDetails
	}
	incoming.PromptCacheHitTokens = src.PromptCacheHitTokens
	dto.MergeUsageNonZero(dst, incoming)
	outputDetails := dst.CompletionTokenDetails
	if outputDetails != (dto.OutputTokenDetails{}) {
		dst.OutputTokensDetails = &outputDetails
	}
}
