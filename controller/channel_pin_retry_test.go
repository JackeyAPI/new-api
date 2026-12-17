package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRelaySameChannel429(t *testing.T) {
	const (
		modelName = "gpt-6-astra"
		quota     = 100000
		responses = `{"model":"gpt-6-astra","input":"Hello","prompt_cache_key":"same-session","max_output_tokens":32,"stream":true}`
		chat      = `{"model":"gpt-6-astra","messages":[{"role":"user","content":"Hello"}],"max_completion_tokens":32}`
	)
	affinity := operation_setting.GetChannelAffinitySetting()
	oldAffinity, oldRetries := *affinity, common.RetryTimes
	oldCodes := operation_setting.AutomaticRetryStatusCodeRanges
	oldBatch, oldLogs := common.BatchUpdateEnabled, common.LogConsumeEnabled
	oldTimeout, oldUnit := constant.StreamingTimeout, common.QuotaPerUnit
	t.Cleanup(func() {
		*affinity, common.RetryTimes = oldAffinity, oldRetries
		operation_setting.AutomaticRetryStatusCodeRanges = oldCodes
		common.BatchUpdateEnabled, common.LogConsumeEnabled = oldBatch, oldLogs
		constant.StreamingTimeout, common.QuotaPerUnit = oldTimeout, oldUnit
	})
	common.BatchUpdateEnabled, common.LogConsumeEnabled = false, true
	constant.StreamingTimeout, common.QuotaPerUnit = 30, 500000
	require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString("429,502-503"))
	for _, tc := range []struct {
		name, mode, body                      string
		budget, failures, wantCalls           int
		disabled, wantFallback                bool
		sseError                              int
		retryAfter                            string
		changeBeforeRetry                     map[string]any
		quotaCode, quotaType, secondLong      bool
		sameHost, sameKey, otherGroup, cached bool
	}{
		{name: "strict Responses recovers", mode: "strict", body: responses, budget: 1, failures: 1, wantCalls: 2},
		{name: "SSE 429 then JSON Chat", mode: "prefer", body: chat, budget: 1, failures: 1, wantCalls: 2, sseError: 429},
		{name: "SSE 503 then backup JSON Chat", mode: "off", body: chat, budget: 1, failures: 1, wantCalls: 2, sseError: 503, wantFallback: true},
		{name: "Chat with no binding recovers", mode: "prefer", body: chat, budget: 1, failures: 1, wantCalls: 2},
		{name: "second 429 exhausts budget", mode: "prefer", body: responses, budget: 1, failures: 2, wantCalls: 2},
		{name: "strict only retries once", mode: "strict", body: responses, budget: 2, failures: 2, wantCalls: 2},
		{name: "prefer switches after replay", mode: "prefer", body: responses, budget: 2, failures: 2, wantCalls: 3, wantFallback: true, retryAfter: "1"},
		{name: "prefer long hint bypasses replay", mode: "prefer", body: responses, budget: 1, failures: 1, wantCalls: 2, wantFallback: true, retryAfter: "60"},
		{name: "ordinary long hint bypasses replay", mode: "off", body: chat, budget: 1, failures: 1, wantCalls: 2, wantFallback: true, retryAfter: "60", cached: true},
		{name: "ordinary quota code", mode: "off", body: chat, budget: 1, failures: 1, wantCalls: 2, wantFallback: true, quotaCode: true},
		{name: "prefer quota type", mode: "prefer", body: responses, budget: 1, failures: 1, wantCalls: 2, wantFallback: true, quotaType: true},
		{name: "ordinary long cooldown on second 429", mode: "off", body: chat, budget: 2, failures: 2, wantCalls: 3, wantFallback: true, secondLong: true},
		{name: "ordinary duplicate origin cannot bypass cooldown", mode: "off", body: chat, budget: 2, failures: 2, wantCalls: 2, sameHost: true},
		{name: "prefer duplicate key cannot bypass cooldown", mode: "prefer", body: responses, budget: 2, failures: 1, wantCalls: 1, sameKey: true, retryAfter: "60", cached: true},
		{name: "no backup in authorized group", mode: "off", body: chat, budget: 2, failures: 1, wantCalls: 1, otherGroup: true, retryAfter: "60"},
		{name: "no return to A when both are limited", mode: "off", body: chat, budget: 3, failures: 2, wantCalls: 2, wantFallback: true, retryAfter: "60"},
		{name: "disabled preserves normal retry", mode: "prefer", body: responses, budget: 1, failures: 1, wantCalls: 2, disabled: true, wantFallback: true},
		{name: "no retry budget", mode: "strict", body: responses, budget: 0, failures: 1, wantCalls: 1},
		{name: "strict respects long Retry-After", mode: "strict", body: responses, budget: 1, failures: 1, wantCalls: 1, retryAfter: "60"},
		{name: "channel withdrawn", mode: "prefer", body: chat, budget: 1, failures: 1, wantCalls: 1, changeBeforeRetry: map[string]any{"status": common.ChannelStatusManuallyDisabled}},
		{name: "original key rotated", mode: "strict", body: responses, budget: 1, failures: 1, wantCalls: 1, changeBeforeRetry: map[string]any{"key": "replacement\nkey-a2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, token := setupResponsesWSRequestTest(t)
			require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Ability{}))
			require.NoError(t, model.LOG_DB.AutoMigrate(&model.Log{}))
			t.Cleanup(func() { require.NoError(t, model.LOG_DB.Where("token_id = ?", token.Id).Delete(&model.Log{}).Error) })
			require.NoError(t, model.DB.Model(user).Updates(map[string]any{"quota": quota, "setting": `{"billing_preference":"wallet_only"}`}).Error)
			require.NoError(t, model.DB.Model(token).Update("remain_quota", quota).Error)
			common.RetryTimes = tc.budget
			*affinity = operation_setting.ChannelAffinitySetting{
				Enabled: tc.mode != "off", RetrySameChannel429: !tc.disabled, DefaultTTLSeconds: 60,
				Rules: []operation_setting.ChannelAffinityRule{{
					Name: t.Name(), IncludeRuleName: true, ModelRegex: []string{"^gpt-.*$"}, SessionMode: tc.mode,
					KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "gjson", Path: "prompt_cache_key"}},
				}},
			}
			path := "/v1/responses"
			var format types.RelayFormat = types.RelayFormatOpenAIResponses
			reply := `{"type":"response.completed","response":{"id":"resp_local","object":"response","model":"gpt-6-astra","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}}`
			if tc.body == chat {
				path, format = "/v1/chat/completions", types.RelayFormatOpenAI
				reply = `{"id":"chatcmpl-local","object":"chat.completion","model":"gpt-6-astra","choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`
			}
			var calls atomic.Int32
			var lastCall atomic.Int64
			origin := time.Now()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := int(calls.Add(1))
				now := time.Since(origin)
				gap := now - time.Duration(lastCall.Swap(int64(now)))
				if tc.retryAfter == "1" {
					t.Logf("attempt=%d elapsed=%s", attempt, now)
					if attempt == 2 {
						assert.GreaterOrEqual(t, gap, time.Second)
					}
					if attempt == 3 {
						assert.Less(t, gap, 900*time.Millisecond, "independent backup must not sleep for A's cooldown")
					}
				}
				wantKey := "key-a1"
				if tc.wantFallback && attempt == tc.wantCalls {
					wantKey = "key-b"
				}
				assert.Equal(t, wantKey, r.Header.Get("api-key"))
				body, err := io.ReadAll(r.Body)
				if assert.NoError(t, err) {
					assert.JSONEq(t, tc.body, string(body))
				}
				w.Header().Set("Content-Type", "application/json")
				if attempt <= tc.failures {
					if tc.sseError != 0 {
						w.Header().Set("Content-Type", "text/event-stream")
						w.WriteHeader(tc.sseError)
						_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"busy\"}}\n\n")
						return
					}
					if tc.changeBeforeRetry != nil {
						assert.NoError(t, model.DB.Model(&model.Channel{}).Where("name = ?", "A").Updates(tc.changeBeforeRetry).Error)
					}
					if tc.retryAfter != "" {
						w.Header().Set("Retry-After", tc.retryAfter)
					}
					if tc.secondLong && attempt == 2 {
						w.Header().Set("Retry-After", "60")
					}
					w.WriteHeader(http.StatusTooManyRequests)
					if tc.quotaCode {
						_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","code":"insufficient_quota","message":"busy"}}`)
						return
					}
					if tc.quotaType {
						_, _ = io.WriteString(w, `{"error":{"type":"insufficient_quota","code":"rate_limit_exceeded","message":"busy"}}`)
						return
					}
					_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"busy"}}`)
					return
				}
				if tc.body == responses {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\n", reply)
					return
				}
				_, _ = io.WriteString(w, reply)
			}))
			t.Cleanup(upstream.Close)
			backup := httptest.NewServer(upstream.Config.Handler)
			t.Cleanup(backup.Close)
			// A normal retry would pick B. Re-selecting A's polling key would pick key-a2.
			channels := []*model.Channel{
				{Name: "A", Priority: new(int64(2)), Key: "key-a1\nkey-a2", ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}},
				{Name: "B", Priority: new(int64(1)), Key: "key-b"},
			}
			if tc.cached {
				// The polling cursor survives cache reloads by design.
				channels[0].Key, channels[0].ChannelInfo = "key-a1", model.ChannelInfo{}
			}
			if tc.body == responses {
				channels[1].Priority = new(int64(3)) // The bound channel wins over higher priority B.
			}
			for _, c := range channels {
				c.Type, c.Status = constant.ChannelTypeAzure, common.ChannelStatusEnabled
				c.Group, c.Models, c.BaseURL = "default", modelName, &upstream.URL
				if c.Name == "B" {
					if !tc.sameHost {
						c.BaseURL = &backup.URL
					}
					if tc.sameKey {
						c.Key = "key-a1"
					}
					if tc.otherGroup {
						c.Group = "other"
					}
				}
				require.NoError(t, model.DB.Create(c).Error)
				require.NoError(t, c.AddAbilities(model.DB))
				t.Cleanup(func() {
					require.NoError(t, model.DB.Where("channel_id = ?", c.Id).Delete(&model.Ability{}).Error)
					require.NoError(t, model.DB.Delete(c).Error)
				})
			}
			if tc.cached {
				common.MemoryCacheEnabled = true
				require.NoError(t, model.ReloadChannelCache())
			}
			if tc.body == responses {
				previous, _ := gin.CreateTestContext(httptest.NewRecorder())
				previous.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
				service.GetPreferredChannelByAffinity(previous, modelName, "default")
				service.RecordChannelAffinity(previous, channels[0].Id)
				common.CleanupBodyStorage(previous)
				t.Cleanup(func() { service.ClearCurrentChannelAffinityCache(previous) })
			}
			gateway := gin.New()
			gateway.POST(path, middleware.RequestId(), middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
				Relay(c, format)
			})
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer sk-"+token.Key)
			resp := httptest.NewRecorder()
			gateway.ServeHTTP(resp, req)
			require.Equal(t, tc.wantCalls, int(calls.Load()), resp.Body.String())
			var logs []model.Log
			require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", resp.Header().Get(common.RequestIdKey), model.LogTypeConsume).Find(&logs).Error)
			remaining := quota
			if tc.failures == tc.wantCalls {
				assert.Equal(t, http.StatusTooManyRequests, resp.Code)
				assert.Empty(t, logs)
			} else {
				require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
				if tc.body == responses {
					assert.Contains(t, resp.Body.String(), reply)
					assert.NotContains(t, resp.Body.String(), "rate_limit_exceeded")
				} else {
					assert.JSONEq(t, reply, resp.Body.String())
				}
				require.Len(t, logs, 1)
				if !tc.disabled && tc.sseError < 500 {
					if tc.wantFallback {
						assert.Contains(t, logs[0].Other, service.RetryAlternateChannel429)
					}
					if tc.wantFallback && tc.wantCalls == 2 {
						assert.NotContains(t, logs[0].Other, service.RetrySameChannel429)
					} else {
						assert.Contains(t, logs[0].Other, service.RetrySameChannel429)
					}
				}
				billed := channels[0]
				if tc.wantFallback {
					billed = channels[1]
				}
				assert.Equal(t, billed.Id, logs[0].ChannelId)
				assert.Equal(t, 50, logs[0].Quota) // 5 input, 1 output, settled once.
				remaining -= 50
			}
			// Failed requests refund the reservation asynchronously.
			require.Eventually(t, func() bool {
				balance, err := model.GetUserQuota(user.Id, true)
				key, tokenErr := model.GetTokenById(token.Id)
				return err == nil && tokenErr == nil && balance == remaining && key.RemainQuota == remaining
			}, 2*time.Second, 10*time.Millisecond)
		})
	}
}

func TestShouldRetryHonorsPinRetryMode(t *testing.T) {
	openaiErr := types.NewOpenAIError(errors.New("upstream"), types.ErrorCodeBadResponseStatusCode, http.StatusInternalServerError)

	c := newPinRetryContext()
	assert.True(t, service.ShouldRetryRelayError(c, openaiErr, 1))

	origin := newPinRetryContext()
	service.GetChannelConstraints(origin).AddPin(dto.ChannelPin{
		ChannelId: 2,
		Source:    dto.PinSourceOriginTask,
		Rank:      dto.PinRankOriginTask,
		RetryMode: dto.PinRetrySameChannel,
	})
	assert.True(t, service.ShouldRetryRelayError(origin, openaiErr, 1), "origin pin retries on the same channel")

	token := newPinRetryContext()
	service.GetChannelConstraints(token).AddPin(dto.ChannelPin{
		ChannelId: 1,
		Source:    dto.PinSourceToken,
		Rank:      dto.PinRankToken,
		RetryMode: dto.PinRetrySingleAttempt,
	})
	assert.Equal(t, service.PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}, service.DecideRelayRetry(token, openaiErr, 1), "token pin suppresses retry")
}

func TestShouldRetryTaskRelayHonorsPinRetryMode(t *testing.T) {
	taskErr := &dto.TaskError{StatusCode: http.StatusInternalServerError}

	c := newPinRetryContext()
	assert.Equal(t, "retry", decideTaskRetry(c, taskErr, 1).Action)

	origin := newPinRetryContext()
	service.GetChannelConstraints(origin).AddPin(dto.ChannelPin{
		ChannelId: 2,
		Source:    dto.PinSourceOriginTask,
		Rank:      dto.PinRankOriginTask,
		RetryMode: dto.PinRetrySameChannel,
	})
	assert.Equal(t, "retry", decideTaskRetry(origin, taskErr, 1).Action)

	token := newPinRetryContext()
	service.GetChannelConstraints(token).AddPin(dto.ChannelPin{
		ChannelId: 1,
		Source:    dto.PinSourceToken,
		Rank:      dto.PinRankToken,
		RetryMode: dto.PinRetrySingleAttempt,
	})
	assert.Equal(t, service.PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}, decideTaskRetry(token, taskErr, 1))
}

func TestSameChannelPinsMergeToStricterRetryMode(t *testing.T) {
	c := newPinRetryContext()
	constraints := service.GetChannelConstraints(c)
	constraints.AddPin(dto.ChannelPin{
		ChannelId: 7,
		Source:    dto.PinSourceOriginTask,
		Rank:      dto.PinRankOriginTask,
		RetryMode: dto.PinRetrySameChannel,
	})
	constraints.AddPin(dto.ChannelPin{
		ChannelId: 7,
		Source:    dto.PinSourceToken,
		Rank:      dto.PinRankToken,
		RetryMode: dto.PinRetrySingleAttempt,
	})
	pin, found, overridden := constraints.ResolvedPin()
	require.True(t, found)
	assert.Equal(t, 7, pin.ChannelId)
	assert.Equal(t, dto.PinRetrySingleAttempt, pin.RetryMode)
	assert.Empty(t, overridden)
	assert.False(t, service.ShouldRetryRelayError(c, types.NewOpenAIError(errors.New("upstream"), types.ErrorCodeBadResponseStatusCode, http.StatusInternalServerError), 1))
}

func newPinRetryContext() *gin.Context {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	return c
}

func TestRequestPolicyConfigReturnsSettingsWithoutMigration(t *testing.T) {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	GetRequestPolicy(ctx)
	assert.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.True(t, response.Success)
	assert.Contains(t, response.Data, "options")
	assert.NotContains(t, response.Data, "migration")
	assert.NotContains(t, response.Data, "differences")
}

func TestChannelAffinityRetryPriorities(t *testing.T) {
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := ""
			if dialect.env != "" {
				dsn = os.Getenv(dialect.env)
				if dsn == "" {
					t.Skipf("%s not configured", dialect.env)
				}
			}
			db := modelManagementDB(t, dialect.kind, dsn)
			previousRetryTimes := common.RetryTimes
			previousGroups := setting.UserUsableGroups2JSONString()
			previousMaxGroups := setting.GetMaxTokenAutoGroups()
			affinity := operation_setting.GetChannelAffinitySetting()
			previousAffinity := *affinity
			t.Cleanup(func() {
				common.RetryTimes = previousRetryTimes
				*affinity = previousAffinity
				require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousGroups))
				require.NoError(t, setting.UpdateMaxTokenAutoGroups(fmt.Sprint(previousMaxGroups)))
			})
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP","empty":"Empty"}`))
			require.NoError(t, setting.UpdateMaxTokenAutoGroups("2"))
			require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1,"empty":1}`))
			const modelName = "affinity-retry-test"
			for _, spec := range []struct {
				id       int
				priority int64
				group    string
			}{{24, 4, "default"}, {27, 3, "default"}, {30, 2, "default"}, {34, 4, "vip"}, {37, 3, "vip"}} {
				channel := model.Channel{
					Id: spec.id, Name: fmt.Sprintf("channel-%d", spec.id), Type: constant.ChannelTypeOpenAI,
					Key: "test-only", Status: common.ChannelStatusEnabled, Models: modelName, Group: spec.group,
					Priority: common.GetPointer(spec.priority), Weight: common.GetPointer(uint(1)),
				}
				require.NoError(t, db.Create(&channel).Error)
				require.NoError(t, channel.AddAbilities(db))
			}
			for _, cached := range []bool{false, true} {
				common.MemoryCacheEnabled = cached
				model.InitChannelCache()
				for _, tc := range []struct {
					name, mode string
					binding    int
					retries    int
					autoGroups []string
					crossGroup bool
					want       []int
				}{
					{name: "ordinary routing", mode: "off", retries: 2, want: []int{24, 27, 30}},
					{name: "affinity miss", mode: "prefer", retries: 2, want: []int{24, 27, 30}},
					{name: "affinity hit", mode: "prefer", binding: 27, retries: 2, want: []int{27, 24, 30}},
					{name: "no retry budget", mode: "prefer", binding: 27, want: []int{27}},
					{name: "one retry", mode: "prefer", binding: 27, retries: 1, want: []int{27, 24}},
					{name: "strict session", mode: "strict", binding: 27, retries: 2, want: []int{27}},
					{name: "auto group", mode: "prefer", binding: 27, retries: 1, autoGroups: []string{"default", "vip"}, want: []int{27, 24}},
					{name: "cross group", mode: "prefer", binding: 27, retries: 1, autoGroups: []string{"default", "vip"}, crossGroup: true, want: []int{27, 24, 34, 37}},
					{name: "skip empty group", mode: "prefer", binding: 27, retries: 1, autoGroups: []string{"empty", "default"}, want: []int{27, 24}},
				} {
					t.Run(fmt.Sprintf("cache=%t/%s", cached, tc.name), func(t *testing.T) {
						common.RetryTimes = tc.retries
						*affinity = operation_setting.ChannelAffinitySetting{
							Enabled: true, DefaultTTLSeconds: 60, MaxEntries: 100,
							Rules: []operation_setting.ChannelAffinityRule{{
								Name: t.Name(), ModelRegex: []string{"^" + modelName + "$"}, SessionMode: tc.mode,
								KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "request_header", Key: "X-Session"}},
							}},
						}
						ctx := newPinRetryContext()
						ctx.Request.Header.Set("X-Session", t.Name())
						group := "default"
						common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
						if tc.autoGroups != nil {
							group = "auto"
							common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, tc.autoGroups)
							common.SetContextKey(ctx, constant.ContextKeyTokenCrossGroupRetry, tc.crossGroup)
						}
						if tc.binding != 0 {
							_, found := service.GetPreferredChannelByAffinity(ctx, modelName, group)
							require.False(t, found)
							service.RecordChannelAffinity(ctx, tc.binding)
							t.Cleanup(func() { service.ClearCurrentChannelAffinityCache(ctx) })
						}
						// HTTP distribution and the relay loop use separate RetryParam values.
						channel, selectedGroup, selectionErr := service.SelectChannelForRequest(ctx, modelName, &service.RetryParam{Ctx: ctx, TokenGroup: group, ModelName: modelName})
						require.Nil(t, selectionErr)
						require.NotNil(t, channel)
						retry := &service.RetryParam{Ctx: ctx, TokenGroup: group, ModelName: modelName}
						upstreamErr := types.NewOpenAIError(errors.New("upstream failure"), types.ErrorCodeBadResponseStatusCode, http.StatusInternalServerError)
						var attempts []int
						for ; retry.GetRetry() <= common.RetryTimes; retry.IncreaseRetry() {
							if len(attempts) > 0 {
								var err error
								channel, selectedGroup, err = service.CacheGetRandomSatisfiedChannel(retry)
								require.NoError(t, err)
								if channel == nil {
									break
								}
							}
							common.SetContextKey(ctx, constant.ContextKeyChannelId, channel.Id)
							service.RequestPolicy(ctx).BeginAttempt(channel, selectedGroup)
							service.AppendUsedChannel(ctx, channel.Id)
							attempts = append(attempts, channel.Id)
							require.LessOrEqual(t, len(attempts), len(tc.want), "retry budget must not increase")
							decision := service.DecideRelayRetry(ctx, upstreamErr, common.RetryTimes-retry.GetRetry())
							if retry.PrepareRelayRetry(decision, upstreamErr).Action != "retry" {
								break
							}
						}
						assert.Equal(t, tc.want, attempts)
					})
				}
			}
		})
	}
}

func TestRelayServerErrorFailover(t *testing.T) {
	oldCodes := operation_setting.AutomaticRetryStatusCodeRanges
	affinity := operation_setting.GetChannelAffinitySetting()
	oldReplay := affinity.RetrySameChannel429
	affinity.RetrySameChannel429 = true
	t.Cleanup(func() {
		operation_setting.AutomaticRetryStatusCodeRanges = oldCodes
		affinity.RetrySameChannel429 = oldReplay
	})
	require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString("429,500,502-503"))
	for _, status := range []int{500, 502, 503, 429} {
		c := newPinRetryContext()
		c.Header("Content-Type", "text/event-stream")
		_, err := c.Writer.WriteString("data: partial\n\n")
		require.NoError(t, err)
		upstream := types.NewOpenAIError(errors.New("upstream failure"), types.ErrorCodeBadResponseStatusCode, status)
		require.Equal(t, "stop", service.DecideRelayRetry(c, upstream, 2).Action, "no replay after sending content, status %d", status)
	}
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := os.Getenv(dialect.env)
			if dialect.env != "" && dsn == "" {
				t.Skipf("%s not configured", dialect.env)
			}
			db := modelManagementDB(t, dialect.kind, dsn)
			const modelName = "server-failover"
			// A and C are peers. L is a lower tier. The last two channels
			// must remain unavailable even when the first three fail.
			for _, spec := range []struct {
				id, priority int
				group        string
			}{{1, 10, "default"}, {2, 10, "default"}, {3, 5, "default"}, {4, 10, "other"}, {5, 10, "default"}} {
				ch := model.Channel{Id: spec.id, Name: fmt.Sprint("channel-", spec.id), Type: constant.ChannelTypeOpenAI,
					Key: fmt.Sprint("key-", spec.id), BaseURL: new(fmt.Sprintf("https://upstream-%d.test", spec.id)),
					Group: spec.group, Status: common.ChannelStatusEnabled, Models: modelName,
					Priority: new(int64(spec.priority)), Weight: new(uint(100))}
				if spec.id == 5 {
					ch.Status = common.ChannelStatusManuallyDisabled
				}
				require.NoError(t, db.Create(&ch).Error)
				require.NoError(t, ch.AddAbilities(db))
			}
			for _, cached := range []bool{false, true} {
				common.MemoryCacheEnabled = cached
				require.NoError(t, model.ReloadChannelCache())
				for _, statuses := range [][]int{{500, 502, 503}, {503, 500, 502}, {429, 502, 503}, {503, 429, 500}} {
					t.Run(fmt.Sprintf("cache=%t/status=%v", cached, statuses), func(t *testing.T) {
						ctx := newPinRetryContext()
						retry := &service.RetryParam{Ctx: ctx, TokenGroup: "default", ModelName: modelName}
						ch, err := model.CacheGetChannel(1)
						require.NoError(t, err)
						for i, status := range statuses {
							require.NotNil(t, ch)
							require.Equal(t, i+1, ch.Id, "select the remaining peer before the lower tier")
							require.Nil(t, middleware.SetupContextForSelectedChannel(ctx, ch, modelName))
							service.RequestPolicy(ctx).BeginAttempt(ch, "default")
							service.AppendUsedChannel(ctx, ch.Id)
							upstream := types.NewOpenAIError(errors.New("unavailable"), types.ErrorCodeBadResponseStatusCode, status)
							if status == 429 {
								service.RecordUpstreamRateLimit(ctx, http.Header{"Retry-After": {"60"}})
							}
							decision := service.DecideRelayRetry(ctx, upstream, 3-i)
							if status == 429 {
								require.Equal(t, service.RetryAlternateChannel429, decision.Reason)
							}
							require.Equal(t, "retry", retry.PrepareRelayRetry(decision, upstream).Action)
							retry.IncreaseRetry()
							ch, _, err = service.CacheGetRandomSatisfiedChannel(retry)
							require.NoError(t, err)
						}
						require.Nil(t, ch, "no repeat when all authorized channels failed")
					})
				}
			}
		})
	}
}

func TestRequestPolicyRoutingDatabaseMatrix(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := ""
			if dialect.env != "" {
				dsn = os.Getenv(dialect.env)
				if dsn == "" {
					t.Skipf("%s not configured", dialect.env)
				}
			}
			db := modelManagementDB(t, dialect.kind, dsn)
			previousGroups := setting.UserUsableGroups2JSONString()
			previousRatios, err := common.Marshal(ratio_setting.GetGroupRatioCopy())
			require.NoError(t, err)
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default"}`))
			require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1}`))
			t.Cleanup(func() {
				require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousGroups))
				require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(string(previousRatios)))
			})
			// Channel 1 holds the session binding but is no longer usable.
			channels := []model.Channel{
				{Id: 1, Name: "A", Type: 1, Key: "test-only", Status: common.ChannelStatusAutoDisabled, Models: "policy-test", Group: "default", Priority: common.GetPointer(int64(10))},
				{Id: 2, Name: "B", Type: 1, Key: "test-only", Status: common.ChannelStatusEnabled, Models: "policy-test", Group: "default", Priority: common.GetPointer(int64(5))},
			}
			for i := range channels {
				require.NoError(t, db.Create(&channels[i]).Error)
				require.NoError(t, channels[i].AddAbilities(db))
			}
			affinity := operation_setting.GetChannelAffinitySetting()
			previousAffinity := *affinity
			t.Cleanup(func() { *affinity = previousAffinity })
			for _, cached := range []bool{false, true} {
				for _, keep := range []bool{false, true} {
					for _, tc := range []struct {
						globalMode, ruleMode string
						blocked              bool
					}{
						{"strict", "inherit", true},
						{"prefer", "strict", true},
						{"prefer", "inherit", false},
						{"strict", "prefer", false},
					} {
						t.Run(fmt.Sprintf("cache=%t/keep=%t/global=%s/rule=%s", cached, keep, tc.globalMode, tc.ruleMode), func(t *testing.T) {
							common.MemoryCacheEnabled = cached
							model.InitChannelCache()
							snapshot, err := model.BuildRequestPolicy(map[string]string{
								"channel_affinity_setting.enabled":                  "true",
								"channel_affinity_setting.session_mode":             tc.globalMode,
								"channel_affinity_setting.keep_on_channel_disabled": fmt.Sprint(keep),
								"channel_affinity_setting.rules":                    fmt.Sprintf(`[{"name":"session","model_regex":[".*"],"key_sources":[{"type":"request_header","key":"X-Session"}],"session_mode":%q}]`, tc.ruleMode),
							})
							require.NoError(t, err)
							*affinity = snapshot.Affinity
							seed := newPinRetryContext()
							seed.Request.Header.Set("X-Session", t.Name())
							_, found := service.GetPreferredChannelByAffinity(seed, "policy-test", "default")
							require.False(t, found)
							seed.Set("channel_id", 1)
							service.RecordChannelAffinity(seed, 1)
							t.Cleanup(func() { service.ClearCurrentChannelAffinityCache(seed) })
							bound, found := service.GetPreferredChannelByAffinity(seed, "policy-test", "default")
							require.True(t, found)
							require.Equal(t, 1, bound)

							request := newPinRetryContext()
							request.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"policy-test"}`))
							request.Request.Header.Set("Content-Type", "application/json")
							request.Request.Header.Set("X-Session", t.Name())
							common.SetContextKey(request, constant.ContextKeyUsingGroup, "default")
							middleware.Distribute()(request)
							events := service.RequestPolicy(request).Events()
							assert.True(t, slices.ContainsFunc(events, func(event service.PolicyEvent) bool { return event.Decision.Reason == "session_rule_matched" }), "decision events are recorded for every request")
							bound, found = service.GetPreferredChannelByAffinity(seed, "policy-test", "default")
							if tc.blocked {
								assert.Equal(t, http.StatusServiceUnavailable, request.Writer.Status())
								assert.True(t, request.IsAborted())
								assert.Equal(t, keep, found, "binding retention is independent of strict request handling")
								if found {
									assert.Equal(t, 1, bound)
								}
								return
							}
							assert.False(t, request.IsAborted())
							assert.Equal(t, 2, common.GetContextKeyInt(request, constant.ContextKeyChannelId), "prefer falls back to the next eligible channel")
							require.True(t, found)
							assert.Equal(t, 2, bound, "a successful fallback rebinds the session")
						})
					}
				}
			}
		})
	}
}

