package controller

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"golang.org/x/sync/errgroup"
)

// OwnedProbeTransportKey lets integration tests exercise actual protocol requests
// without sending their test credentials over the network. Production binaries
// always use the origin-bound public HTTPS transport.
type OwnedProbeTransportKey struct{}

const maxOwnedProbeChecks = 256

var ownedProbeBatches = make(chan struct{}, 4)

func TestOwnedChannelConnectivity(c *gin.Context) {
	id, ok := ownedChannelID(c)
	if !ok {
		return
	}
	var channel model.Channel
	if err := model.DB.WithContext(c.Request.Context()).Where("id = ? AND owner_user_id = ?", id, c.GetInt("id")).Take(&channel).Error; err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if !middleware.AllowOwnedChannelProbe(c) {
		return
	}
	if err := verifyOwnedChannel(c.Request.Context(), &channel, nil); err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}

// Compare the persistent configuration and credentials under the row lock, ignoring
// unrelated traffic, telemetry and the moving round-robin cursor.
func ownedVerificationMatches(a, b *model.Channel) bool {
	snapshot := func(c *model.Channel) model.Channel {
		ch := *c
		ch.UsedQuota, ch.Balance, ch.BalanceUpdatedTime, ch.ResponseTime, ch.TestTime = 0, 0, 0, 0, 0
		ch.ChannelInfo.MultiKeyPollingIndex = 0
		ch.Keys, ch.BalanceDetail = nil, nil
		return ch
	}
	return reflect.DeepEqual(snapshot(a), snapshot(b))
}

