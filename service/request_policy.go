package service

import (
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

const requestPolicyContextKey = "request_policy_state"

type PolicyDecision struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
	Source string `json:"source"`
}

type PolicyEvent struct {
	Attempt            int            `json:"attempt"`
	UpstreamDispatched string         `json:"upstream_dispatched,omitempty"`
	UpstreamHTTPStatus int            `json:"upstream_http_status,omitempty"`
	UpstreamRequestID  string         `json:"upstream_request_id,omitempty"`
	ChannelID          int            `json:"channel_id,omitempty"`
	Group              string         `json:"group,omitempty"`
	Rule               string         `json:"rule,omitempty"`
	Status             int            `json:"status,omitempty"`
	ErrorCode          string         `json:"error_code,omitempty"`
	ErrorSource        string         `json:"error_source,omitempty"`
	ElapsedMS          int64          `json:"elapsed_ms"`
	Decision           PolicyDecision `json:"decision"`
	Health             string         `json:"health,omitempty"`
}

// RequestPolicyState records how one request was routed so administrators can
// read the decision flow in the log details. Channel selection and the retry
// decision stay in the relay flows; this state only records them.
type RequestPolicyState struct {
	FinalLogged       bool
	StartedAt         time.Time
	Attempts          int
	SelectedGroup     string
	SessionMode       string
	SessionModeSource string
	RuleName          string
	Successful        bool
	OutcomeRecorded   bool
	// Set only on a real upstream HTTP 429, before any status remapping.
	rateLimitObserved bool
	rateLimitRetryAt  time.Time
	mu                sync.Mutex
	events            []PolicyEvent
	ctx               *gin.Context
	attemptIndex      int
}

func RequestPolicy(c *gin.Context) *RequestPolicyState {
	if c != nil {
		if value, ok := c.Get(requestPolicyContextKey); ok {
			return value.(*RequestPolicyState)
		}
	}
	state := &RequestPolicyState{StartedAt: time.Now(), ctx: c}
	if c != nil {
		c.Set(requestPolicyContextKey, state)
	}
	return state
}

func (s *RequestPolicyState) AddEvent(event PolicyEvent) {
	event.Attempt, event.ElapsedMS = s.Attempts, time.Since(s.StartedAt).Milliseconds()
	if event.Group == "" {
		event.Group = s.SelectedGroup
	}
	if event.Rule == "" {
		event.Rule = s.RuleName
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) < 512 {
		if event.Decision.Action == "attempt" {
			s.attemptIndex = len(s.events)
		}
		s.events = append(s.events, event)
	}
}

func (s *RequestPolicyState) Events() []PolicyEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (s *RequestPolicyState) BeginAttempt(channel *model.Channel, group string) {
	// The current ID lives in logs.upstream_request_id. Only copy it into the
	// previous attempt on retry, before even a local failure can reuse it.
	if s.ctx != nil && s.Attempts > 0 {
		if id := s.ctx.GetString(common.UpstreamRequestIdKey); id != "" {
			s.mu.Lock()
			if e := s.currentAttemptLocked(); e != nil {
				e.UpstreamRequestID = id
			}
			s.mu.Unlock()
			s.ctx.Set(common.UpstreamRequestIdKey, "")
		}
	}
	s.Attempts++
	s.rateLimitObserved = false
	s.rateLimitRetryAt = time.Time{}
	s.Successful = false
	s.OutcomeRecorded = false
	s.SelectedGroup = group
	event := PolicyEvent{ChannelID: channel.Id, Decision: PolicyDecision{Action: "attempt", Reason: "channel_selected", Source: "routing"}}
	// These HTTP requests always go through the instrumented transport.
	// Do not infer missing sends for WebSockets or other providers.
	if s.ctx != nil && s.ctx.Request != nil && s.ctx.Request.URL != nil && s.ctx.Request.Method == http.MethodPost &&
		(channel.Type == constant.ChannelTypeOpenAI || channel.Type == constant.ChannelTypeAzure) &&
		(s.ctx.Request.URL.Path == "/v1/responses" || s.ctx.Request.URL.Path == "/v1/chat/completions") {
		event.UpstreamDispatched = "not_sent"
	}
	s.AddEvent(event)
}

func (s *RequestPolicyState) currentAttemptLocked() *PolicyEvent {
	if s.attemptIndex >= len(s.events) {
		return nil
	}
	e := &s.events[s.attemptIndex]
	if e.Attempt != s.Attempts || e.Decision.Action != "attempt" {
		return nil // the event cap may have been reached
	}
	return e
}

