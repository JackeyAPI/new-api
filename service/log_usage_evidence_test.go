package service

import (
	"testing"

	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/require"
)

func TestUsageOnErrorFrameIsScopedAndSeparateFromBilling(t *testing.T) {
	for _, kind := range []int{model.LogTypeConsume, model.LogTypeError} {
		for _, tc := range []struct {
			errorFrame, hasUsage bool
			input, output        int
			want                 bool
		}{
			{true, true, 40, 2, true},
			{true, true, 0, 0, true},
			{true, true, -1, -1, false},
			{true, false, 0, 0, false},
			{false, true, 40, 2, false},
		} {
			other := model.NewLogOther()
			ev := relaycommon.UsageEvidence{Observed: true, ErrorFrame: tc.errorFrame, HasUsage: tc.hasUsage, Input: tc.input, Output: tc.output, Cached: -1, Write: -1}
			appendUsageEvidence(other, &ev, kind)
			fields := other.Snapshot()
			require.NotContains(t, fields, "usage_on_error_frame")
			admin, ok := fields["admin_info"].(map[string]any)
			require.True(t, ok)
			if tc.want {
				require.Equal(t, true, admin["usage_on_error_frame"])
				counters := admin["upstream_usage"].(map[string]any)
				require.EqualValues(t, tc.input, counters["input_tokens"])
				require.EqualValues(t, tc.output, counters["output_tokens"])
			} else {
				require.NotContains(t, admin, "usage_on_error_frame")
			}
		}
	}
}