func verifyOwnedChannel(ctx context.Context, ch *model.Channel, keys []string) error {
	if ch.OwnerUserID == 0 || !ch.SupportsOwnedChannelAPIKeys() {
		return common.NewMessage("This channel type does not support self-service key management")
	}
	var savedPositions []int
	if keys == nil {
		keys = []string{}
		for index, key := range ch.GetKeys() {
			status := ch.ChannelInfo.MultiKeyStatusList[index]
			if status == 0 || status == common.ChannelStatusEnabled {
				keys = append(keys, key)
				savedPositions = append(savedPositions, index+1)
			}
		}
	}
	models := ch.GetModels()
	if len(keys) == 0 || len(models) == 0 {
		return common.NewMessage("Add a model and an enabled key before testing connectivity")
	}
	if len(keys) > maxOwnedProbeChecks/len(models) {
		return common.NewMessage("A connectivity test supports up to 256 key and model combinations")
	}
	select {
	case ownedProbeBatches <- struct{}{}:
		defer func() { <-ownedProbeBatches }()
	default:
		return common.NewMessage("Connectivity tests are busy; try again shortly")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	baseURL := ch.GetBaseURL()
	if service.ValidateOwnedChannelBaseURL(ctx, baseURL) != nil {
		return common.NewMessage("Invalid base URL")
	}
	settings := dto.ChannelSettings{OwnedBaseURL: &baseURL}
	if ch.Setting != nil && *ch.Setting != "" && common.UnmarshalJsonStr(*ch.Setting, &settings) != nil {
		return common.NewMessage("Invalid parameters")
	}
	// An override or plugin can replace the candidate credential, model, request
	// or token budget. A fixed smoke request cannot attest to that configuration.
	if nonemptyOverride(ch.HeaderOverride) || nonemptyOverride(ch.ParamOverride) || len(settings.RequestPlugins) != 0 || len(settings.TaskPluginBindings()) != 0 || settings.SystemPrompt != "" || settings.ForceFormat {
		return common.NewMessage("Connectivity testing requires a channel without custom headers, parameter overrides, prompts, or request plugins")
	}
	var other dto.ChannelOtherSettings
	if ch.OtherSettings != "" && common.UnmarshalJsonStr(ch.OtherSettings, &other) != nil {
		return common.NewMessage("Invalid parameters")
	}
	client, err := service.GetHttpClientWithProxySettings(settings.Proxy, settings)
	if err != nil {
		return common.NewMessage("Invalid parameters")
	}
	if testing.Testing() {
		if rt, ok := ctx.Value(OwnedProbeTransportKey{}).(http.RoundTripper); ok {
			copy := *client
			copy.Transport = rt
			client = &copy
		}
	}
	if err := middleware.ReserveOwnedProbeRequests(ctx, ch.OwnerUserID, len(keys)*len(models)); err != nil {
		return err
	}
	checks, checkCtx := errgroup.WithContext(ctx)
	checks.SetLimit(4)
	for i, key := range keys {
		position := i + 1
		if savedPositions != nil {
			position = savedPositions[i]
		}
		for _, name := range models {
			if checkCtx.Err() != nil {
				break
			}
			checks.Go(func() error {
				requestCtx, cancel := context.WithTimeout(checkCtx, 10*time.Second)
				defer cancel()
				reason := probeOwnedModel(requestCtx, client, ch, settings, other, name, key)
				if reason == "" {
					return nil
				}
				return common.NewMessage("Connectivity test failed for model {{model}}, key {{index}} ({{reason}})", map[string]any{"model": name, "index": position, "reason": reason})
			})
		}
	}
	if err := checks.Wait(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return common.NewMessage("Connectivity test timed out")
	}
	return nil
}

// The probe accepts no customer request payload or headers. It uses the production
// adaptor's destination and credential convention, and never enters the billable relay.
func probeOwnedModel(ctx context.Context, client *http.Client, ch *model.Channel, settings dto.ChannelSettings, other dto.ChannelOtherSettings, name, key string) string {
	apiType, _ := common.ChannelType2APIType(ch.Type)
	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{ChannelType: ch.Type, ChannelId: ch.Id, ChannelBaseUrl: ch.GetBaseURL(),
			ApiType: apiType, ApiKey: key, UpstreamModelName: name, ChannelSetting: settings, ChannelOtherSettings: other},
		OriginModelName: name, IsChannelTest: true,
	}
	if ch.OpenAIOrganization != nil {
		info.Organization = *ch.OpenAIOrganization
	}
	c := &gin.Context{}
	c.Set("model_mapping", ch.GetModelMapping())
	if helper.ModelMappedHelper(c, info, nil) != nil || helper.ApplyReasoningModelSuffix(c, info) != nil {
		return "model mapping"
	}
	target := info.UpstreamModelName
	endpoint := common.GetEndpointTypesByChannelType(ch.Type, target)[0]
	lower := strings.ToLower(target)
	if strings.Contains(lower, "embed") || strings.HasPrefix(lower, "bge-") || strings.HasPrefix(lower, "m3e") {
		endpoint = constant.EndpointTypeEmbeddings
	}
	if (strings.Contains(lower, "codex") || common.IsOpenAIResponseOnlyModel(target)) && endpoint == constant.EndpointTypeOpenAI {
		endpoint = constant.EndpointTypeOpenAIResponse
	}
	const maxOutput = 16
	var body any
	switch endpoint {
	case constant.EndpointTypeAnthropic:
		info.RelayFormat = types.RelayFormatClaude
		body = &dto.ClaudeRequest{Model: target, MaxTokens: new(uint(maxOutput)), Messages: []dto.ClaudeMessage{{Role: "user", Content: "Hi"}}}
	case constant.EndpointTypeGemini:
		info.RelayFormat = types.RelayFormatGemini
		body = &dto.GeminiChatRequest{Contents: []dto.GeminiChatContent{{Role: "user", Parts: []dto.GeminiPart{{Text: "Hi"}}}}, GenerationConfig: dto.GeminiChatGenerationConfig{MaxOutputTokens: new(uint(maxOutput))}}
	case constant.EndpointTypeOpenAIResponse:
		info.RelayFormat = types.RelayFormatOpenAIResponses
		body = &dto.OpenAIResponsesRequest{Model: target, Input: []byte(`"Hi"`), MaxOutputTokens: new(uint(maxOutput))}
	case constant.EndpointTypeOpenAI:
		info.RelayFormat = types.RelayFormatOpenAI
		chat := &dto.GeneralOpenAIRequest{Model: target, Messages: []dto.Message{{Role: "user", Content: "Hi"}}, MaxTokens: new(uint(maxOutput))}
		if dto.IsOpenAIReasoningOModel(target) || strings.HasPrefix(lower, "gpt-5") {
			chat.MaxTokens = nil
			chat.MaxCompletionTokens = new(uint(maxOutput))
		}
		body = chat
	case constant.EndpointTypeEmbeddings:
		info.RelayFormat = types.RelayFormatEmbedding
		body = &dto.EmbeddingRequest{Model: target, Input: "Hi"}
		if ch.Type == constant.ChannelTypeGemini {
			body = map[string]any{"model": "models/" + target, "content": dto.GeminiChatContent{Parts: []dto.GeminiPart{{Text: "Hi"}}}}
		}
	default:
		return "unsupported probe protocol"
	}
	if ch.Type == constant.ChannelTypeGemini && (target == "." || target == ".." || strings.ContainsAny(target, "/\\?#%:")) {
		return "invalid model"
	}
	path, _ := common.GetDefaultEndpointInfo(endpoint)
	info.RequestURLPath = strings.ReplaceAll(path.Path, "{model}", target)
	info.RelayMode = relayconstant.Path2RelayMode(info.RequestURLPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, info.RequestURLPath, nil)
	if err != nil {
		return "invalid model"
	}
	c.Request = req
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("Accept", "application/json")
	adaptor := relay.GetAdaptor(apiType)
	adaptor.Init(info)
	destination, err := adaptor.GetRequestURL(info)
	if err != nil {
		return "invalid destination"
	}
	payload, err := common.Marshal(body)
	if err != nil {
		return "invalid model"
	}
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, destination, bytes.NewReader(payload))
	if err != nil {
		return "invalid destination"
	}
	if adaptor.SetupRequestHeader(c, &upstream.Header, info) != nil {
		return "invalid credentials"
	}
	response, err := client.Do(upstream)
	if err != nil {
		return "connection failed"
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Sprintf("HTTP %d", response.StatusCode)
	}
	const maxResponse = 256 << 10
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		return "invalid response"
	}
	if !validOwnedProbeResponse(data, endpoint, ch.Type) {
		return "invalid response"
	}
	return ""
}

