package operation_setting

import (
	"sync/atomic"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
)

const GPTTokenEstimationKey = "GPTTokenEstimationMode"

type TokenEstimationMode string

const (
	EstimateExact TokenEstimationMode = "exact"
	EstimateFast  TokenEstimationMode = "fast"
	EstimateOff   TokenEstimationMode = "off"
)

// An unset override preserves the deployment's original CountToken setting.
var gptTokenEstimation atomic.Pointer[TokenEstimationMode]

func DefaultTokenEstimationMode() TokenEstimationMode {
	if !constant.CountToken {
		return EstimateOff
	}
	return EstimateExact
}

func GPTTokenEstimationMode() TokenEstimationMode {
	if mode := gptTokenEstimation.Load(); mode != nil {
		return *mode
	}
	return DefaultTokenEstimationMode()
}

func ValidateGPTTokenEstimation(value string) error {
	switch TokenEstimationMode(value) {
	case EstimateExact, EstimateFast, EstimateOff:
		return nil
	default:
		return common.NewMessage("Invalid parameters")
	}
}

// ApplyGPTTokenEstimation also validates DB reloads before publishing the value.
func ApplyGPTTokenEstimation(value string) error {
	if err := ValidateGPTTokenEstimation(value); err != nil {
		return err
	}
	mode := TokenEstimationMode(value)
	gptTokenEstimation.Store(&mode)
	return nil
}
