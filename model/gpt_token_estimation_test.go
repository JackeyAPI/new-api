package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/require"
)

func TestGPTTokenEstimationOption(t *testing.T) {
	const key = operation_setting.GPTTokenEstimationKey
	originalMap, originalMode := common.OptionMap, operation_setting.GPTTokenEstimationMode()
	common.OptionMap = map[string]string{}
	t.Cleanup(func() {
		common.OptionMap = originalMap
		require.NoError(t, operation_setting.ApplyGPTTokenEstimation(string(originalMode)))
	})

	for _, value := range []string{"exact", "off", "fast"} {
		require.NoError(t, validateOptionValue(key, value))
		require.NoError(t, updateOptionMap(key, value))
		require.Equal(t, value, common.OptionMap[key])
		require.Equal(t, value, string(operation_setting.GPTTokenEstimationMode()))
	}
	for _, value := range []string{"", "false", "FAST", "off ", "unknown"} {
		require.Error(t, validateOptionValue(key, value))
		require.Error(t, updateOptionMap(key, value))
		require.Equal(t, "fast", common.OptionMap[key])
		require.Equal(t, operation_setting.EstimateFast, operation_setting.GPTTokenEstimationMode())
	}
}
