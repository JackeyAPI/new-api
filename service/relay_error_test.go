package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestShouldRetryRelayErrorHonorsChannelPinOnChannelError(t *testing.T) {
	err := types.NewError(errors.New("channel failed"), types.ErrorCodeChannelNoAvailableKey)
	for _, test := range []struct {
		name      string
		pin       *dto.ChannelPin
		wantRetry bool
	}{
		{name: "unrestricted channel error", wantRetry: true},
		{
			name: "single attempt pin suppresses channel error retry",
			pin: &dto.ChannelPin{
				ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt,
			},
			wantRetry: false,
		},
		{
			name: "origin task pin permits retry on the same channel",
			pin: &dto.ChannelPin{
				ChannelId: 1, Source: dto.PinSourceOriginTask, Rank: dto.PinRankOriginTask, RetryMode: dto.PinRetrySameChannel,
			},
			wantRetry: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if test.pin != nil {
				GetChannelConstraints(c).AddPin(*test.pin)
			}
			assert.Equal(t, test.wantRetry, ShouldRetryRelayError(c, err, 1))
		})
	}
}

func TestProcessChannelErrorMasksDisableReasonAndNotification(t *testing.T) {
	previousDB, previousType := model.DB, common.MainDatabaseType()
	previousCache, previousRedis := common.MemoryCacheEnabled, common.RedisEnabled
	previousAutoDisable, previousErrorLog := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled
	previousNotifyLimit := constant.NotifyLimitCount
	previousClient, previousWorker := httpClient, system_setting.WorkerUrl
	fetch := system_setting.GetFetchSetting()
	previousFetch := *fetch
	t.Cleanup(func() {
		model.DB = previousDB
		common.SetMainDatabaseType(previousType)
		common.MemoryCacheEnabled, common.RedisEnabled = previousCache, previousRedis
		common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = previousAutoDisable, previousErrorLog
		constant.NotifyLimitCount = previousNotifyLimit
		httpClient, system_setting.WorkerUrl = previousClient, previousWorker
		*fetch = previousFetch
	})
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := database.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.User{}))
	model.DB = database
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	common.MemoryCacheEnabled, common.RedisEnabled = false, false
	common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = true, false
	constant.NotifyLimitCount = 10
	channel := &model.Channel{Name: "relay-review", Key: "fixture-key", Type: 1, Status: common.ChannelStatusEnabled, Group: "default", Models: "test-model"}
	require.NoError(t, channel.Insert())
	notifications := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		notifications <- body
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	httpClient, system_setting.WorkerUrl = server.Client(), ""
	fetch.EnableSSRFProtection = false
	settings, err := common.Marshal(kitdto.UserSetting{NotifyType: kitdto.NotifyTypeWebhook, WebhookUrl: server.URL})
	require.NoError(t, err)
	root := &model.User{Username: "notification-test-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Setting: string(settings)}
	require.NoError(t, database.Create(root).Error)
	notifyKey := fmt.Sprintf("%d:%s:%s", root.Id, formatNotifyType(channel.Id, common.ChannelStatusAutoDisabled), time.Now().Format("2006010215"))
	notifyLimitStore.Delete(notifyKey)
	t.Cleanup(func() { notifyLimitStore.Delete(notifyKey) })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://private.example.com")
	apiErr := types.NewErrorWithStatusCode(errors.New("upstream https://private.example.com/path?token=review-token api_key:review-secret"), types.ErrorCodeChannelNoAvailableKey, http.StatusUnauthorized)
	ProcessChannelError(c, types.ChannelError{ChannelId: channel.Id, ChannelName: channel.Name, AutoBan: true}, apiErr, nil)
	var notification WebhookPayload
	select {
	case payload := <-notifications:
		require.NoError(t, common.Unmarshal(payload, &notification))
	case <-time.After(5 * time.Second):
		t.Fatal("automatic channel-disable notification was not delivered")
	}
	loaded, err := model.GetChannelById(channel.Id, true)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusAutoDisabled, loaded.Status)
	wantReason := "status_code=401, upstream https://***.com/***?token=*** api_key:***"
	assert.Equal(t, wantReason, loaded.GetOtherInfo()["status_reason"])
	assert.Contains(t, notification.Content, wantReason)
	assert.NotContains(t, notification.Content, "review-token")
	assert.NotContains(t, notification.Content, "review-secret")
	assert.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)
}

