package controller

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
)

var (
	errSupplierProbeLimited = errors.New("supplier probe rate limited")
	errSupplierProbeHard    = errors.New("supplier probe rejected credentials or deployment")
	errSupplierUnsupported  = errors.New("unsupported supplier stream probe")
)

// Report fixed diagnostic codes only. A hostname still needs full DNS and
// public-address validation when the actual recovery probe dials it.
func supplierStreamProbeIssue(ch *model.Channel) string {
	keys := ch.GetKeys()
	status := ch.ChannelInfo.MultiKeyStatusList[0]
	if ch.ChannelInfo.IsMultiKey || len(keys) != 1 || strings.TrimSpace(keys[0]) == "" ||
		status != 0 && status != common.ChannelStatusEnabled || ch.PlatformBlocked {
		return "credential"
	}
	switch ch.Type {
	case constant.ChannelTypeOpenAI, constant.ChannelTypeAzure, constant.ChannelTypeNewAPI, constant.ChannelTypeSub2API, constant.ChannelTypeDeepSeek, constant.ChannelTypeAdvancedCustom:
	default:
		return "channel_type"
	}
	host, _, err := net.SplitHostPort(channelOrigin(ch.GetBaseURL()))
	if err != nil || !probeHostAllowed(host) {
		return "endpoint"
	}
	settings, other, issue := ownedProbeSettings(ch)
	if issue != "" {
		return issue
	}
	if proxy, err := common.ParseProxyURLStrict(settings.Proxy); err != nil || proxy != nil && !probeHostAllowed(proxy.Hostname()) {
		return "proxy"
	}
	if validateOwnedCloudChannel(ch, keys, false) != nil {
		return "cloud"
	}
	var mapping map[string]string
	if raw := ch.GetModelMapping(); raw != "" && common.UnmarshalJsonStr(raw, &mapping) != nil {
		return "model_mapping"
	}
	models := ch.GetModels()
	if len(models) == 0 {
		return "model_mapping"
	}
	if ch.Type == constant.ChannelTypeAdvancedCustom && validateOwnedAdvancedCustom(other.AdvancedCustom) != nil {
		return "stream_route"
	}
	for _, name := range models {
		target, _, err := helper.ResolveChannelModel(mapping, name)
		if err != nil || ch.Type == constant.ChannelTypeAzure && !ownedAzureModel.MatchString(target) {
			return "model_mapping"
		}
		if ch.Type == constant.ChannelTypeAdvancedCustom {
			matched := false
			for _, endpoint := range ownedAdvancedEndpoints {
				if _, ok := other.AdvancedCustom.MatchPathForModel(endpoint.path, name); !ok {
					continue
				}
				// A recovery batch must pass on every configured endpoint.
				if endpoint.kind != constant.EndpointTypeOpenAI && endpoint.kind != constant.EndpointTypeOpenAIResponse {
					return "stream_route"
				}
				matched = true
			}
			if !matched {
				return "stream_route"
			}
		}
	}
	return ""
}

func probeHostAllowed(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip := net.ParseIP(host); ip != nil {
		return service.IsOwnedPublicIP(ip)
	}
	return host != "" && host != "localhost" && !strings.HasSuffix(host, ".localhost") && !strings.Contains(host, "%")
}

func probeSupplierStream(ctx context.Context, ch *model.Channel) error {
	if supplierStreamProbeIssue(ch) != "" {
		return errSupplierUnsupported
	}
	_, err := probeOwnedChannelEndpoints(ctx, ch, nil, nil, "", true, ownedProbeRecovery)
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
