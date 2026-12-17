package openai

import (
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/assert"
)

func TestChatStandaloneFilterEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
		filtered    bool
	}{
		{"code", `{"error":{"code":"content_filter","message":"private"}}`, true},
		{"type", `{"choices":[],"error":{"code":400,"type":"content_filter"}}`, true},
		{"message only", `{"error":{"code":"server_error","message":"content_filter"}}`, false},
		{"nested metadata", `{"metadata":{"error":{"code":"content_filter"}}}`, false},
		{"ordinary delta", `{"choices":[{"delta":{"content":"content_filter"}}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus()}
			var names []string
			for _, frame := range []string{tc.frame, `{"error":{"code":"server_error"}}`} {
				chunk, err := observeStreamChoices(info, frame, nil, &names)
				if assert.NoError(t, err) {
					assert.Nil(t, chunk.Usage)
				}
			}
			assert.Equal(t, relaycommon.UsageEvidence{ContentFilter: tc.filtered}, info.UsageEvidence)
			assert.Empty(t, info.StreamStatus.ResponseOutcome())
			assert.False(t, info.PerformanceBusinessRejection)
			assert.Empty(t, names)
		})
	}
}