func TestRateLimitBackupRoutingMatrix(t *testing.T) {
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := os.Getenv(dialect.env)
			if dialect.env != "" && dsn == "" {
				t.Skipf("%s not configured", dialect.env)
			}
			db := modelManagementDB(t, dialect.kind, dsn)
			const modelName = "backup-429"
			for _, spec := range []struct {
				id              int
				key, group, url string
			}{
				{1, "key-a", "default", "https://a.openai.azure.com"},
				{2, "key-a", "default", "https://different.test"},
				{3, "unique", "default", "https://a.services.ai.azure.com"},
				{4, "unique\nkey-a", "default", "https://multikey.test"},
				{5, "key-b", "default", "https://b.openai.azure.com"},
				{6, "key-c", "default", "https://c.openai.azure.com"},
				{7, "key-d", "elsewhere", "https://d.openai.azure.com"},
			} {
				ch := model.Channel{Id: spec.id, Name: fmt.Sprint("channel-", spec.id), Type: constant.ChannelTypeAzure,
					Key: spec.key, Group: spec.group, BaseURL: &spec.url, Status: common.ChannelStatusEnabled, Models: modelName,
					Priority: new(int64(10 - spec.id)), Weight: new(uint(1))}
				if spec.id == 4 {
					ch.ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2}
				}
				require.NoError(t, db.Create(&ch).Error)
				require.NoError(t, ch.AddAbilities(db))
			}
			for _, cached := range []bool{false, true} {
				t.Run(fmt.Sprintf("cache=%t", cached), func(t *testing.T) {
					common.MemoryCacheEnabled = cached
					require.NoError(t, model.ReloadChannelCache())
					ctx := newPinRetryContext()
					common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
					common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, []string{"default", "elsewhere"})
					common.SetContextKey(ctx, constant.ContextKeyTokenCrossGroupRetry, true)
					param := &service.RetryParam{Ctx: ctx, TokenGroup: "auto", ModelName: modelName}
					state := service.RequestPolicy(ctx)
					channel, err := model.CacheGetChannel(1)
					require.NoError(t, err)
					for _, wantID := range []int{5, 6, 0} {
						state.BeginAttempt(channel, "default")
						require.Nil(t, middleware.SetupContextForSelectedChannel(ctx, channel, modelName))
						step := param.PrepareRateLimitRetry(service.PolicyDecision{Action: "retry", Reason: service.RetryAlternateChannel429})
						if wantID == 0 {
							require.Equal(t, "stop", step.Action, "must not route back or change groups")
							break
						}
						require.Equal(t, "retry", step.Action)
						var group string
						channel, group, err = service.CacheGetRandomSatisfiedChannel(param)
						require.NoError(t, err)
						require.NotNil(t, channel)
						require.Equal(t, "default", group)
						require.Equal(t, wantID, channel.Id)
					}
					// The exclusions must not modify shared routing or the next request.
					ordinary, err := model.GetRandomSatisfiedChannel("default", modelName, 0, nil)
					require.NoError(t, err)
					require.NotNil(t, ordinary)
					require.Equal(t, 1, ordinary.Id)
				})
			}
		})
	}
}