// Only addresses the admin configured are masked: a channel on the base URL
// new-api presets reaches a public official endpoint, and so do adaptors that
// build official endpoints themselves.
func TestUpstreamAddressesMaskOnlyConfiguredAddresses(t *testing.T) {
	for _, tc := range []struct {
		name        string
		channelType int
		baseURL     string
		origin      string
		proxyEnv    string
		message     string
		want        string
	}{
		{
			name:        "preset base URL stays readable",
			channelType: constant.ChannelTypeAnthropic,
			baseURL:     "https://api.anthropic.com",
			origin:      "https://api.anthropic.com",
			message:     "request to https://api.anthropic.com/v1/messages failed, see https://platform.claude.com/docs/en/build-with-claude/task-budgets",
			want:        "request to https://api.anthropic.com/v1/messages failed, see https://platform.claude.com/docs/en/build-with-claude/task-budgets",
		},
		{
			name:        "official endpoint built by the adaptor stays readable",
			channelType: constant.ChannelTypeVertexAi,
			origin:      "https://us-central1-aiplatform.googleapis.com",
			message:     "request to https://us-central1-aiplatform.googleapis.com/v1/projects failed",
			want:        "request to https://us-central1-aiplatform.googleapis.com/v1/projects failed",
		},
		{
			name:        "configured base URL is masked",
			channelType: constant.ChannelTypeOpenAI,
			baseURL:     "https://relay.private.example",
			origin:      "https://relay.private.example",
			message:     "request to https://relay.private.example/v1/chat/completions failed",
			want:        "request to https://***.example/***/***/*** failed",
		},
		{
			name:        "absolute Advanced Custom route is masked",
			channelType: constant.ChannelTypeAdvancedCustom,
			origin:      "https://route.private.example",
			message:     "dial tcp: lookup route.private.example: no such host",
			want:        "dial tcp: lookup ***.***.example: no such host",
		},
		{
			name:        "environment proxy is masked on a preset channel",
			channelType: constant.ChannelTypeAnthropic,
			baseURL:     "https://api.anthropic.com",
			proxyEnv:    "http://egress.private.invalid:8080",
			message:     "proxyconnect tcp: dial tcp: lookup egress.private.invalid: no such host",
			want:        "proxyconnect tcp: dial tcp: lookup ***.***.invalid: no such host",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HTTPS_PROXY", tc.proxyEnv)
			t.Setenv("HTTP_PROXY", "")
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			common.SetContextKey(c, constant.ContextKeyChannelType, tc.channelType)
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, tc.baseURL)
			common.SetContextKey(c, constant.ContextKeyUpstreamRequestOrigin, tc.origin)
			apiErr := types.NewErrorWithStatusCode(errors.New(tc.message), types.ErrorCodeBadResponseStatusCode, http.StatusBadGateway)

			assert.Equal(t, tc.want, apiErr.ToOpenAIError(common.UpstreamAddresses(c)...).Message)
		})
	}
}