// An HTTP 200 with an empty assistant envelope is a common upstream failure.
// Reasoning models may exhaust the small output budget without visible text;
// in that case require both the protocol's truncation signal and generated usage.
func validOwnedProbeResponse(data []byte, endpoint constant.EndpointType, channelType int) bool {
	type textPart struct {
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	}
	hasText := func(p textPart) bool { return strings.TrimSpace(p.Text) != "" || strings.TrimSpace(p.Thinking) != "" }
	var result struct {
		Error   any `json:"error"`
		Choices []struct {
			Message struct {
				Role             string `json:"role"`
				Content          any    `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			Completion int `json:"completion_tokens"`
			Output     int `json:"output_tokens"`
		} `json:"usage"`
		Type       string     `json:"type"`
		Role       string     `json:"role"`
		Content    []textPart `json:"content"`
		Candidates []struct {
			Content struct {
				Parts []textPart `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata struct {
			Candidates int `json:"candidatesTokenCount"`
			Thoughts   int `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
		Object     string `json:"object"`
		Status     string `json:"status"`
		Incomplete struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Output []struct {
			Content []textPart `json:"content"`
			Summary []textPart `json:"summary"`
		} `json:"output"`
		Data []struct {
			Embedding []*float64 `json:"embedding"`
		} `json:"data"`
		Embedding struct {
			Values []*float64 `json:"values"`
		} `json:"embedding"`
	}
	if common.Unmarshal(data, &result) != nil || result.Error != nil {
		return false
	}
	switch endpoint {
	case constant.EndpointTypeOpenAI:
		if len(result.Choices) == 0 || result.Choices[0].Message.Role != "assistant" {
			return false
		}
		choice := result.Choices[0]
		if strings.TrimSpace(choice.Message.ReasoningContent) != "" || (choice.FinishReason == "length" && result.Usage.Completion > 0) {
			return true
		}
		switch content := choice.Message.Content.(type) {
		case string:
			return strings.TrimSpace(content) != ""
		case []any:
			for _, item := range content {
				part, _ := item.(map[string]any)
				text, _ := part["text"].(string)
				if strings.TrimSpace(text) != "" {
					return true
				}
			}
		}
	case constant.EndpointTypeAnthropic:
		return result.Type == "message" && result.Role == "assistant" && slices.ContainsFunc(result.Content, hasText)
	case constant.EndpointTypeGemini:
		return len(result.Candidates) > 0 && (slices.ContainsFunc(result.Candidates[0].Content.Parts, hasText) || result.Candidates[0].FinishReason == "MAX_TOKENS" && (result.UsageMetadata.Candidates > 0 || result.UsageMetadata.Thoughts > 0))
	case constant.EndpointTypeOpenAIResponse:
		if result.Object != "response" {
			return false
		}
		if result.Status == "incomplete" && result.Incomplete.Reason == "max_output_tokens" && result.Usage.Output > 0 {
			return true
		}
		if result.Status != "completed" {
			return false
		}
		for _, item := range result.Output {
			if slices.ContainsFunc(item.Content, hasText) || slices.ContainsFunc(item.Summary, hasText) {
				return true
			}
		}
	case constant.EndpointTypeEmbeddings:
		values := result.Embedding.Values
		if channelType != constant.ChannelTypeGemini {
			if len(result.Data) == 0 {
				return false
			}
			values = result.Data[0].Embedding
		}
		return len(values) > 0 && !slices.Contains(values, nil)
	}
	return false
}