func TestOpenAIDefaultRelayURL(t *testing.T) {
	for _, tc := range []struct {
		name string
		base *string
		host string
	}{
		{"NULL", nil, "https://api.openai.com"},
		{"empty", new(""), "https://api.openai.com"},
		{"configured", new("https://proxy.test"), "https://proxy.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := &model.Channel{Id: 11, Type: constant.ChannelTypeOpenAI, Key: "fixture", BaseURL: tc.base}
			for path, mode := range map[string]int{"/v1/chat/completions": relayconstant.RelayModeChatCompletions, "/v1/responses": relayconstant.RelayModeResponses} {
				c := newPinRetryContext()
				c.Request.URL.Path = path
				require.Nil(t, middleware.SetupContextForSelectedChannel(c, ch, "gpt-6.2-astra"))
				info := &relaycommon.RelayInfo{RequestURLPath: path, RelayMode: mode}
				info.InitChannelMeta(c)
				url, err := (&openai.Adaptor{}).GetRequestURL(info)
				require.NoError(t, err)
				require.Equal(t, tc.host+path, url)
			}
			require.Equal(t, tc.base, ch.BaseURL)
		})
	}
}

func TestRelayRouteShadow(t *testing.T) {
	const (
		path      = "/v1/responses"
		group     = "SKU-5648"
		modelName = "gpt-6.2-astra"
		incoming  = `{"model":"gpt-6.2-astra","input":"private prompt","prompt_cache_key":"private session","max_output_tokens":32,"stream":true}`
		limited   = `{"error":{"code":"rate_limit_exceeded","type":"rate_limit_error","message":"private error"}}`
		success   = "data: " + `{"type":"response.completed","response":{"id":"resp_ok","object":"response","status":"completed","output":[],"usage":{"input_tokens":125,"output_tokens":5,"total_tokens":130,"input_tokens_details":{"cached_tokens":25}}}}` + "\n\n"
		failed    = "data: " + `{"type":"response.failed","response":{"id":"resp_failed","object":"response","status":"failed","usage":null,"error":{"code":"rate_limit_exceeded","type":"rate_limit_error","message":"private error"}}}` + "\n\n"
	)
	user, token := setupResponsesWSRequestTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Ability{}))
	require.NoError(t, model.LOG_DB.AutoMigrate(&model.Log{}))
	t.Cleanup(func() { require.NoError(t, model.LOG_DB.Where("token_id = ?", token.Id).Delete(&model.Log{}).Error) })
	require.NoError(t, model.DB.Model(user).Updates(map[string]any{"group": group, "quota": 1000000, "setting": `{"billing_preference":"wallet_only"}`}).Error)
	require.NoError(t, model.DB.Model(token).Update("remain_quota", 1000000).Error)
	client, err := service.GetHttpClientWithProxy("")
	require.NoError(t, err)
	affinity := operation_setting.GetChannelAffinitySetting()
	oldAffinity, oldRetries, oldTransport := *affinity, common.RetryTimes, client.Transport
	oldCodes := operation_setting.AutomaticRetryStatusCodeRanges
	oldBatch, oldLogs := common.BatchUpdateEnabled, common.LogConsumeEnabled
	oldTimeout, oldShadow := constant.StreamingTimeout, constant.RouteV22Enabled
	t.Cleanup(func() {
		*affinity, common.RetryTimes, client.Transport = oldAffinity, oldRetries, oldTransport
		operation_setting.AutomaticRetryStatusCodeRanges = oldCodes
		common.BatchUpdateEnabled, common.LogConsumeEnabled = oldBatch, oldLogs
		constant.StreamingTimeout, constant.RouteV22Enabled = oldTimeout, oldShadow
	})
	common.BatchUpdateEnabled, common.LogConsumeEnabled = false, true
	constant.StreamingTimeout, common.RetryTimes = 30, 2
	require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString("429"))
	channels := []*model.Channel{
		{Name: "shadow-first", Key: "test-a", Priority: new(int64(2)), BaseURL: new("https://a.example.test")},
		{Name: "shadow-other", Key: "test-b", Priority: new(int64(1)), BaseURL: new("https://b.example.test")},
	}
	for _, ch := range channels {
		ch.Type, ch.Status, ch.Group, ch.Models = constant.ChannelTypeAzure, common.ChannelStatusEnabled, group, modelName
		require.NoError(t, model.DB.Create(ch).Error)
		require.NoError(t, ch.AddAbilities(model.DB))
		t.Cleanup(func() {
			require.NoError(t, model.DB.Where("channel_id = ?", ch.Id).Delete(&model.Ability{}).Error)
			require.NoError(t, model.DB.Delete(ch).Error)
		})
	}
	for _, test := range []struct {
		name, source          string
		failures              int
		disabled, streamError bool
	}{
		{name: "disabled", disabled: true},
		{name: "weighted replay succeeds", source: "weighted", failures: 1},
		{name: "bound replay exhausted then failover", source: "affinity", failures: 2},
		{name: "pin over successful transport with failed stream", source: "pinned", streamError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			constant.RouteV22Enabled = !test.disabled
			*affinity = operation_setting.ChannelAffinitySetting{
				Enabled: test.source == "affinity", RetrySameChannel429: true, DefaultTTLSeconds: 60,
				Rules: []operation_setting.ChannelAffinityRule{{
					Name: t.Name(), IncludeRuleName: true, ModelRegex: []string{"^gpt-.*$"}, SessionMode: "prefer",
					KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "gjson", Path: "prompt_cache_key"}},
				}},
			}
			if affinity.Enabled {
				previous, _ := gin.CreateTestContext(httptest.NewRecorder())
				previous.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(incoming))
				service.GetPreferredChannelByAffinity(previous, modelName, group)
				service.RecordChannelAffinity(previous, channels[0].Id)
				common.CleanupBodyStorage(previous)
				t.Cleanup(func() { service.ClearCurrentChannelAffinityCache(previous) })
			}
			logFile := captureShadowEvents(t)
			calls := 0
			client.Transport = probeTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls <= test.failures {
					return probeTestReply(http.StatusTooManyRequests, limited), nil
				}
				reply := success
				if test.streamError {
					reply = failed
				}
				resp := probeTestReply(http.StatusOK, reply)
				resp.Header.Set("Content-Type", "text/event-stream")
				return resp, nil
			})
			gateway := gin.New()
			gateway.POST(path, middleware.RequestId(), middleware.TokenAuth(), func(c *gin.Context) {
				if test.source == "pinned" {
					service.GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: channels[0].Id, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt})
				}
			}, middleware.Distribute(), func(c *gin.Context) { Relay(c, types.RelayFormatOpenAIResponses) })
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(incoming))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer sk-"+token.Key)
			response := httptest.NewRecorder()
			gateway.ServeHTTP(response, request)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.Equal(t, test.failures+1, calls)
			data, err := os.ReadFile(logFile.Name())
			require.NoError(t, err)
			var events []gjson.Result
			for line := range strings.SplitSeq(string(data), "\n") {
				if _, raw, ok := strings.Cut(line, " | jackey_route_v22 "); ok {
					require.True(t, gjson.Valid(raw))
					assert.NotContains(t, raw, "private")
					assert.NotContains(t, raw, token.Key)
					assert.NotContains(t, raw, "test-a")
					event := gjson.Parse(raw)
					assert.Equal(t, response.Header().Get(common.RequestIdKey), event.Get("id").String())
					assert.Equal(t, group, event.Get("group").String())
					assert.Equal(t, modelName, event.Get("model").String())
					assert.True(t, event.Get("sent").Bool())
					assert.Positive(t, event.Get("start").Int())
					assert.GreaterOrEqual(t, event.Get("end").Int(), event.Get("start").Int())
					events = append(events, event)
				}
			}
			if test.disabled {
				require.Empty(t, events)
				return
			}
			require.Len(t, events, 1+test.failures/2)
			assert.Equal(t, test.source, events[0].Get("src").String())
			assert.EqualValues(t, channels[0].Id, events[0].Get("ch").Int())
			assert.EqualValues(t, min(2, calls), events[0].Get("sends").Int())
			assert.Equal(t, test.failures > 0, events[0].Get("same_retry").Bool())
			if len(events) == 2 {
				assert.Equal(t, "limited", events[0].Get("outcome").String())
				assert.EqualValues(t, 429, events[0].Get("http").Int())
				assert.False(t, events[0].Get("last").Bool())
				assert.Equal(t, "retry", events[1].Get("src").String())
				assert.False(t, events[1].Get("same_retry").Bool())
				assert.EqualValues(t, channels[1].Id, events[1].Get("ch").Int())
			}
			last := events[len(events)-1]
			assert.True(t, last.Get("last").Bool())
			assert.EqualValues(t, calls, last.Get("attempt").Int())
			assert.EqualValues(t, 200, last.Get("http").Int())
			if test.streamError {
				assert.Equal(t, "limited", last.Get("outcome").String())
				assert.EqualValues(t, -1, last.Get("input").Int())
				assert.EqualValues(t, -1, last.Get("cached").Int())
			} else {
				assert.Equal(t, "success", last.Get("outcome").String())
				assert.EqualValues(t, 125, last.Get("input").Int())
				assert.EqualValues(t, 25, last.Get("cached").Int())
			}
		})
	}
}

