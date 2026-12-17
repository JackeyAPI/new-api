package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

const (
	shadowGroup        = "SKU-5648"
	shadowModel        = "gpt-6.2-astra"
	shadowSelectionKey = "jackey_initial_route"
	shadowReplyKey     = "jackey_route_reply"
)

type shadowReplyState uint8

const (
	shadowReplyUnobserved shadowReplyState = iota
	shadowReplyComplete
	shadowReplyInterrupted
)

type shadowSelection struct {
	channel int
	source  string
}

// A matching affinity rule alone does not prove that its channel was used.
// Record the winning branch only, never the session key or the pin value.
func markShadowSelection(c *gin.Context, model string, channel int, source string) {
	if constant.RouteV22Active() && model == shadowModel && c != nil {
		c.Set(shadowSelectionKey, shadowSelection{channel, source})
	}
}

// RouteShadow is request-local, independent of the decision and billing logs.
// An earlier failure must not disappear if a different channel saves the request.
type RouteShadow struct {
	first       shadowSelection
	lastAttempt int
	rows        []routeSample
	reply       shadowReplyState
}

type routeSample struct {
	ID        string `json:"id"`
	Channel   int    `json:"ch"`
	Group     string `json:"group"`
	Model     string `json:"model"`
	Start     int64  `json:"start"`
	End       int64  `json:"end"`
	Source    string `json:"src"`
	Attempt   int    `json:"attempt"`
	Sent      bool   `json:"sent"`
	Outcome   string `json:"outcome"`
	HTTP      int    `json:"http"`
	Input     int    `json:"input"`
	Cached    int    `json:"cached"`
	Last      bool   `json:"last"`
	Sends     int    `json:"sends"`
	SameRetry bool   `json:"same_retry,omitempty"`

	completeReply bool
}

func NewRouteShadow(c *gin.Context, info *relaycommon.RelayInfo) *RouteShadow {
	if !constant.RouteV22Active() || info == nil || info.OriginModelName != shadowModel ||
		info.IsChannelTest || info.IsPlayground || info.StartTime.IsZero() ||
		c == nil || c.Request == nil || c.Request.URL == nil || c.Request.Method != http.MethodPost ||
		(c.Request.URL.Path != "/v1/chat/completions" && c.Request.URL.Path != "/v1/responses") ||
		relaycommon.UpstreamLogID(info.RequestId) == "" || info.RequestId != c.GetString(common.RequestIdKey) {
		return nil
	}
	v, _ := c.Get(shadowSelectionKey)
	initial, _ := v.(shadowSelection)
	shadow := &RouteShadow{first: initial}
	if !info.IsStream {
		c.Set(shadowReplyKey, shadow)
	}
	return shadow
}

// Observe snapshots the current HTTP attempt before the next one clears its
// stream and usage evidence. A local rejection or an ambiguous write is not
// evidence of a request to the channel.
func (s *RouteShadow) Observe(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError, sameRetry bool) {
	reply := s.reply
	s.reply = shadowReplyUnobserved
	if info.IsStream {
		reply = shadowReplyUnobserved
	}
	state := RequestPolicy(c)
	state.mu.Lock()
	e := state.currentAttemptLocked()
	if e == nil || e.UpstreamDispatched != "sent" || e.Attempt <= s.lastAttempt {
		state.mu.Unlock()
		return
	}
	id, group, attempt, status := e.ChannelID, e.Group, e.Attempt, e.UpstreamHTTPStatus
	state.mu.Unlock()
	s.lastAttempt = attempt
	// Check the actual dispatched group on each attempt, including failovers.
	if !(constant.RouteV22Enabled && group == shadowGroup) && (group == "" || group != constant.RouteV22SimulationGroup()) {
		return
	}
	if id <= 0 || info.ChannelMeta == nil || id != info.ChannelId || info.ChannelIsMultiKey {
		return
	}
	// Keep the original source when A is retried, and count A only once
	// even if an ordinary failover sequence later comes back to A.
	var row *routeSample
	for i := range s.rows {
		if s.rows[i].Channel == id && s.rows[i].Group == group {
			row = &s.rows[i]
			break
		}
	}
	if row == nil {
		source := "retry"
		if attempt == 1 {
			source = "unknown"
			if s.first.channel == id {
				source = s.first.source
			}
		}
		s.rows = append(s.rows, routeSample{ID: info.RequestId, Channel: id, Group: group, Model: shadowModel,
			Start: info.StartTime.UnixMilli(), Source: source, Sent: true})
		row = &s.rows[len(s.rows)-1]
	}
	row.Sends++
	row.SameRetry = row.SameRetry || sameRetry
	row.Attempt, row.HTTP = attempt, status
	row.Input, row.Cached = -1, -1
	if usage := &info.UsageEvidence; usage.HasUsage {
		row.Input, row.Cached = usage.Input, usage.Cached
	}
	row.completeReply = reply == shadowReplyComplete && apiErr == nil && status >= 200 && status < 300 &&
		c.Writer.Written() && c.Writer.Status() >= 200 && c.Writer.Status() < 300
	if reply == shadowReplyInterrupted {
		row.Outcome = "excluded"
		return
	}
	// An upstream Responses stream can be buffered into one non-stream Chat
	// reply. The converter stops at the terminal event, without waiting for EOF.
	if row.completeReply && info.StreamStatus != nil {
		stream := info.StreamStatus.OutcomeSnapshot()
		row.completeReply = stream.Response == relaycommon.ResponseOutcomeCompleted &&
			!stream.HasErrors && info.StreamStatus.EndError == nil &&
			(stream.EndReason == relaycommon.StreamEndReasonNone || stream.EndReason == relaycommon.StreamEndReasonDone || stream.EndReason == relaycommon.StreamEndReasonEOF)
	}
	ctx := c.Request.Context()
	if row.completeReply {
		// Ignore a later disconnect only for attribution of this delivered reply.
		ctx = context.WithoutCancel(ctx)
	}
	row.Outcome = shadowOutcome(ctx, info, apiErr, status)
}