// RecordUpstreamHTTP records transport facts once per routing attempt, before
// any status remapping. A successful write does not imply billable processing.
func (s *RequestPolicyState) RecordUpstreamHTTP(resp *http.Response, dispatched string) {
	status := 0
	if resp != nil {
		dispatched, status = "sent", resp.StatusCode
		if id := UpstreamRequestID(resp.Header); id != "" && s.ctx != nil {
			s.ctx.Set(common.UpstreamRequestIdKey, id)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.currentAttemptLocked(); e != nil {
		e.UpstreamDispatched, e.UpstreamHTTPStatus = dispatched, status
	}
}

// RecordPolicyFailure appends the failed attempt and the retry decision made
// for it. The health entry mirrors the check in ProcessChannelError, which
// performs the actual disable.
func RecordPolicyFailure(c *gin.Context, channelID int, err *types.NewAPIError, decision PolicyDecision) {
	if c == nil || err == nil {
		return
	}
	source := "upstream"
	switch {
	case types.IsChannelError(err):
		source = "channel"
	case err.GetErrorCode() == types.ErrorCodeDoRequestFailed:
		source = "transport"
	case err.GetErrorType() == types.ErrorTypeNewAPIError:
		source = "local"
	}
	state := RequestPolicy(c)
	event := PolicyEvent{ChannelID: channelID, Status: err.StatusCode, ErrorCode: string(err.GetErrorCode()), ErrorSource: source, Decision: PolicyDecision{Action: "failure", Reason: "upstream_failure", Source: source}}
	if source == "local" {
		event.Decision.Reason = "local_rejection"
	}
	state.AddEvent(event)
	event.Decision, event.Health = decision, "unchanged"
	if source != "local" && c.GetBool("auto_ban") && ShouldDisableChannel(err) {
		event.Health = "channel_disable_requested"
		if common.GetContextKeyBool(c, constant.ContextKeyChannelIsMultiKey) {
			event.Health = "key_disable_requested"
		}
	}
	state.AddEvent(event)
}

func MarkRequestPolicySuccess(c *gin.Context, stream *relaycommon.StreamStatus) {
	state := RequestPolicy(c)
	if state.OutcomeRecorded {
		return
	}
	state.OutcomeRecorded = true
	state.Successful = stream == nil || stream.IsNormalEnd() && !stream.HasErrors() && (stream.ResponseOutcome() == "" || stream.ResponseOutcome() == "completed")
	decision := PolicyDecision{Action: "success", Reason: "request_completed", Source: "upstream"}
	if !state.Successful {
		decision = PolicyDecision{Action: "stop", Reason: "stream_not_successful", Source: "system"}
	}
	channelID := 0
	if c != nil {
		channelID = c.GetInt("channel_id")
	}
	state.AddEvent(PolicyEvent{ChannelID: channelID, Decision: decision})
}

// Rules explicitly inherit the global default or override it. Rules without a
// mode retain their legacy retry behavior until an administrator changes them.
func EffectiveSessionMode(setting *operation_setting.ChannelAffinitySetting, rule operation_setting.ChannelAffinityRule) (mode, source string) {
	if rule.SessionMode == "inherit" {
		if setting.SessionMode != "" {
			return setting.SessionMode, "global"
		}
		return "prefer", "global"
	}
	if rule.SessionMode != "" {
		return rule.SessionMode, "session_rule"
	}
	if rule.SkipRetryOnFailure {
		return "strict", "session_rule"
	}
	return "prefer", "session_rule"
}

// RecordRequestPolicyTermination appends the final decision after routing has
// stopped. It never writes a log row itself: the per-channel error log written
// by ProcessChannelError already carries the decision record, so a second row
// here would duplicate it.
func RecordRequestPolicyTermination(c *gin.Context, apiErr *types.NewAPIError) {
	if c == nil || apiErr == nil {
		return
	}
	state := RequestPolicy(c)
	if state.FinalLogged {
		return
	}
	state.FinalLogged = true
	events := state.Events()
	if len(events) == 0 || events[len(events)-1].Decision.Action != "stop" {
		state.AddEvent(PolicyEvent{ChannelID: c.GetInt("channel_id"), Status: apiErr.StatusCode, ErrorCode: string(apiErr.GetErrorCode()), Decision: PolicyDecision{Action: "stop", Reason: "request_failed", Source: "system"}, Health: "unchanged"})
	}
}