func captureShadowEvents(t *testing.T) *os.File {
	t.Helper()
	logFile, err := os.CreateTemp(t.TempDir(), "shadow-")
	require.NoError(t, err)
	common.LogWriterMu.Lock()
	previousWriter := gin.DefaultWriter
	gin.DefaultWriter = logFile
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultWriter = previousWriter
		common.LogWriterMu.Unlock()
		require.NoError(t, logFile.Close())
	})
	return logFile
}

func TestRouteShadowAttributionBoundaries(t *testing.T) {
	old := constant.RouteV22Enabled
	constant.RouteV22Enabled = true
	t.Cleanup(func() { constant.RouteV22Enabled = old })
	for _, tc := range []struct {
		name                                                    string
		status                                                  int
		code, responseStatus, want                              string
		unsent, multi, otherGroup, unconfirmedNext, cancelAfter bool
	}{
		{name: "local rejection", unsent: true},
		{name: "other pool", status: 200, otherGroup: true},
		{name: "not a single key", status: 200, multi: true},
		{name: "client cancellation before finalization", status: 200, cancelAfter: true, want: "excluded"},
		{name: "completed reply", status: 200, responseStatus: "completed", want: "success"},
		{name: "pending with usage", status: 200, responseStatus: "in_progress", want: "unknown"},
		{name: "cancelled with usage", status: 200, responseStatus: "cancelled", want: "excluded"},
		{name: "failed with usage", status: 200, responseStatus: "failed", want: "failed"},
		{name: "subsequent send unconfirmed", status: 429, unconfirmedNext: true, want: "limited"},
		{name: "credential rejected", status: 401, want: "key"},
		{name: "ambiguous forbidden", status: 403, want: "unknown"},
		{name: "explicit key", status: 403, code: "invalid_api_key", want: "key"},
		{name: "explicit policy", status: 403, code: "content_filter", want: "excluded"},
		{name: "missing deployment", status: 404, code: "DeploymentNotFound", want: "deployment"},
		{name: "confirmed upstream overload", status: 503, want: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logFile := captureShadowEvents(t)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			c.Set(common.RequestIdKey, "generated-gateway-id")
			info := &relaycommon.RelayInfo{
				RequestId: c.GetString(common.RequestIdKey), StartTime: time.Now(), OriginModelName: "gpt-6.2-astra",
				ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 7, ChannelIsMultiKey: tc.multi},
			}
			if tc.responseStatus != "" {
				c.Request.URL.Path = "/v1/responses"
				body := []byte(`{"status":"` + tc.responseStatus + `","usage":{"input_tokens":20,"output_tokens":5}}`)
				var reply kitdto.OpenAIResponsesResponse
				require.NoError(t, common.Unmarshal(body, &reply))
				info.UsageEvidence.ObserveResponses(body, false, &reply)
				c.Data(200, "application/json", body)
			}
			shadow := service.NewRouteShadow(c, info)
			require.NotNil(t, shadow)
			group := "SKU-5648"
			if tc.otherGroup {
				group = "default"
			}
			state := service.RequestPolicy(c)
			state.BeginAttempt(&model.Channel{Id: 7, Type: constant.ChannelTypeAzure}, group)
			if !tc.unsent {
				state.RecordUpstreamHTTP(&http.Response{StatusCode: tc.status}, "sent")
			}
			var apiErr *types.NewAPIError
			if tc.status >= 400 {
				apiErr = types.WithOpenAIError(types.OpenAIError{Code: tc.code}, tc.status)
			}
			shadow.Observe(c, info, apiErr, false)
			if tc.cancelAfter {
				c.String(200, "ok")
				cancel()
			}
			if tc.unconfirmedNext {
				state.BeginAttempt(&model.Channel{Id: 8, Type: constant.ChannelTypeAzure}, group)
				state.RecordUpstreamHTTP(nil, "unknown")
			}
			shadow.Flush(c, apiErr)
			data, err := os.ReadFile(logFile.Name())
			require.NoError(t, err)
			_, raw, found := strings.Cut(string(data), " | jackey_route_v22 ")
			if tc.want == "" {
				require.False(t, found)
				return
			}
			require.True(t, found)
			assert.Equal(t, tc.want, gjson.Get(raw, "outcome").String())
			assert.Equal(t, !tc.unconfirmedNext, gjson.Get(raw, "last").Bool())
		})
	}
}

