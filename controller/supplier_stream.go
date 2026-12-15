package controller

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
)

// Only the recovery path uses this stricter contract. Preserve
// the historical single-probe behavior of the manual test endpoints.
type supplierStreamProofKey struct{}

var (
	errSupplierProbeLimited = errors.New("supplier probe rate limited")
	errSupplierProbeHard    = errors.New("supplier probe rejected credentials or deployment")
	errSupplierUnsupported  = errors.New("unsupported supplier stream probe")
)

func probeSupplierStream(ctx context.Context, ch *model.Channel) error {
	if ch.ChannelInfo.IsMultiKey || len(ch.GetKeys()) != 1 || !hasEnabledMultiKey(ch) || ch.PlatformBlocked {
		return errSupplierUnsupported
	}
	switch ch.Type {
	case constant.ChannelTypeOpenAI, constant.ChannelTypeAzure, constant.ChannelTypeNewAPI, constant.ChannelTypeSub2API, constant.ChannelTypeDeepSeek, constant.ChannelTypeAdvancedCustom:
	default:
		return errSupplierUnsupported
	}
	_, err := probeOwnedChannelEndpoints(context.WithValue(ctx, supplierStreamProofKey{}, true), ch, nil, nil, "", true)
	return err
}

type supplierErrorEnvelope struct {
	Code  string `json:"code"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
	Response *struct {
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	} `json:"response"`
}

func supplierProbeFailure(data []byte) string {
	var msg supplierErrorEnvelope
	if common.Unmarshal(data, &msg) != nil {
		return ""
	}
	code := msg.Code
	if msg.Error != nil {
		code = msg.Error.Code
	}
	if msg.Response != nil && msg.Response.Error != nil {
		code = msg.Response.Error.Code
	}
	switch strings.ToLower(code) {
	case "rate_limit_exceeded", "ratelimitreached", "too_many_requests", "429":
		return "HTTP 429"
	case "invalid_api_key", "authentication_error", "invalid_subscription_key", "invalidapikey":
		return "authorization failed"
	case "deploymentnotfound", "deployment_not_found":
		return "deployment missing"
	}
	return ""
}

func strictSupplierStream(data []byte, endpoint constant.EndpointType) string {
	badEvent := false
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if value, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			name := strings.TrimSpace(string(value))
			if name == "error" || name == "response.failed" || name == "response.incomplete" || strings.HasPrefix(name, "response.refusal.") {
				// Check the data as well so a failed SSE retains its error class.
				badEvent = true
			}
		}
		part, ok := bytes.CutPrefix(line, []byte("data:"))
		part = bytes.TrimSpace(part)
		if !ok || bytes.Equal(part, []byte("[DONE]")) {
			continue
		}
		if code := supplierProbeFailure(part); code != "" {
			return code
		}
		var ev struct {
			Type    string `json:"type"`
			Choices []struct {
				Delta struct {
					Refusal string `json:"refusal"`
				} `json:"delta"`
				Finish string `json:"finish_reason"`
			} `json:"choices"`
			Response *struct {
				Output []struct {
					Content []struct {
						Type string `json:"type"`
					} `json:"content"`
				} `json:"output"`
			} `json:"response"`
		}
		if common.Unmarshal(part, &ev) != nil || ev.Type == "error" || ev.Type == "response.failed" || ev.Type == "response.incomplete" || strings.HasPrefix(ev.Type, "response.refusal.") {
			return "invalid stream"
		}
		if endpoint == constant.EndpointTypeOpenAI && len(ev.Choices) > 1 {
			return "invalid stream"
		}
		for _, choice := range ev.Choices {
			if choice.Delta.Refusal != "" || (choice.Finish != "" && choice.Finish != "stop") {
				return "invalid stream"
			}
		}
		if ev.Response != nil {
			for _, out := range ev.Response.Output {
				for _, p := range out.Content {
					if p.Type == "refusal" {
						return "invalid stream"
					}
				}
			}
		}
	}
	if badEvent {
		return "invalid stream"
	}
	return ""
}
