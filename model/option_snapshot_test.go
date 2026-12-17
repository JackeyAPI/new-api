package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/billing_setting"

	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOptionSnapshotConcurrentReaders(t *testing.T) {
	const rules = "channel_affinity_setting.rules"
	const tokens = "claude.default_max_tokens"
	orig := config.GlobalConfig.ExportAllConfigs()
	t.Cleanup(func() {
		handleConfigUpdate(rules, orig[rules])
		handleConfigUpdate(tokens, orig[tokens])
	})
	require.True(t, handleConfigUpdate(rules, `[{"name":"old","model_regex":["a"]}]`))
	require.True(t, handleConfigUpdate(tokens, `{"m":50}`))
	oldA := operation_setting.GetChannelAffinitySetting()
	oldC := model_setting.GetClaudeSettings()
	require.Equal(t, 8192, oldC.GetDefaultMaxTokens("other"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20 {
			handleConfigUpdate(rules, `[{"name":"new","model_regex":["b"]}]`)
			handleConfigUpdate(tokens, `{"m":51,"default":9000}`)
		}
	}()
	for range 100 {
		_ = operation_setting.GetChannelAffinitySetting().Rules[0].Name
		_ = model_setting.GetClaudeSettings().GetDefaultMaxTokens("m")
	}
	<-done
	assert.Equal(t, "old", oldA.Rules[0].Name)
	assert.Equal(t, []string{"a"}, oldA.Rules[0].ModelRegex)
	assert.Equal(t, 50, oldC.GetDefaultMaxTokens("m"))
	assert.Equal(t, "new", operation_setting.GetChannelAffinitySetting().Rules[0].Name)
	assert.Equal(t, 51, model_setting.GetClaudeSettings().GetDefaultMaxTokens("m"))
}

func TestOptionSnapshotAsyncReloadAndNestedFields(t *testing.T) {
	const policy = "global.chat_completions_to_responses_policy"
	const monitor = "monitor_setting.channel_test_concurrency"
	const pricing = "billing_setting.billing_mode"
	const tokens = "claude.default_max_tokens"
	saved := config.GlobalConfig.ExportAllConfigs()
	originalOptions := common.OptionMap
	common.OptionMap = map[string]string{}
	t.Cleanup(func() {
		common.OptionMap = originalOptions
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
			policy: saved[policy], monitor: saved[monitor], pricing: saved[pricing], tokens: saved[tokens],
		}))
	})
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		policy: `{"enabled":true,"all_channels":false,"channel_ids":[41]}`, tokens: "null",
	}))
	assert.Equal(t, 8192, model_setting.GetClaudeSettings().GetDefaultMaxTokens("fallback"))
	before := model_setting.GetGlobalSettings()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 25 {
			assert.NoError(t, updateOptionMap(policy, `{"channel_ids":[42]}`))
			assert.NoError(t, updateOptionMap(monitor, "2"))
			assert.NoError(t, updateOptionMap(pricing, `{"hot":"ratio"}`))
		}
	}()
	for range 100 {
		_ = model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy.IsChannelEnabled(42, 1)
		_ = operation_setting.GetMonitorSetting().ChannelTestConcurrency
		_ = billing_setting.GetBillingMode("hot")
	}
	<-done
	assert.True(t, before.ChatCompletionsToResponsesPolicy.IsChannelEnabled(41, 1))
	after := model_setting.GetGlobalSettings()
	assert.False(t, after.ChatCompletionsToResponsesPolicy.IsChannelEnabled(41, 1))
	assert.True(t, after.ChatCompletionsToResponsesPolicy.IsChannelEnabled(42, 1))
	assert.Equal(t, "2", config.GlobalConfig.ExportAllConfigs()[monitor])
	require.NoError(t, updateOptionMap(policy, `{"channel_ids":[43,"bad"]}`))
	assert.Equal(t, []int{42}, model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy.ChannelIDs)
}