func TestDecideRelayRetryReasons(t *testing.T) {
	upstream := func(status int) *types.NewAPIError {
		return types.NewOpenAIError(errors.New("upstream"), types.ErrorCodeBadResponseStatusCode, status)
	}
	for _, tc := range []struct {
		name    string
		err     *types.NewAPIError
		retries int
		setup   func(*gin.Context)
		want    PolicyDecision
	}{
		{name: "retry status matched", err: upstream(http.StatusTooManyRequests), retries: 1, want: PolicyDecision{Action: "retry", Reason: "retry_status_matched", Source: "global"}},
		{name: "status outside retry rules", err: upstream(http.StatusBadRequest), retries: 1, want: PolicyDecision{Action: "stop", Reason: "status_not_retryable", Source: "global"}},
		{name: "attempt budget exhausted", err: upstream(http.StatusTooManyRequests), retries: 0, want: PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}},
		{name: "always skipped status", err: upstream(http.StatusGatewayTimeout), retries: 1, want: PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}},
		{name: "success status never retries", err: upstream(http.StatusOK), retries: 1, want: PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}},
		{name: "skip retry error", err: types.NewErrorWithStatusCode(errors.New("local"), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry()), retries: 1, want: PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}},
		{name: "channel error retries without budget", err: types.NewError(errors.New("no key"), types.ErrorCodeChannelNoAvailableKey), retries: 0, want: PolicyDecision{Action: "retry", Reason: "channel_error", Source: "system"}},
		{name: "single attempt pin", err: upstream(http.StatusTooManyRequests), retries: 1, setup: func(c *gin.Context) {
			GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt})
		}, want: PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}},
		{name: "strict session", err: upstream(http.StatusTooManyRequests), retries: 1, setup: func(c *gin.Context) {
			c.Set(ginKeyChannelAffinitySkipRetry, true)
			RequestPolicy(c).SessionModeSource = "global"
		}, want: PolicyDecision{Action: "stop", Reason: "strict_session", Source: "global"}},
		{name: "nil error", retries: 1, want: PolicyDecision{Action: "stop", Reason: "request_completed", Source: "system"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.setup != nil {
				tc.setup(c)
			}
			decision := DecideRelayRetry(c, tc.err, tc.retries)
			assert.Equal(t, tc.want, decision)
			assert.Equal(t, tc.want.Action == "retry", ShouldRetryRelayError(c, tc.err, tc.retries))
		})
	}
}

func TestRateLimitWait(t *testing.T) {
	now := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		headers http.Header
		wait    time.Duration
		allowed bool
	}{
		{"no hint", nil, 0, true},
		{"seconds", http.Header{"Retry-After": {"2"}}, 2 * time.Second, true},
		{"date", http.Header{"Retry-After": {now.Add(time.Second).Format(http.TimeFormat)}}, time.Second, true},
		{"longest hint", http.Header{"Retry-After": {"1"}, "Retry-After-Ms": {"1500"}}, 1500 * time.Millisecond, true},
		{"long Azure cooldown", http.Header{"X-Ms-Retry-After-Ms": {"2001"}}, 0, false},
		{"invalid", http.Header{"Retry-After": {"N/A"}}, 0, false},
		{"overflow", http.Header{"Retry-After": {"18446744073709551615"}}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wait, allowed := rateLimitWait(tc.headers, now)
			assert.Equal(t, tc.allowed, allowed)
			assert.Equal(t, tc.wait, wait)
		})
	}
}

func TestSameChannel429Safeguards(t *testing.T) {
	affinity := operation_setting.GetChannelAffinitySetting()
	before, codes := affinity.RetrySameChannel429, operation_setting.AutomaticRetryStatusCodeRanges
	t.Cleanup(func() {
		affinity.RetrySameChannel429, operation_setting.AutomaticRetryStatusCodeRanges = before, codes
	})
	affinity.RetrySameChannel429 = true
	require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString("429"))
	newAttempt := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		RequestPolicy(c).BeginAttempt(&model.Channel{Id: 7}, "default")
		return c
	}
	err := types.WithOpenAIError(types.OpenAIError{Code: "rate_limit_exceeded"}, http.StatusTooManyRequests)
	c := newAttempt()
	assert.Equal(t, "stop", DecideRelayRetry(c, err, 1).Action, "no genuine upstream 429")
	RecordUpstreamRateLimit(c, nil)
	decision := DecideRelayRetry(c, err, 1)
	require.Equal(t, RetrySameChannel429, decision.Reason)
	ctx, cancel := context.WithCancel(c.Request.Context())
	c.Request = c.Request.WithContext(ctx)
	cancel()
	assert.Equal(t, "stop", (&RetryParam{Ctx: c}).PrepareRateLimitRetry(decision).Action)

	c = newAttempt()
	RecordUpstreamRateLimit(c, nil)
	decision = DecideRelayRetry(c, types.WithOpenAIError(types.OpenAIError{Type: "insufficient_quota"}, 429), 1)
	assert.Equal(t, RetryAlternateChannel429, decision.Reason)
	assert.Equal(t, "stop", (&RetryParam{Ctx: c}).PrepareRateLimitRetry(decision).Action, "no independent backup")
	c.Writer.WriteHeaderNow()
	assert.Equal(t, "stop", DecideRelayRetry(c, err, 1).Action, "no replay after committing a response")

	c = newAttempt()
	RecordUpstreamRateLimit(c, nil)
	GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 7, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt})
	assert.Equal(t, "stop", DecideRelayRetry(c, err, 1).Action)

	c = newAttempt()
	RecordUpstreamRateLimit(c, nil)
	require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString("502-503"))
	assert.Equal(t, "stop", DecideRelayRetry(c, err, 1).Action, "429 excluded from retry codes")
}

