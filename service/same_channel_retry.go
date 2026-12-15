package service

import (
	"crypto/sha256"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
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
	RetrySameChannel429      = "retry_same_channel_429"
	RetryAlternateChannel429 = "retry_alternate_channel_429"
	maxRateLimitWait         = 2 * time.Second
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
	state.rateLimitObserved = true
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
	// A channel setup error is local. Do not let the generic channel-error
	// retry exception bypass the 429 admission rules.
	if types.IsChannelError(err) {
		return blocked429(), true
	}
	if remaining <= 0 || GetChannelConstraints(c).SuppressesRetry() ||
		types.IsSkipRetryError(err) ||
		operation_setting.IsAlwaysSkipRetryCode(err.GetErrorCode()) ||
		!operation_setting.ShouldRetryByStatusCode(http.StatusTooManyRequests) {
		return PolicyDecision{}, false
	}
	// Only a genuine upstream 429 can open a failover path. A local rejection
	// or remapped status lacks this marker, unlike a real but long cooldown.
	if !state.rateLimitObserved || c.Writer.Written() || c.Request.Context().Err() != nil {
		return blocked429(), true
	}
	upstream, _ := err.RelayError.(types.OpenAIError)
	if state.Attempts == 1 && !state.rateLimitRetryAt.IsZero() &&
		!strings.EqualFold(string(err.GetErrorCode()), "insufficient_quota") &&
		!strings.EqualFold(upstream.Type, "insufficient_quota") &&
		!(c.GetBool("auto_ban") && ShouldDisableChannel(err)) {
		return PolicyDecision{Action: "retry", Reason: RetrySameChannel429, Source: "global"}, true
	}
	// A strict session or an origin-task pin permits a replay, never a switch.
	if _, pinned, _ := GetChannelConstraints(c).ResolvedPin(); pinned || state.SessionMode == "strict" || ShouldSkipRetryAfterChannelAffinityFailure(c) {
		return blocked429(), true
	}
	return PolicyDecision{Action: "retry", Reason: RetryAlternateChannel429, Source: "global"}, true
}

func blocked429() PolicyDecision {
	return PolicyDecision{Action: "stop", Reason: "same_channel_retry_blocked", Source: "system"}
}

// PrepareRateLimitRetry delays only an actual same-key replay. Once a quota
// was excluded, a later retry (even after a 5xx) cannot route back to it.
func (p *RetryParam) PrepareRateLimitRetry(decision PolicyDecision) PolicyDecision {
	if decision.Action != "retry" {
		return decision
	}
	c := p.Ctx
	if decision.Reason != RetrySameChannel429 {
		if decision.Reason != RetryAlternateChannel429 && len(p.limited) == 0 {
			return decision
		}
		if !p.reserveIndependentChannel(decision.Reason == RetryAlternateChannel429) {
			return blocked429()
		}
		return decision
	}
	at := RequestPolicy(c).rateLimitRetryAt
	if at.IsZero() {
		return blocked429()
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
	if ctx.Err() != nil || c.Writer.Written() || !p.originalChannelAvailable() {
		return blocked429()
	}
	// This consumes a retry but not a normal routing priority tier.
	c.Set(ginKeyChannelAffinityRetryOffset, c.GetInt(ginKeyChannelAffinityRetryOffset)+1)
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

// A conservative request-local exclusion, never serialized or logged. Distinct
// hostnames/keys cannot prove that a vendor uses separate quota pools.
type rateLimitScope struct {
	channelID  int
	host       string
	credential [sha256.Size]byte
}

func quotaHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return ""
	}
	// Common aliases for the same Azure resource.
	for _, suffix := range []string{".openai.azure.com", ".services.ai.azure.com", ".cognitiveservices.azure.com"} {
		if name, ok := strings.CutSuffix(host, suffix); ok {
			return "azure:" + strings.TrimSuffix(name, ".privatelink")
		}
	}
	if port := u.Port(); port != "" && port != "443" && port != "80" {
		return host + ":" + port
	}
	return host
}

// An explicit auth header can replace the configured channel key. If it can,
// key equality is not a reliable way to recognize the same credential.
func overridesCredentials(headers map[string]any) bool {
	for header := range headers {
		switch strings.ToLower(strings.TrimSpace(header)) {
		case "api-key", "x-api-key", "authorization", "x-goog-api-key":
			return true
		}
	}
	return false
}

func (p *RetryParam) independentChannel(channel *model.Channel) bool {
	if p.failed[channel.Id] || channel.Status != common.ChannelStatusEnabled || channel.PlatformBlocked {
		return false
	}
	host := quotaHost(channel.GetBaseURL())
	if host == "" {
		return false
	}
	for _, blocked := range p.limited {
		if channel.Id == blocked.channelID || host == blocked.host {
			return false
		}
	}
	if channel.HeaderOverride != nil && *channel.HeaderOverride != "" {
		var headers map[string]any
		if common.UnmarshalJsonStr(*channel.HeaderOverride, &headers) != nil || overridesCredentials(headers) {
			return false
		}
	}
	// Do not advance a polling cursor or rely on which key a random pool
	// will pick. Every eligible credential has to be disjoint.
	keys := []string{channel.Key}
	if channel.ChannelInfo.IsMultiKey {
		keys = channel.GetKeys()
	}
	enabled := false
	for i, key := range keys {
		if status, ok := channel.ChannelInfo.MultiKeyStatusList[i]; channel.ChannelInfo.IsMultiKey && ok && status != common.ChannelStatusEnabled {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return false
		}
		hash := sha256.Sum256([]byte(key))
		for _, blocked := range p.limited {
			if blocked.credential == hash {
				return false
			}
		}
		enabled = true
	}
	return enabled
}

func (p *RetryParam) reserveIndependentChannel(excludeCurrent bool) bool {
	c := p.Ctx
	state := RequestPolicy(c)
	group := state.SelectedGroup
	if group == "" || group == "auto" || c.Writer.Written() || c.Request.Context().Err() != nil {
		return false
	}
	if p.TokenGroup == "auto" {
		if !slices.Contains(GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup)), group) {
			return false
		}
	} else if p.TokenGroup != group {
		return false
	}
	if excludeCurrent {
		id := common.GetContextKeyInt(c, constant.ContextKeyChannelId)
		key := strings.TrimSpace(common.GetContextKeyString(c, constant.ContextKeyChannelKey))
		host := quotaHost(common.GetContextKeyString(c, constant.ContextKeyChannelBaseUrl))
		if id <= 0 || key == "" || host == "" || overridesCredentials(common.GetContextKeyStringMap(c, constant.ContextKeyChannelHeaderOverride)) {
			return false
		}
		p.limited = append(p.limited, rateLimitScope{channelID: id, host: host, credential: sha256.Sum256([]byte(key))})
		p.backupTier = 0
	} else {
		// Later ordinary errors still advance the normal priority tier.
		p.backupTier++
	}
	// Keep the concrete group even for auto tokens. Rank only eligible
	// alternatives, so a cooling high-priority channel cannot win again.
	filters := GetChannelConstraints(c).Filters
	channel, err := model.GetRandomSatisfiedChannelMatching(group, p.ModelName, p.backupTier, filters, p.independentChannel)
	if err != nil || channel == nil || !channel.OwnedRouteMatches(group, p.ModelName) || c.Writer.Written() || c.Request.Context().Err() != nil {
		return false
	}
	if ok, _ := model.ChannelSatisfiesFilters(channel, p.ModelName, filters); !ok {
		return false
	}
	p.backup = channel
	return true
}
