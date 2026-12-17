package service

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	hostdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	hosttypes "github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func runProtocolAccountingCases(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{
		{"realtime", 42}, {"fixed-ws", 5000}, {"fixed-audio", 5000}, {"fixed-audio-empty", 5000}, {"openrouter", 820}, {"tiered-ws", 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const startingQuota = 100000
			db, logDB := model.DB, model.LOG_DB
			u := model.User{Username: "r16-" + tc.name, Quota: startingQuota, Status: common.UserStatusEnabled}
			require.NoError(t, db.Create(&u).Error)
			tk := model.Token{UserId: u.Id, Key: "r16-k-" + tc.name, Status: common.TokenStatusEnabled, RemainQuota: startingQuota}
			ch := model.Channel{Name: "r16-" + tc.name, Key: "unused", Status: common.ChannelStatusEnabled}
			require.NoError(t, db.Create(&tk).Error)
			require.NoError(t, db.Create(&ch).Error)
			t.Cleanup(func() {
				require.NoError(t, logDB.Where("user_id = ?", u.Id).Delete(&model.Log{}).Error)
				for _, row := range []any{&tk, &u, &ch} {
					require.NoError(t, db.Unscoped().Delete(row).Error)
				}
			})
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("GET", "/v1/realtime", nil)
			info := &relaycommon.RelayInfo{UserId: u.Id, TokenId: tk.Id, TokenKey: tk.Key, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: ch.Id, UpstreamModelName: "mapped"}, OriginModelName: "public", BillingModelName: "public-price", UsingGroup: "default", UserSetting: dto.UserSetting{BillingPreference: "wallet_only"}, ForcePreConsume: true, StartTime: time.Now(), PriceData: hosttypes.PriceData{ModelRatio: 2, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}}}
			if tc.name == "fixed-ws" || tc.name == "fixed-audio" || tc.name == "fixed-audio-empty" {
				info.PriceData.UsePrice, info.PriceData.ModelPrice = true, 0.01
			}
			reservation := 1
			if info.PriceData.UsePrice {
				reservation = tc.want
			}
			require.Nil(t, PreConsumeBilling(ctx, reservation, info))
			switch tc.name {
			case "fixed-audio", "fixed-audio-empty":
				n := 1
				if tc.name == "fixed-audio-empty" {
					n = 0
				}
				PostAudioConsumeQuota(ctx, info, &dto.Usage{PromptTokens: n, TotalTokens: n}, nil)
			case "openrouter":
				info.ChannelType = constant.ChannelTypeOpenRouter
				info.RelayFormat = types.RelayFormatClaude
				const expr = `len <= 1000 ? tier("short", p*2 + cr*1 + cc*4 + cc1h*6) : tier("long",p*100)`
				info.TieredBillingSnapshot = &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: expr, ExprHash: billingexpr.ExprHashString(expr), QuotaPerUnit: common.QuotaPerUnit, GroupRatio: 1}
				usage := &dto.Usage{PromptTokens: 1000, TotalTokens: 1000, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 600, CachedCreationTokens: 100}, ClaudeCacheCreation5mTokens: 80, ClaudeCacheCreation1hTokens: 20}
				PostTextConsumeQuota(ctx, info, usage, nil)
				require.Equal(t, 1000, usage.PromptTokens)
			default:
				if tc.name == "tiered-ws" {
					const expr = `tier("t", p*4 + ai*10)`
					info.TieredBillingSnapshot = &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: expr, ExprHash: billingexpr.ExprHashString(expr), QuotaPerUnit: common.QuotaPerUnit, GroupRatio: 1}
				}
				usage := &dto.RealtimeUsage{}
				for _, count := range []int{10, 21} {
					usage.TotalTokens, usage.InputTokens = count, count
					usage.InputTokenDetails.TextTokens = count
					if tc.name == "tiered-ws" {
						usage.InputTokenDetails.AudioTokens = 6
						usage.InputTokenDetails.TextTokens -= 6
					}
					_, err := PreWssConsumeQuota(ctx, info, usage)
					require.NoError(t, err)
				}
				require.Equal(t, tc.want, info.Billing.GetPreConsumedQuota())
				PostWssConsumeQuota(ctx, info, info.UpstreamModelName, usage, nil)
			}
			require.NoError(t, info.Billing.Settle(tc.want))
			var log model.Log
			require.NoError(t, logDB.Where("user_id = ?", u.Id).Take(&log).Error)
			require.Equal(t, tc.want, log.Quota)
			require.Equal(t, info.GetBillingModelName(), log.ModelName)
			require.NoError(t, db.First(&u, u.Id).Error)
			require.NoError(t, db.First(&tk, tk.Id).Error)
			require.NoError(t, db.First(&ch, ch.Id).Error)
			require.Equal(t, tc.want, u.UsedQuota)
			require.Equal(t, int64(tc.want), ch.UsedQuota)
			require.Equal(t, tc.want, tk.UsedQuota)
			require.Equal(t, startingQuota-tc.want, u.Quota)
			require.Equal(t, startingQuota-tc.want, tk.RemainQuota)
		})
	}
}

