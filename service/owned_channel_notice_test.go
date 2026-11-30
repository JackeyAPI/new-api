package service

import (
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestOwnedRateAlertsRequireAMaterialIncrease(t *testing.T) {
	for _, test := range []struct {
		counts model.OwnedWindowCounts
		want   bool
	}{
		{model.OwnedWindowCounts{BeforeOK: 100, AfterError: 3}, false},
		{model.OwnedWindowCounts{BeforeOK: 90, BeforeError: 10, AfterOK: 87, AfterError: 13}, false},
		{model.OwnedWindowCounts{BeforeOK: 90, BeforeError: 10, AfterOK: 75, AfterError: 25}, true},
		{model.OwnedWindowCounts{AfterOK: 15, AfterError: 5}, true},
		{model.OwnedWindowCounts{AfterOK: 18, AfterError: 2}, false},
	} {
		require.Equal(t, test.want, ownedErrorsIncreased(test.counts))
	}
}