// Flush uses a single completion timestamp for the entire retry chain.
// Each (gateway request ID, group, channel ID) produces at most one event. No
// customer text, upstream messages, credentials or client headers are copied.
func (s *RouteShadow) Flush(c *gin.Context, result *types.NewAPIError) {
	if len(s.rows) == 0 {
		return
	}
	// Never attribute the client result to an earlier channel if a later
	// attempt was rejected locally or could not confirm an upstream send.
	state := RequestPolicy(c)
	state.mu.Lock()
	terminalAttempt := state.Attempts
	state.mu.Unlock()
	end := time.Now().UnixMilli()
	for i := range s.rows {
		row := &s.rows[i]
		row.End = end
		row.Last = row.Attempt == terminalAttempt
		if row.Last {
			ctxErr := c.Request.Context().Err()
			if row.completeReply && result == nil && errors.Is(ctxErr, context.Canceled) {
				ctxErr = nil
			}
			switch {
			case errors.Is(ctxErr, context.Canceled) || result != nil && errors.Is(result, context.Canceled):
				row.Outcome = "excluded"
			case row.Outcome == "success" && (result != nil || ctxErr != nil ||
				!c.Writer.Written() || c.Writer.Status() < 200 || c.Writer.Status() >= 300):
				row.Outcome = "unknown"
			}
		}
		if counts := activeRouteCounter.Load(); counts != nil {
			counts.record(row)
		}
		if data, err := common.Marshal(row); err == nil {
			logger.LogInfo(c, common.LogText("jackey_route_v22 %s", data))
		}
	}
	s.rows = nil
}

func shadowOutcome(ctx context.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError, status int) string {
	stream := info.StreamStatus.OutcomeSnapshot()
	if errors.Is(ctx.Err(), context.Canceled) || apiErr != nil && errors.Is(apiErr, context.Canceled) ||
		stream.Response == relaycommon.ResponseOutcomeCancelled || stream.EndReason == relaycommon.StreamEndReasonClientGone ||
		info.PerformanceBusinessRejection || info.UsageEvidence.ContentFilter || info.UsageEvidence.Refusal || info.UsageEvidence.ShadowCancelled {
		return "excluded"
	}
	if status == http.StatusTooManyRequests || stream.ErrorStatus == http.StatusTooManyRequests {
		return "limited"
	}
	code, kind := stream.ErrorCode, stream.ErrorType
	if apiErr != nil && stream.Response != relaycommon.ResponseOutcomeFailed {
		code = string(apiErr.GetErrorCode())
		if upstream, ok := apiErr.RelayError.(types.OpenAIError); ok {
			kind = upstream.Type
		}
	}
	// Require explicit provider evidence. A generic 403 can be a content
	// policy refusal and a generic 404 does not identify a missing deployment.
	for _, value := range []string{code, kind} {
		switch strings.ToLower(relaycommon.StreamDiagnosticToken(value)) {
		case "content_filter", "content_policy_violation", "responsibleaipolicyviolation", "safety", "prompt_blocked":
			return "excluded"
		case "rate_limit_exceeded", "rate_limit_error", "ratelimitexceeded", "429":
			return "limited"
		case "invalid_api_key", "invalidapikey", "invalid_subscription_key", "api_key_invalid", "api_key_expired", "invalid_authentication", "authentication_error":
			return "key"
		case "deploymentnotfound", "deployment_not_found":
			return "deployment"
		}
	}
	if status == http.StatusUnauthorized || stream.ErrorStatus == http.StatusUnauthorized {
		return "key"
	}
	if status == http.StatusForbidden || status == http.StatusNotFound ||
		stream.ErrorStatus == http.StatusForbidden || stream.ErrorStatus == http.StatusNotFound {
		return "unknown"
	}
	if status >= 500 || info.UsageEvidence.ShadowFailed {
		return "failed"
	}
	if stream.Response == relaycommon.ResponseOutcomeIncomplete ||
		info.UsageEvidence.IsIncomplete() && stream.Response != relaycommon.ResponseOutcomeFailed {
		reason := info.UsageEvidence.IncompleteReason
		if reason == "" {
			reason = stream.IncompleteReason
		}
		switch reason {
		case "content_filter", "safety", "content_policy_violation",
			"max_output_tokens", "max_tokens", "max_completion_tokens", "length":
			return "excluded"
		default:
			return "unknown"
		}
	}
	switch perfmetrics.ClassifyRelayOutcome(ctx, info, apiErr) {
	case perfmetrics.OutcomeIgnored:
		return "excluded"
	case perfmetrics.OutcomeFailure:
		return "failed"
	}
	if status < 200 || status >= 300 || info.UsageEvidence.ShadowPending || info.IsStream && info.StreamStatus == nil {
		return "unknown"
	}
	return "success"
}