func TestAutoPinnedChannelUsesMatchingGroup(t *testing.T) {
	old := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() { require.NoError(t, model.ReloadChannelCache()); common.MemoryCacheEnabled = old })
	truncate(t)
	require.NoError(t, model.DB.Create(&model.Channel{Id: 12, Group: "default", Models: "pinned", Name: "pin", Key: "sk-p", Status: common.ChannelStatusEnabled}).Error)
	require.NoError(t, model.ReloadChannelCache())
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
	common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, []string{"default"})
	GetChannelConstraints(ctx).AddPin(hostdto.ChannelPin{ChannelId: 12, Source: hostdto.PinSourceToken})
	retry := &RetryParam{Ctx: ctx, TokenGroup: "auto"}
	_, group, err := SelectChannelForRequest(ctx, "pinned", retry)
	require.Nil(t, err)
	require.Equal(t, "default", group)
	require.Equal(t, "default", common.GetContextKeyString(ctx, constant.ContextKeyAutoGroup))
	_, _, err = SelectChannelForRequest(ctx, "missing", retry)
	require.NotNil(t, err)
}

func TestLegacySelectedGroupChecksFundingBeforePaidRetry(t *testing.T) {
	for _, tc := range []struct {
		name                string
		wallet, token, held int
		fail                bool
	}{
		{"free to paid insufficient wallet", 0, 100, 0, true},
		{"free to paid insufficient token", 100, 0, 0, true},
		{"more expensive insufficient wallet", 30, 100, 10, true},
		{"more expensive insufficient token", 100, 30, 10, true},
		{"paid is affordable", 100, 100, 10, false},
		{"free to paid is affordable", 100, 100, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			truncate(t)
			seedUser(t, 14, tc.wallet)
			seedToken(t, 10, 14, "r16-token", tc.token)
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			info := &relaycommon.RelayInfo{
				UserId: 14, TokenId: 10, TokenKey: "r16-token", ForcePreConsume: true,
				LegacyQuotaBeforeGroup: 20, LegacyReservedGroupRatio: float64(tc.held) / 20,
				PriceData:   hosttypes.PriceData{FreeModel: tc.held == 0, ModelRatio: 1, QuotaToPreConsume: tc.held, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 2}},
				UserSetting: dto.UserSetting{BillingPreference: "wallet_only"},
			}
			if tc.held > 0 {
				require.Nil(t, PreConsumeBilling(ctx, tc.held, info))
			}
			err := PrepareTieredBillingForSelectedGroup(ctx, info)
			if tc.fail {
				require.NotNil(t, err)
				require.Equal(t, tc.held, info.FinalPreConsumedQuota)
			} else {
				require.Nil(t, err)
				require.False(t, info.PriceData.FreeModel)
				require.Equal(t, 40, info.Billing.GetPreConsumedQuota())
				require.Nil(t, PrepareTieredBillingForSelectedGroup(ctx, info))
			}
			want := info.FinalPreConsumedQuota
			require.Equal(t, tc.wallet-want, getUserQuota(t, 14))
			var token model.Token
			require.NoError(t, model.DB.First(&token, 10).Error)
			require.Equal(t, tc.token-want, token.RemainQuota)
			if info.Billing != nil {
				info.Billing.Refund(ctx)
				WaitForBillingRefunds()
			}
			require.Equal(t, tc.wallet, getUserQuota(t, 14))
		})
	}
}

