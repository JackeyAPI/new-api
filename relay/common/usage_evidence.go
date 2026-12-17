package common

import (
	"bytes"
	"io"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

// UsageEvidence holds only scalar observations for this attempt. Never feed these
// back into settlement, and never retain the raw request or response.
type UsageEvidence struct {
	Observed, EstimatedInput, EstimatedOutput bool
	ContentFilter, Refusal, Incomplete        bool
	IncompleteReason, ResponseID              string
	// Raw counts are captured before zero/absent fields can be filled locally.
	// A negative value means the provider did not report that count.
	HasUsage, ErrorFrame                         bool
	Input, Output, Cached, Write                 int
	LimitKnown                                   bool
	Limit, ClientLimit                           *uint
	ShadowCancelled, ShadowFailed, ShadowPending bool
	// Review is populated only when settlement needs reconciliation. Never
	// retain messages, payloads, or upstream-provided reason strings here.
	Review *UsageReview
}

type UsageReview struct {
	Reason         string
	Frames         int
	OutputObserved bool
}

// UpstreamLogID accepts bounded diagnostic IDs only, never free-form text.
func UpstreamLogID(value string) string {
	if StreamDiagnosticToken(value) == "" {
		return ""
	}
	// These credentials can pass the ID alphabet. Reject their prefixes
	// case-insensitively, including under common provider ID wrappers.
	id := value
	for _, marker := range []string{"resp_", "chatcmpl-", "chatcmpl_", "req_", "req-"} {
		if len(id) >= len(marker) && strings.EqualFold(id[:len(marker)], marker) {
			id = id[len(marker):]
			break
		}
	}
	for _, prefix := range []string{"sk-", "sk_", "eyJ", "mgk_", "nap_", "ghp_", "github_pat_", "AKIA", "ASIA", "AIza", "bearer-", "bearer_"} {
		if len(id) >= len(prefix) && strings.EqualFold(id[:len(prefix)], prefix) {
			return ""
		}
	}
	return value
}

func (e *UsageEvidence) Source() string {
	switch {
	case e.EstimatedInput && e.EstimatedOutput:
		return "estimated_both"
	case e.EstimatedInput:
		return "estimated_input"
	case e.EstimatedOutput:
		return "estimated_output"
	case !e.HasUsage || e.Input < 0 && e.Output < 0:
		return "none"
	case e.Input < 0 || e.Output < 0:
		return "partial"
	default:
		return "upstream"
	}
}

func reportedCount(value ojson.Result) int {
	if value.Type != ojson.Number || value.Int() < 0 {
		return -1
	}
	return int(value.Int())
}

func (e *UsageEvidence) observeUsage(usage ojson.Result, input, output, details string) {
	e.Observed = true
	if !usage.IsObject() {
		return
	}
	e.HasUsage = true
	e.Input = reportedCount(usage.Get(input))
	e.Output = reportedCount(usage.Get(output))
	d := usage.Get(details)
	e.Cached = reportedCount(d.Get("cached_tokens"))
	// Match InputTokenDetails.CacheCreationTokensTotal without losing the
	// distinction between absent counters and an explicit zero.
	e.Write = max(reportedCount(d.Get("cache_write_tokens")), reportedCount(d.Get("cached_creation_tokens")), reportedCount(d.Get("cache_creation_input_tokens")))
}

func (e *UsageEvidence) ObserveChat(raw []byte) {
	e.observeUsage(ojson.GetBytesNoCopy(raw, "usage"), "prompt_tokens", "completion_tokens", "prompt_tokens_details")
}

func (e *UsageEvidence) ObserveCompaction(raw []byte, id string) {
	e.ResponseID = UpstreamLogID(id)
	e.observeUsage(ojson.GetBytesNoCopy(raw, "usage"), "input_tokens", "output_tokens", "input_tokens_details")
	switch e.Source() {
	case "none":
		e.Review = &UsageReview{Reason: "compact_missing_usage"}
	case "partial":
		e.Review = &UsageReview{Reason: "compact_partial_usage"}
	case "upstream":
		if e.Input == 0 && e.Output == 0 {
			e.Review = &UsageReview{Reason: "explicit_zero"}
		}
	}
}

// ObserveResponses is called on the terminal frame only. Reuse decoded values
// on the common path. Only a zero can hide an absent counter in the Go DTO.
func (e *UsageEvidence) ObserveResponses(raw []byte, stream bool, response *dto.OpenAIResponsesResponse) {
	e.Observed = true
	if response == nil {
		return
	}
	if id := UpstreamLogID(response.ID); id != "" {
		e.ResponseID = id
	}
	if bytes.Equal(response.Status, []byte(`"incomplete"`)) {
		e.Incomplete = true
	}
	// Some HTTP 200 envelopes contain real usage without a completed reply.
	// These flags affect route observations only, never forwarding or billing.
	if !stream && constant.RouteV22Active() {
		switch string(response.Status) {
		case `"cancelled"`, `"canceled"`:
			e.ShadowCancelled = true
		case `"failed"`:
			e.ShadowFailed = true
		case `"completed"`, `"incomplete"`:
		default:
			e.ShadowPending = true
		}
	}
	if r := response.IncompleteDetails; r != nil && r.Reason != "" {
		e.Incomplete = true
		e.IncompleteReason = StreamDiagnosticToken(r.Reason)
		if r.Reason == "content_filter" {
			e.ContentFilter = true
		}
	}
	for _, output := range response.Output {
		for _, part := range output.Content {
			if part.Type == "refusal" {
				e.Refusal = true
			}
		}
	}
	u := response.Usage
	if u == nil {
		return
	}
	e.ErrorFrame = false
	if d := u.InputTokensDetails; len(raw) == 0 || (d != nil && u.InputTokens > 0 && u.OutputTokens > 0 && d.CachedTokens > 0 && d.CacheCreationTokensTotal() > 0) {
		// When only the decoded DTO is available, a zero cannot prove presence.
		e.HasUsage = true
		e.Input, e.Output, e.Cached, e.Write = -1, -1, -1, -1
		if u.InputTokens > 0 {
			e.Input = u.InputTokens
		}
		if u.OutputTokens > 0 {
			e.Output = u.OutputTokens
		}
		if d != nil {
			if d.CachedTokens > 0 {
				e.Cached = d.CachedTokens
			}
			if d.CacheCreationTokensTotal() > 0 {
				e.Write = d.CacheCreationTokensTotal()
			}
		}
		return
	}
	path := "usage"
	if stream {
		path = "response.usage"
	}
	e.observeUsage(ojson.GetBytesNoCopy(raw, path), "input_tokens", "output_tokens", "input_tokens_details")
}

// An error frame may carry counters that are not used by the settlement
// path. Preserve them as evidence without passing them into billing.
func (e *UsageEvidence) ObserveResponsesError(raw []byte, response *dto.OpenAIResponsesResponse) {
	e.ObserveResponses(raw, true, response)
	if response != nil && response.Usage != nil {
		e.ErrorFrame = true
		return
	}
	e.ObserveErrorUsage(raw)
}

// Some SSE errors carry usage outside response, even on Responses endpoints.
// Prefer the nested snapshot and keep only its scalar counts. No values read
// here are a billing input.
func (e *UsageEvidence) ObserveErrorUsage(raw []byte) {
	usage := ojson.GetBytesNoCopy(raw, "response.usage")
	if !usage.IsObject() {
		usage = ojson.GetBytesNoCopy(raw, "usage")
	}
	if !usage.IsObject() {
		return
	}
	if usage.Get("input_tokens").Exists() || usage.Get("output_tokens").Exists() || usage.Get("input_tokens_details").IsObject() {
		e.observeUsage(usage, "input_tokens", "output_tokens", "input_tokens_details")
	} else {
		e.observeUsage(usage, "prompt_tokens", "completion_tokens", "prompt_tokens_details")
	}
	e.ErrorFrame = true
}

func (e *UsageEvidence) IsIncomplete() bool {
	return e.Incomplete || e.IncompleteReason != ""
}

// CaptureOutputLimit reads the final wire fields only on an incomplete response.
// The body still belongs to the caller, including when the transport closed its cursor.
func (info *RelayInfo) CaptureOutputLimit(body io.Reader) {
	e := &info.UsageEvidence
	if !e.IsIncomplete() {
		return
	}
	reader, ok := body.(interface {
		JSONFields(...string) ([]ojson.Result, error)
	})
	if !ok {
		return
	}
	values, err := reader.JSONFields("max_output_tokens", "max_completion_tokens", "max_tokens")
	if err != nil {
		return
	}
	for _, v := range values {
		if v.Type == ojson.Null {
			continue
		}
		if v.Type != ojson.Number || strings.ContainsAny(v.Raw, "-.eE") {
			return
		}
		e.Limit = new(uint(v.Uint()))
		break
	}
	e.LimitKnown = true
	switch req := info.Request.(type) {
	case *dto.OpenAIResponsesRequest:
		e.ClientLimit = req.MaxOutputTokens
	case *dto.GeneralOpenAIRequest:
		e.ClientLimit = req.MaxCompletionTokens
		if e.ClientLimit == nil {
			e.ClientLimit = req.MaxTokens
		}
	}
}
