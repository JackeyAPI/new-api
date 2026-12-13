package service

import (
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

const (
	RetrySameChannel429 = "retry_same_channel_429"
	maxRateLimitWait    = 2 * time.Second
)

func sameChannelRetryEnabled(c *gin.Context) bool {
	if c == nil || c.Request == nil || c.Request.Method != http.MethodPost ||
		(c.Request.URL.Path != "/v1/chat/completions" && c.Request.URL.Path != "/v1/responses") {
		return false
	}
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	return operation_setting.GetChannelAffinitySetting().RetrySameChannel429
}

// Observe only the actual upstream response. No response headers or request
// data are retained. A zero time means that a short replay is not safe.
func RecordUpstreamRateLimit(c *gin.Context, headers http.Header) {
	if !sameChannelRetryEnabled(c) {
		return
	}
	now := time.Now()
	wait, ok := rateLimitWait(headers, now)
	state := RequestPolicy(c)
	state.rateLimitRetryAt = time.Time{}
	if ok {
		// Stagger simultaneous 429s even when no server delay is supplied.
		backoff := time.Duration(250+rand.IntN(251)) * time.Millisecond
		state.rateLimitRetryAt = now.Add(max(wait, backoff))
	}
}

// Honor both Retry-After formats and Azure millisecond hints. A longer
// instruction must never be truncated to fit our latency budget.
func rateLimitWait(headers http.Header, now time.Time) (time.Duration, bool) {
	var wait time.Duration
	for _, name := range []string{"Retry-After", "Retry-After-Ms", "X-Ms-Retry-After-Ms"} {
		for _, raw := range headers.Values(name) {
			raw = strings.TrimSpace(raw)
			unit := time.Millisecond
			if name == "Retry-After" {
				if until, err := http.ParseTime(raw); err == nil {
					wait = max(wait, until.Sub(now))
					continue
				}
				unit = time.Second
			}
			n, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || n > uint64(maxRateLimitWait/unit) {
				return 0, false
			}
			wait = max(wait, time.Duration(n)*unit)
		}
	}
	return wait, wait <= maxRateLimitWait
}

func decideRateLimitRetry(c *gin.Context, err *types.NewAPIError, remaining int) (PolicyDecision, bool) {
	state := RequestPolicy(c)
	if remaining <= 0 || GetChannelConstraints(c).SuppressesRetry() ||
		types.IsSkipRetryError(err) || types.IsChannelError(err) ||
		operation_setting.IsAlwaysSkipRetryCode(err.GetErrorCode()) ||
		!operation_setting.ShouldRetryByStatusCode(http.StatusTooManyRequests) {
		return PolicyDecision{}, false
	}
	// Do not let a blocked retry fall through to weighted selection: that can
	// immediately select the same rate-limited credential.
	upstream, _ := err.RelayError.(types.OpenAIError)
	if state.rateLimitRetryAt.IsZero() || c.Writer.Written() || c.Request.Context().Err() != nil ||
		strings.EqualFold(string(err.GetErrorCode()), "insufficient_quota") ||
		strings.EqualFold(upstream.Type, "insufficient_quota") ||
		(c.GetBool("auto_ban") && ShouldDisableChannel(err)) {
		return PolicyDecision{Action: "stop", Reason: "same_channel_retry_blocked", Source: "system"}, true
	}
	if state.Attempts == 1 {
		return PolicyDecision{Action: "retry", Reason: RetrySameChannel429, Source: "global"}, true
	}
	// Any further attempts use the existing strict/prefer policy and budget.
	return PolicyDecision{}, false
}

// PrepareRateLimitRetry waits before the next attempt without holding a
// response body open. A client disconnect cancels the replay.
func (p *RetryParam) PrepareRateLimitRetry(decision PolicyDecision) PolicyDecision {
	c := p.Ctx
	at := RequestPolicy(c).rateLimitRetryAt
	if at.IsZero() {
		return decision
	}
	ctx := c.Request.Context()
	if wait := time.Until(at); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
	if ctx.Err() != nil || c.Writer.Written() || (decision.Reason == RetrySameChannel429 && !p.originalChannelAvailable()) {
		return PolicyDecision{Action: "stop", Reason: "same_channel_retry_blocked", Source: "system"}
	}
	if decision.Reason == RetrySameChannel429 {
		// This consumes a retry but not a normal routing priority tier.
		c.Set(ginKeyChannelAffinityRetryOffset, c.GetInt(ginKeyChannelAffinityRetryOffset)+1)
	}
	return decision
}

// Recheck the route after backing off without advancing the key cursor. A
// disabled channel or rotated credential must not be revived by an old request.
func (p *RetryParam) originalChannelAvailable() bool {
	c := p.Ctx
	channel, err := model.CacheGetChannel(common.GetContextKeyInt(c, constant.ContextKeyChannelId))
	if err != nil || channel == nil || !channel.OwnedRouteMatches(RequestPolicy(c).SelectedGroup, p.ModelName) ||
		channel.GetBaseURL() != common.GetContextKeyString(c, constant.ContextKeyChannelBaseUrl) ||
		channel.Type != common.GetContextKeyInt(c, constant.ContextKeyChannelType) {
		return false
	}
	key := common.GetContextKeyString(c, constant.ContextKeyChannelKey)
	if !channel.ChannelInfo.IsMultiKey {
		return key == channel.Key
	}
	idx := common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex)
	keys := channel.GetKeys()
	status, exists := channel.ChannelInfo.MultiKeyStatusList[idx]
	return idx >= 0 && idx < len(keys) && keys[idx] == key && (!exists || status == common.ChannelStatusEnabled)
}