func TestRealtimeSubscriptionOnlyReservesAndSettlesOnce(t *testing.T) {
	truncate(t)
	db := model.DB
	require.NoError(t, db.AutoMigrate(&model.SubscriptionPlan{}, &model.SubscriptionPreConsumeRecord{}))
	seedUser(t, 15, 0)
	seedToken(t, 12, 15, "r16-sub-token", 75)
	seedChannel(t, 13)
	plan := &model.SubscriptionPlan{Title: "realtime", Enabled: true}
	require.NoError(t, db.Create(plan).Error)
	t.Cleanup(func() {
		db.Delete(plan)
		db.Where("user_id = ?", 15).Delete(&model.SubscriptionPreConsumeRecord{})
	})
	sub := &model.UserSubscription{UserId: 15, PlanId: plan.Id, Status: "active", AmountTotal: 60, StartTime: time.Now().Unix(), EndTime: time.Now().Add(time.Hour).Unix()}
	require.NoError(t, db.Create(sub).Error)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("GET", "/v1/realtime", nil)
	info := &relaycommon.RelayInfo{
		UserId: 15, TokenId: 12, TokenKey: "r16-sub-token", RequestId: "r16-sub", UsingGroup: "default", OriginModelName: "demo",
		ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 13}, StartTime: time.Now(), LegacyQuotaBeforeGroup: 5,
		PriceData:   hosttypes.PriceData{FreeModel: true, ModelRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
		UserSetting: dto.UserSetting{BillingPreference: "subscription_only"},
	}
	require.Nil(t, PrepareTieredBillingForSelectedGroup(ctx, info))
	require.Equal(t, 5, info.FinalPreConsumedQuota)
	u := &dto.RealtimeUsage{}
	for _, count := range []int{10, 20, 40} {
		u.TotalTokens, u.InputTokens, u.InputTokenDetails.TextTokens = count, count, count
		_, err := PreWssConsumeQuota(ctx, info, u)
		require.NoError(t, err)
		require.Equal(t, count, info.FinalPreConsumedQuota)
	}
	tooMuch := &dto.RealtimeUsage{TotalTokens: 61, InputTokens: 61, InputTokenDetails: dto.InputTokenDetails{TextTokens: 61}}
	_, err := PreWssConsumeQuota(ctx, info, tooMuch)
	require.Error(t, err)
	require.Equal(t, 40, info.FinalPreConsumedQuota)
	PostWssConsumeQuota(ctx, info, info.OriginModelName, u, nil)
	require.NoError(t, db.First(sub, sub.Id).Error)
	require.Equal(t, int64(40), sub.AmountUsed)
	require.Zero(t, getUserQuota(t, 15))
	var token model.Token
	require.NoError(t, db.First(&token, 12).Error)
	require.Equal(t, 35, token.RemainQuota)
}

func TestLegacySelectedGroupCannotBypassTokenViaTrust(t *testing.T) {
	truncate(t)
	seedUser(t, 15, 10000000)
	seedToken(t, 16, 15, "r16-trust", 6000000)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	ctx.Set("token_quota", 6000000)
	info := &relaycommon.RelayInfo{
		UserId: 15, TokenId: 16, TokenKey: "r16-trust", LegacyQuotaBeforeGroup: 4000000,
		PriceData:   hosttypes.PriceData{FreeModel: true, ModelRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 2}},
		UserSetting: dto.UserSetting{BillingPreference: "wallet_only"},
	}
	require.NotNil(t, PrepareTieredBillingForSelectedGroup(ctx, info))
	require.Equal(t, 10000000, getUserQuota(t, 15))
	require.Nil(t, info.Billing)
	require.False(t, info.ForcePreConsume)
}