func TestRequestPolicyEventsReachLogAdminInfo(t *testing.T) {
	previousAutoDisable := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = previousAutoDisable })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set("auto_ban", true)
	c.Set("channel_id", 7)
	state := RequestPolicy(c)
	state.BeginAttempt(&model.Channel{Id: 7}, "default")
	apiErr := types.NewOpenAIError(errors.New("invalid credential"), types.ErrorCodeBadResponseStatusCode, http.StatusUnauthorized)
	RecordPolicyFailure(c, 7, apiErr, DecideRelayRetry(c, apiErr, 0))

	failed := model.NewLogOther()
	AppendRelayLogAdminInfo(c, nil, failed)
	events, ok := failed.Snapshot()["admin_info"].(map[string]any)["request_policy"].([]PolicyEvent)
	require.True(t, ok, "a failed relay exposes its decision events to administrators")
	require.Len(t, events, 3)
	assert.Equal(t, PolicyDecision{Action: "attempt", Reason: "channel_selected", Source: "routing"}, events[0].Decision)
	assert.Equal(t, "default", events[0].Group)
	assert.Equal(t, PolicyDecision{Action: "failure", Reason: "upstream_failure", Source: "upstream"}, events[1].Decision)
	assert.Equal(t, http.StatusUnauthorized, events[1].Status)
	assert.Equal(t, PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}, events[2].Decision)
	assert.Equal(t, "channel_disable_requested", events[2].Health, "the health entry follows the automatic disable rules")
	common.SetContextKey(c, constant.ContextKeyChannelIsMultiKey, true)
	RecordPolicyFailure(c, 7, apiErr, DecideRelayRetry(c, apiErr, 0))
	assert.Equal(t, "key_disable_requested", state.Events()[4].Health)

	state.BeginAttempt(&model.Channel{Id: 8}, "default")
	c.Set("channel_id", 8)
	MarkRequestPolicySuccess(c, nil)
	MarkRequestPolicySuccess(c, nil)
	succeeded := model.NewLogOther()
	AppendRelayLogAdminInfo(c, nil, succeeded)
	events, ok = succeeded.Snapshot()["admin_info"].(map[string]any)["request_policy"].([]PolicyEvent)
	require.True(t, ok, "a successful relay exposes its decision events to administrators")
	require.Len(t, events, 7, "the outcome is recorded once")
	assert.Equal(t, PolicyDecision{Action: "success", Reason: "request_completed", Source: "upstream"}, events[6].Decision)
	assert.Equal(t, 8, events[6].ChannelID)
	assert.Equal(t, 2, events[6].Attempt)
	assert.True(t, state.Successful)

	untouched, _ := gin.CreateTestContext(httptest.NewRecorder())
	other := model.NewLogOther()
	AppendRelayLogAdminInfo(untouched, nil, other)
	assert.NotContains(t, other.Snapshot()["admin_info"], "request_policy", "requests without decisions do not carry an empty record")
}

