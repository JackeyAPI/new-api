package controller

import (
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
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString("429"))
	for _, tc := range []struct {
		name, mode, body                      string
		budget, failures, wantCalls           int
		disabled, wantFallback                bool
		retryAfter                            string
		changeBeforeRetry                     map[string]any
		quotaCode, quotaType, secondLong      bool
		sameHost, sameKey, otherGroup, cached bool
	}{
		{name: "strict Responses recovers", mode: "strict", body: responses, budget: 1, failures: 1, wantCalls: 2},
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
				if !tc.disabled {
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
					{name: "affinity hit", mode: "prefer", binding: 27, retries: 2, want: []int{27, 24, 27}},
					{name: "no retry budget", mode: "prefer", binding: 27, want: []int{27}},
					{name: "one retry", mode: "prefer", binding: 27, retries: 1, want: []int{27, 24}},
					{name: "strict session", mode: "strict", binding: 27, retries: 2, want: []int{27}},
					{name: "auto group", mode: "prefer", binding: 27, retries: 1, autoGroups: []string{"default", "vip"}, want: []int{27, 24}},
					{name: "cross group", mode: "prefer", binding: 27, retries: 1, autoGroups: []string{"default", "vip"}, crossGroup: true, want: []int{27, 24, 34, 37}},
					{name: "skip empty group", mode: "prefer", binding: 27, retries: 1, autoGroups: []string{"empty", "default"}, want: []int{27, 24, 27}},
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
						channel, _, selectionErr := service.SelectChannelForRequest(ctx, modelName, &service.RetryParam{Ctx: ctx, TokenGroup: group, ModelName: modelName})
						require.Nil(t, selectionErr)
						require.NotNil(t, channel)
						retry := &service.RetryParam{Ctx: ctx, TokenGroup: group, ModelName: modelName}
						upstreamErr := types.NewOpenAIError(errors.New("upstream failure"), types.ErrorCodeBadResponseStatusCode, http.StatusInternalServerError)
						var attempts []int
						for ; retry.GetRetry() <= common.RetryTimes; retry.IncreaseRetry() {
							if len(attempts) > 0 {
								var err error
								channel, _, err = service.CacheGetRandomSatisfiedChannel(retry)
								require.NoError(t, err)
								if channel == nil {
									break
								}
							}
							service.AppendUsedChannel(ctx, channel.Id)
							attempts = append(attempts, channel.Id)
							require.LessOrEqual(t, len(attempts), len(tc.want), "retry budget must not increase")
							if service.DecideRelayRetry(ctx, upstreamErr, common.RetryTimes-retry.GetRetry()).Action != "retry" {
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