type routeReplyWriter struct {
	*httptest.ResponseRecorder
	disconnect context.CancelFunc
	shortWrite bool
	flushErr   error
}

func (w *routeReplyWriter) Write(data []byte) (int, error) {
	if w.shortWrite {
		return w.ResponseRecorder.Write(data[:len(data)/2])
	}
	return w.ResponseRecorder.Write(data)
}

func (w *routeReplyWriter) Flush() {
	w.ResponseRecorder.Flush()
	if w.disconnect != nil {
		w.disconnect()
	}
}

func (w *routeReplyWriter) FlushError() error { return w.flushErr }

func TestRouteShadowNonStreamDelivery(t *testing.T) {
	old := constant.RouteV22Enabled
	constant.RouteV22Enabled = true
	t.Cleanup(func() { constant.RouteV22Enabled = old })
	for _, tc := range []struct {
		name, disconnect, want string
		close, short, refusal  bool
		flushErr               error
		bufferedEvent          string
	}{
		{name: "normal close before settlement", close: true, disconnect: "flush", want: "success"},
		{name: "proxy disconnect after observation", disconnect: "observed", want: "success"},
		{name: "already gone before write", close: true, disconnect: "before", want: "excluded"},
		{name: "short write without cancellation", short: true, want: "excluded"},
		{name: "flush fails after buffered write", flushErr: io.ErrClosedPipe, want: "excluded"},
		{name: "completed refusal is still excluded", disconnect: "flush", refusal: true, want: "excluded"},
		{name: "buffered SSE completed before close", bufferedEvent: "completed", close: true, disconnect: "flush", want: "success"},
		{name: "buffered SSE cancelled before write", bufferedEvent: "completed", disconnect: "before", want: "excluded"},
		{name: "buffered SSE failed", bufferedEvent: "failed", want: "failed"},
		{name: "buffered SSE rate limited", bufferedEvent: "limited", want: "limited"},
		{name: "buffered SSE refusal", bufferedEvent: "refusal", disconnect: "flush", want: "excluded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logFile := captureShadowEvents(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			writer := &routeReplyWriter{ResponseRecorder: httptest.NewRecorder(), shortWrite: tc.short, flushErr: tc.flushErr}
			if tc.disconnect == "flush" {
				writer.disconnect = cancel
			}
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			c.Request.Close = tc.close
			c.Set(common.RequestIdKey, "test-short-reply")
			info := &relaycommon.RelayInfo{
				RequestId: c.GetString(common.RequestIdKey), StartTime: time.Now(), OriginModelName: "gpt-6.2-astra",
				ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 7},
			}
			shadow := service.NewRouteShadow(c, info)
			require.NotNil(t, shadow)
			state := service.RequestPolicy(c)
			state.BeginAttempt(&model.Channel{Id: 7, Type: constant.ChannelTypeAzure}, "SKU-5648")
			reply := &http.Response{StatusCode: http.StatusOK}
			state.RecordUpstreamHTTP(reply, "sent")
			if tc.disconnect == "before" {
				cancel()
			}
			var apiErr *types.NewAPIError
			if tc.bufferedEvent != "" {
				info.RelayFormat = types.RelayFormatOpenAI
				event := `data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":20,"output_tokens":5,"total_tokens":25}}}`
				switch tc.bufferedEvent {
				case "failed", "limited":
					code := "server_error"
					if tc.bufferedEvent == "limited" {
						code = "rate_limit_exceeded"
					}
					event = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"` + code + `","type":"server_error"}}}`
				case "refusal":
					event = `data: {"type":"response.refusal.done"}` + "\n\n" + event
				}
				reply.Header = http.Header{"Content-Type": {"text/event-stream"}}
				reply.Body = io.NopCloser(strings.NewReader(event + "\n\n"))
				var usage *kitdto.Usage
				usage, apiErr = openai.OaiResponsesToChatBufferedStreamHandler(c, info, reply)
				if tc.bufferedEvent == "failed" || tc.bufferedEvent == "limited" {
					require.NotNil(t, apiErr)
					require.False(t, c.Writer.Written())
				} else {
					require.Nil(t, apiErr)
					require.NotNil(t, usage)
					require.Equal(t, 25, usage.TotalTokens)
					require.True(t, gjson.ValidBytes(writer.Body.Bytes()))
				}
			} else {
				body := []byte(`{"usage":{"prompt_tokens":20,"completion_tokens":5}}`)
				info.UsageEvidence.ObserveChat(body)
				info.UsageEvidence.Refusal = tc.refusal
				service.IOCopyBytesGracefully(c, reply, body)
			}
			shadow.Observe(c, info, apiErr, false)
			if tc.disconnect == "observed" {
				cancel()
			}
			shadow.Flush(c, apiErr)
			data, err := os.ReadFile(logFile.Name())
			require.NoError(t, err)
			_, raw, found := strings.Cut(string(data), " | jackey_route_v22 ")
			require.True(t, found)
			assert.Equal(t, tc.want, gjson.Get(raw, "outcome").String())
		})
	}
}

func TestRouteShadowSimulationIsolation(t *testing.T) {
	const sim = "JKY-SIM-1214-A"
	const business = "SKU-5648"
	old, oldGroup := constant.RouteV22Enabled, constant.RouteV22SimulationGroup()
	t.Cleanup(func() {
		constant.RouteV22Enabled = old
		constant.SetRouteV22SimulationGroup(oldGroup)
	})
	for _, tc := range []struct {
		name, configured string
		production       bool
		wantGroups       []string
	}{
		{name: "disabled"},
		{name: "business name rejected", configured: business},
		{name: "list rejected", configured: sim + "," + business},
		{name: "trailing newline rejected", configured: sim + "\n"},
		{name: "lowercase rejected", configured: "JKY-SIM-1214-a"},
		{name: "test only", configured: sim, wantGroups: []string{sim}},
		{name: "business only", production: true, wantGroups: []string{business}},
		{name: "distinct groups on one channel", production: true, configured: sim, wantGroups: []string{business, sim}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			constant.RouteV22Enabled = tc.production
			constant.SetRouteV22SimulationGroup(tc.configured)
			logFile := captureShadowEvents(t)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Set(common.RequestIdKey, "test-group-isolation")
			info := &relaycommon.RelayInfo{
				RequestId: c.GetString(common.RequestIdKey), StartTime: time.Now(), OriginModelName: "gpt-6.2-astra",
				ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 7},
			}
			shadow := service.NewRouteShadow(c, info)
			if len(tc.wantGroups) == 0 {
				require.Nil(t, shadow)
				return
			}
			require.NotNil(t, shadow)
			state := service.RequestPolicy(c)
			body := []byte(`{"status":"failed","usage":{"input_tokens":20,"output_tokens":5}}`)
			var reply kitdto.OpenAIResponsesResponse
			require.NoError(t, common.Unmarshal(body, &reply))
			info.UsageEvidence.ObserveResponses(body, false, &reply)
			c.Data(200, "application/json", body)
			for _, group := range []string{"", "default", "JKY-SIM-1214-B", business, sim} {
				state.BeginAttempt(&model.Channel{Id: 7, Type: constant.ChannelTypeOpenAI}, group)
				state.RecordUpstreamHTTP(&http.Response{StatusCode: http.StatusOK}, "sent")
				shadow.Observe(c, info, nil, false)
			}
			shadow.Flush(c, nil)
			raw, err := os.ReadFile(logFile.Name())
			require.NoError(t, err)
			var groups []string
			for line := range strings.SplitSeq(string(raw), "\n") {
				if _, event, found := strings.Cut(line, " | jackey_route_v22 "); found {
					group := gjson.Get(event, "group").String()
					groups = append(groups, group)
					assert.Equal(t, "failed", gjson.Get(event, "outcome").String())
					assert.Equal(t, group == sim, gjson.Get(event, "last").Bool())
				}
			}
			assert.Equal(t, tc.wantGroups, groups)
		})
	}
}