func TestAlternate429Safety(t *testing.T) {
	affinity := operation_setting.GetChannelAffinitySetting()
	enabled, codes := affinity.RetrySameChannel429, operation_setting.AutomaticRetryStatusCodeRanges
	autoDisable, banCodes := common.AutomaticDisableChannelEnabled, operation_setting.AutomaticDisableStatusCodeRanges
	t.Cleanup(func() {
		affinity.RetrySameChannel429, operation_setting.AutomaticRetryStatusCodeRanges = enabled, codes
		common.AutomaticDisableChannelEnabled, operation_setting.AutomaticDisableStatusCodeRanges = autoDisable, banCodes
	})
	affinity.RetrySameChannel429, common.AutomaticDisableChannelEnabled = true, true
	require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString("429"))
	require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString("429"))
	err := types.WithOpenAIError(types.OpenAIError{Code: "rate_limit_exceeded"}, 429)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	state := RequestPolicy(ctx)
	state.BeginAttempt(&model.Channel{Id: 12}, "default")
	RecordUpstreamRateLimit(ctx, nil)
	ctx.Set("auto_ban", true)
	require.Equal(t, RetryAlternateChannel429, DecideRelayRetry(ctx, err, 1).Reason)
	ctx.Set("auto_ban", false)
	require.Equal(t, RetrySameChannel429, DecideRelayRetry(ctx, err, 1).Reason)
	state.BeginAttempt(&model.Channel{Id: 12}, "default")
	require.Equal(t, "stop", DecideRelayRetry(ctx, err, 1).Action, "no stale upstream status after local error")
	local := types.NewErrorWithStatusCode(errors.New("channel setup"), types.ErrorCodeChannelNoAvailableKey, 429)
	require.Equal(t, "stop", DecideRelayRetry(ctx, local, 1).Action)
	require.Equal(t, "stop", DecideRelayRetry(ctx, local, 0).Action)
	RecordUpstreamRateLimit(ctx, http.Header{"Retry-After": {"60"}})
	require.Equal(t, RetryAlternateChannel429, DecideRelayRetry(ctx, err, 1).Reason)
	require.Equal(t, "stop", DecideRelayRetry(ctx, err, 0).Action)
	state.SessionMode = "strict"
	require.Equal(t, "stop", DecideRelayRetry(ctx, err, 1).Action)
	state.SessionMode = "prefer"
	GetChannelConstraints(ctx).AddPin(dto.ChannelPin{ChannelId: 12, RetryMode: dto.PinRetrySameChannel})
	require.Equal(t, "stop", DecideRelayRetry(ctx, err, 1).Action)
	GetChannelConstraints(ctx).Pins = nil
	reqCtx, cancel := context.WithCancel(ctx.Request.Context())
	ctx.Request = ctx.Request.WithContext(reqCtx)
	cancel()
	require.Equal(t, "stop", DecideRelayRetry(ctx, err, 1).Action)
}

func TestQuotaHostAliases(t *testing.T) {
	require.Equal(t, quotaHost("https://Foo.openai.azure.com:443/openai/v1"), quotaHost("https://foo.services.ai.azure.com./v1"))
	require.Equal(t, quotaHost("https://FOO.openai.azure.com"), quotaHost("https://foo.cognitiveservices.azure.com"))
	require.NotEqual(t, quotaHost("https://foo.openai.azure.com"), quotaHost("https://bar.openai.azure.com"))
	require.Equal(t, quotaHost("https://vendor.test:443/chat"), quotaHost("https://vendor.test/responses"))
	require.Empty(t, quotaHost("relative"))
	require.True(t, overridesCredentials(map[string]any{"Api-Key": "overridden"}))
	require.False(t, overridesCredentials(map[string]any{"X-Debug": "1"}))
}

func TestDefaultOpenAI429Candidate(t *testing.T) {
	p := &RetryParam{limited: []rateLimitScope{{channelID: 1, host: "azure:a"}}}
	candidate := &model.Channel{Id: 2, Type: constant.ChannelTypeOpenAI, Key: "fixture", Status: common.ChannelStatusEnabled}
	require.True(t, p.independentChannel(candidate))
	p.limited[0].host = "api.openai.com"
	require.False(t, p.independentChannel(candidate), "same host remains excluded even for another credential")
	candidate.BaseURL = new("")
	require.False(t, p.independentChannel(candidate))
	candidate.BaseURL = new("https://another.test")
	require.True(t, p.independentChannel(candidate))
	for _, kind := range []int{constant.ChannelTypeAzure, constant.ChannelTypeCustom, constant.ChannelTypeOllama, -1} {
		candidate.Type, candidate.BaseURL = kind, nil
		require.Empty(t, candidate.GetBaseURL())
		require.False(t, p.independentChannel(candidate))
	}
}

func TestCancelledRelayCannotRetry(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx, cancel := context.WithCancel(context.Background())
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	cancel()
	for _, status := range []int{429, 502, 503} {
		e := types.NewOpenAIError(errors.New("busy"), types.ErrorCodeBadResponseStatusCode, status)
		require.Equal(t, "stop", DecideRelayRetry(c, e, 2).Action)
	}
}
