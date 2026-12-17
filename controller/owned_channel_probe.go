package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay"
	"github.com/QuantumNous/new-api/relay/channel/aws"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	"github.com/QuantumNous/new-api/relay/channel/vertex"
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

const (
	maxOwnedProbeChecks    = 256
	ownedProbeConcurrency  = 4
	ownedProbeBatchTimeout = 45 * time.Second
)

var (
	// Preserve the previous four simultaneous batches. A single supplier
	// can hold only one self-service slot, including model discovery.
	platformProbeBatches = make(chan struct{}, 2)
	supplierProbeOwners  = make(map[int]bool)
	supplierProbeMu      sync.Mutex
	errOwnedProbeBusy    = common.NewMessage("Connectivity tests are busy; try again shortly")
)

type ownedProbeMode uint8

const (
	ownedProbeVerification ownedProbeMode = iota
	ownedProbeRecovery
	ownedProbeManual
	ownedProbeBackground
)

// Classify by the operation, not by the owner of the target. A platform
// verification or a V7 probe may run against a supplier-owned channel.
func acquireProbeBatch(mode ownedProbeMode, owner int) (release func(), ok bool) {
	if mode == ownedProbeVerification || mode == ownedProbeRecovery {
		select {
		case platformProbeBatches <- struct{}{}:
			return func() { <-platformProbeBatches }, true
		default:
			return nil, false
		}
	}
	supplierProbeMu.Lock()
	defer supplierProbeMu.Unlock()
	if owner <= 0 || len(supplierProbeOwners) >= 2 || supplierProbeOwners[owner] {
		return nil, false
	}
	supplierProbeOwners[owner] = true
	return func() {
		supplierProbeMu.Lock()
		delete(supplierProbeOwners, owner)
		supplierProbeMu.Unlock()
	}, true
}

type ownedProbeCounts struct {
	Total     int `json:"total"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
}

type ownedConnectivityResult struct {
	ownedProbeCounts
	ErrorCode     string  `json:"error_code,omitempty"`
	SkippedReason string  `json:"skipped_reason,omitempty"`
	Model         string  `json:"model"`
	Time          float64 `json:"time"`
	Error         string  `json:"error,omitempty"`
}

func (r *ownedConnectivityResult) skip(count int, code string, err error) {
	if count <= 0 {
		return
	}
	r.Skipped += count
	if r.SkippedReason == "" {
		r.SkippedReason = code
	}
	if r.Error == "" {
		r.ErrorCode = code
		r.Error = err.Error()
		if code == "batch_timeout" {
			r.Error = common.NewMessage("Connectivity test timed out").Error()
		}
	}
}

type ownedProbeTarget struct {
	modelIndex int
	name       string
	kind       constant.EndpointType
}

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
	var req struct {
		Models []string `json:"models"`
	}
	if err := common.DecodeJsonBody(c.Request.Body, &req); err != nil && !errors.Is(err, io.EOF) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if !middleware.AllowOwnedChannelProbe(c) {
		return
	}
	results, err := runOwnedChannelProbes(c.Request.Context(), &channel, nil, req.Models)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	// A caller without a selection historically received an overall verdict.
	// Keep that verdict while also returning completed and skipped checks.
	if len(req.Models) == 0 {
		for _, result := range results {
			if result.Error != "" {
				c.JSON(http.StatusOK, gin.H{"success": false, "message": result.Error, "error_code": result.ErrorCode, "data": results})
				return
			}
		}
	}
	common.ApiSuccess(c, results)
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
	_, err := probeOwnedChannelEndpoints(ctx, ch, keys, nil, "", false, ownedProbeVerification)
	return err
}

func runOwnedChannelProbes(ctx context.Context, ch *model.Channel, keys, selectedModels []string) ([]ownedConnectivityResult, error) {
	return probeOwnedChannelEndpoints(ctx, ch, keys, selectedModels, "", false, ownedProbeManual)
}

// This check also runs while building a locked automation snapshot. Keep it
// independent of DNS, client creation, budgets and upstream calls.
func ownedProbeSettings(ch *model.Channel) (settings dto.ChannelSettings, other dto.ChannelOtherSettings, issue string) {
	baseURL := ch.GetBaseURL()
	settings.OwnedBaseURL = &baseURL
	if ch.Setting != nil && *ch.Setting != "" && common.UnmarshalJsonStr(*ch.Setting, &settings) != nil ||
		ch.OtherSettings != "" && common.UnmarshalJsonStr(ch.OtherSettings, &other) != nil {
		return settings, other, "settings"
	}
	// A fixed smoke request cannot attest to an arbitrary change of credentials,
	// request model, prompt or token budget.
	if nonemptyOverride(ch.HeaderOverride) && !supplierProvided(ch, supplierHeaderProof, ch.HeaderOverride) ||
		nonemptyOverride(ch.ParamOverride) && !supplierProvided(ch, supplierParamProof, ch.ParamOverride) {
		return settings, other, "override"
	}
	if len(settings.RequestPlugins) != 0 || len(settings.TaskPluginBindings()) != 0 || settings.SystemPrompt != "" || settings.ForceFormat {
		return settings, other, "request_transform"
	}
	return settings, other, ""
}

func probeOwnedChannelEndpoints(ctx context.Context, ch *model.Channel, keys, selectedModels []string, requested constant.EndpointType, stream bool, mode ownedProbeMode) ([]ownedConnectivityResult, error) {
	strict := mode == ownedProbeRecovery
	collect := mode == ownedProbeManual || mode == ownedProbeBackground
	if mode == ownedProbeManual {
		// The synchronous web client waits 50s. Bound the entire request as
		// well as each individual batch so partial results can reach it.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ownedProbeBatchTimeout)
		defer cancel()
	}
	if (ch.OwnerUserID == 0 && !strict) || !ch.SupportsOwnedChannelAPIKeys() {
		return nil, common.NewMessage("This channel type does not support self-service key management")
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
	if len(selectedModels) > 0 {
		if len(selectedModels) > len(models) {
			return nil, common.NewMessage("Invalid parameters")
		}
		configured := make(map[string]bool, len(models))
		for _, name := range models {
			configured[name] = true
		}
		for _, name := range selectedModels {
			if !configured[name] {
				return nil, common.NewMessage("Invalid parameters")
			}
		}
		models = selectedModels
	}
	if len(keys) == 0 || len(models) == 0 {
		return nil, common.NewMessage("Add a model and an enabled key before testing connectivity")
	}
	if err := validateOwnedCloudChannel(ch, keys, false); err != nil {
		return nil, err
	}
	settings, other, issue := ownedProbeSettings(ch)
	if issue == "settings" {
		return nil, common.NewMessage("Invalid parameters")
	}
	if issue != "" {
		return nil, common.NewMessage("Connectivity testing requires a channel without custom headers, parameter overrides, prompts, or request plugins")
	}
	targets := make([]ownedProbeTarget, 0, len(models))
	if ch.Type == constant.ChannelTypeAdvancedCustom {
		if err := validateOwnedAdvancedCustom(other.AdvancedCustom); err != nil {
			return nil, err
		}
		for i, name := range models {
			before := len(targets)
			for _, endpoint := range ownedAdvancedEndpoints {
				if requested != "" && requested != endpoint.kind {
					continue
				}
				if _, ok := other.AdvancedCustom.MatchPathForModel(endpoint.path, name); ok {
					targets = append(targets, ownedProbeTarget{i, name, endpoint.kind})
				}
			}
			if len(targets) == before {
				return nil, common.NewMessage("No Advanced Custom forwarding route matches model {{model}}", map[string]any{"model": name})
			}
		}
	} else {
		for i, name := range models {
			if requested != "" && !slices.Contains(common.GetEndpointTypesByChannelType(ch.Type, name), requested) &&
				!((ch.Type == constant.ChannelTypeAzure || ch.Type == constant.ChannelTypeOpenAI) &&
					(requested == constant.EndpointTypeOpenAIResponse || requested == constant.EndpointTypeEmbeddings)) {
				return nil, common.NewMessage("Invalid parameters")
			}
			kind := requested
			if strict && dto.IsOpenAIGPT62AstraModel(name) && (ch.Type == constant.ChannelTypeOpenAI || ch.Type == constant.ChannelTypeAzure || ch.Type == constant.ChannelTypeNewAPI || ch.Type == constant.ChannelTypeSub2API) {
				kind = constant.EndpointTypeOpenAIResponse
			}
			targets = append(targets, ownedProbeTarget{modelIndex: i, name: name, kind: kind})
		}
	}
	if !collect && len(keys) > maxOwnedProbeChecks/len(targets) {
		return nil, common.NewMessage("A connectivity test supports up to 256 key and model combinations")
	}
	client, err := service.GetHttpClientWithProxySettings(settings.Proxy, settings)
	if err != nil {
		return nil, common.NewMessage("Invalid parameters")
	}
	if testing.Testing() {
		if rt, ok := ctx.Value(OwnedProbeTransportKey{}).(http.RoundTripper); ok {
			copy := *client
			copy.Transport = rt
			client = &copy
		}
	}
	plan := ownedProbePlan{ch: ch, keys: keys, positions: savedPositions, targets: targets, stream: stream,
		client: client, settings: settings, other: other, strict: strict, mode: mode}
	var results []ownedConnectivityResult
	if collect {
		results = make([]ownedConnectivityResult, len(models))
		for _, target := range targets {
			result := &results[target.modelIndex]
			result.Model = target.name
			result.Total += len(keys)
		}
	}
	// Only allocate one batch of attempts. Never materialize an unbounded
	// key × model × endpoint product or enqueue one goroutine per entry.
	total := len(keys) * len(targets)
	for start := 0; start < total; {
		n, err := plan.runBatch(ctx, start, min(maxOwnedProbeChecks, total-start), results)
		if n > 0 && mode == ownedProbeBackground && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			// A timed-out batch already accounted for its own pending checks.
			// Later batches have independent deadlines in background jobs.
			start += n
			continue
		}
		if err != nil {
			code := localProbeDeferral(err)
			if !collect || code == "" {
				if errors.Is(err, context.DeadlineExceeded) {
					return nil, common.NewMessage("Connectivity test timed out")
				}
				return nil, err
			}
			for i := range results {
				result := &results[i]
				result.skip(result.Total-result.Succeeded-result.Failed-result.Skipped, code, err)
			}
			break
		}
		start += n
	}
	return results, nil
}

type ownedProbePlan struct {
	ch             *model.Channel
	keys           []string
	positions      []int
	targets        []ownedProbeTarget
	client         *http.Client
	settings       dto.ChannelSettings
	other          dto.ChannelOtherSettings
	stream, strict bool
	mode           ownedProbeMode
}

// A failed local reservation did not test the upstream. A request's own
// deadline, by contrast, is a completed attempt with a timeout outcome.
func localProbeDeferral(err error) string {
	switch {
	case errors.Is(err, errOwnedProbeBusy):
		return "busy"
	case errors.Is(err, middleware.ErrOwnedProbeBudgetExhausted):
		return "budget_exhausted"
	case errors.Is(err, middleware.ErrOwnedProbeBudgetUnavailable):
		return "budget_unavailable"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "batch_timeout"
	}
	return ""
}

func (p *ownedProbePlan) runBatch(ctx context.Context, start, count int, results []ownedConnectivityResult) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	release, ok := acquireProbeBatch(p.mode, p.ch.OwnerUserID)
	if !ok {
		return 0, errOwnedProbeBusy
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, ownedProbeBatchTimeout)
	defer cancel()
	if start == 0 && service.ValidateOwnedChannelBaseURL(ctx, p.ch.GetBaseURL()) != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, common.NewMessage("Invalid base URL")
	}
	cost := 1
	if p.ch.Type == constant.ChannelTypeVertexAi && p.other.VertexKeyType == dto.VertexKeyTypeJSON {
		cost = 2 // Each service account exchanges a fresh assertion before inference.
	}
	for {
		var err error
		if p.ch.OwnerUserID == 0 {
			err = middleware.ReserveRecoveryProbeRequests(ctx, count*cost)
		} else {
			err = middleware.ReserveOwnedProbeRequests(ctx, p.ch.OwnerUserID, count*cost)
		}
		if err == nil {
			break
		}
		// Rejected reservations consume no quota. Let interactive and
		// background checks use the remaining allowance, without retries
		// on store failures or splitting verification/recovery proofs.
		if results == nil || count == 1 || !errors.Is(err, middleware.ErrOwnedProbeBudgetExhausted) {
			return 0, err
		}
		count /= 2
	}
	timeout := 10 * time.Second
	if results != nil {
		timeout = 15 * time.Second
	}
	type attempt struct {
		elapsed time.Duration
		reason  string
		done    bool
	}
	attempts := make([]attempt, count)
	checks, checkCtx := errgroup.WithContext(ctx)
	checks.SetLimit(ownedProbeConcurrency)
	checkpoint, _ := ctx.Value(supplierJobCheckpoint{}).(func() error)
	deadline, _ := ctx.Deadline()
	for index := range count {
		if checkCtx.Err() != nil || !time.Now().Before(deadline) {
			break
		}
		checks.Go(func() error {
			// Wait for a slot before the task's shared checkpoint. No
			// database reads are added to manual or recovery probes.
			if checkpoint != nil && start+index >= ownedProbeConcurrency && checkCtx.Err() == nil && checkpoint() != nil {
				return nil
			}
			// SetLimit can block submission across a deadline. The deadline
			// may pass before the timer goroutine propagates cancellation.
			if checkCtx.Err() != nil || !time.Now().Before(deadline) {
				return nil
			}
			keyIndex := (start + index) / len(p.targets)
			target := p.targets[(start+index)%len(p.targets)]
			requestCtx, cancel := context.WithTimeout(checkCtx, timeout)
			defer cancel()
			began := time.Now()
			reason := probeOwnedModel(requestCtx, p.client, p.ch, p.settings, p.other, target.name, p.keys[keyIndex], target.kind, p.stream, p.strict)
			if (checkCtx.Err() != nil || !time.Now().Before(deadline)) && (reason == "timeout" || reason == "connection failed") {
				return nil
			}
			if results != nil {
				attempts[index] = attempt{elapsed: time.Since(began), reason: reason, done: true}
				return nil
			}
			if p.strict {
				switch reason {
				case "HTTP 429":
					return errSupplierProbeLimited
				case "HTTP 401", "authorization failed", "deployment missing":
					return errSupplierProbeHard
				}
			}
			if reason != "" {
				return p.failure(keyIndex, target, reason)
			}
			return nil
		})
	}
	if err := checks.Wait(); err != nil {
		return 0, err
	}
	batchErr := ctx.Err()
	if batchErr == nil && !time.Now().Before(deadline) {
		batchErr = context.DeadlineExceeded
	}
	if results != nil {
		for index, check := range attempts {
			target := p.targets[(start+index)%len(p.targets)]
			result := &results[target.modelIndex]
			if !check.done {
				result.skip(1, localProbeDeferral(batchErr), batchErr)
				continue
			}
			result.Time = max(result.Time, check.elapsed.Seconds())
			if check.reason == "" {
				result.Succeeded++
				continue
			}
			code := ownedProbeFailureCode(check.reason)
			if code == "configuration" {
				result.skip(1, code, p.failure((start+index)/len(p.targets), target, check.reason))
				continue
			}
			result.Failed++
			if result.Failed == 1 {
				result.Error = p.failure((start+index)/len(p.targets), target, check.reason).Error()
				result.ErrorCode = code
			}
		}
	}
	return count, batchErr
}

func (p *ownedProbePlan) failure(keyIndex int, target ownedProbeTarget, reason string) error {
	position := keyIndex + 1
	if p.positions != nil {
		position = p.positions[keyIndex]
	}
	return common.NewMessage("Connectivity test failed for model {{model}}, key {{index}} ({{reason}})", map[string]any{"model": target.name, "index": position, "reason": reason})
}

func ownedProbeFailureCode(reason string) string {
	switch reason {
	case "timeout":
		return "timeout"
	case "connection failed":
		return "network"
	case "HTTP 429":
		return "rate_limit"
	case "HTTP 401", "authorization failed":
		return "authentication"
	case "deployment missing":
		return "deployment"
	case "invalid stream", "invalid response", "invalid upstream response":
		return "invalid_response"
	}
	if strings.HasPrefix(reason, "HTTP ") {
		return "upstream_http"
	}
	return "configuration"
}

func ownedProbeTransportFailure(ctx context.Context, err error) string {
	var networkErr net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkErr) && networkErr.Timeout() {
		return "timeout"
	}
	return "connection failed"
}

// The probe accepts no customer request payload or headers. It uses the production
// adaptor's destination and credential convention, and never enters the billable relay.
func probeOwnedModel(ctx context.Context, client *http.Client, ch *model.Channel, settings dto.ChannelSettings, other dto.ChannelOtherSettings, name, key string, endpoint constant.EndpointType, stream, strict bool) string {
	apiType, _ := common.ChannelType2APIType(ch.Type)
	info := &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{ChannelType: ch.Type, ChannelId: ch.Id, ChannelBaseUrl: ch.GetBaseURL(),
			ApiType: apiType, ApiKey: key, ApiVersion: ch.Other, ChannelCreateTime: ch.CreatedTime,
			UpstreamModelName: name, ChannelSetting: settings, ChannelOtherSettings: other},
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
	lower := strings.ToLower(target)
	if endpoint == "" {
		endpoint = common.GetEndpointTypesByChannelType(ch.Type, target)[0]
		if strings.Contains(lower, "embed") || strings.HasPrefix(lower, "bge-") || strings.HasPrefix(lower, "m3e") {
			endpoint = constant.EndpointTypeEmbeddings
		}
		if (strings.Contains(lower, "codex") || common.IsOpenAIResponseOnlyModel(target)) && endpoint == constant.EndpointTypeOpenAI {
			endpoint = constant.EndpointTypeOpenAIResponse
		}
	}
	switch ch.Type {
	case constant.ChannelTypeAws:
		endpoint = constant.EndpointTypeAnthropic
	case constant.ChannelTypeAzure:
		if !ownedAzureModel.MatchString(target) {
			return "invalid Azure deployment name"
		}
	case constant.ChannelTypeVertexAi:
		switch {
		case strings.HasPrefix(target, "claude"):
			endpoint = constant.EndpointTypeAnthropic
		case strings.Contains(target, "llama"), strings.Contains(target, "-maas"):
			endpoint = constant.EndpointTypeOpenAI
		default:
			endpoint = constant.EndpointTypeGemini
		}
		if endpoint != constant.EndpointTypeOpenAI && !ownedVertexID.MatchString(target) {
			return "invalid Vertex AI model name"
		}
	}
	const maxOutput = 16
	isAstra := dto.IsOpenAIGPT62AstraModel(openai.ChatCapabilityModel(info, target))
	openAIOutput := uint(maxOutput)
	if isAstra {
		openAIOutput = astraTestOutputLimit
	}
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
		body = &dto.OpenAIResponsesRequest{Model: target, Input: []byte(`"Hi"`), MaxOutputTokens: &openAIOutput}
	case constant.EndpointTypeOpenAI:
		info.RelayFormat = types.RelayFormatOpenAI
		chat := &dto.GeneralOpenAIRequest{Model: target, Messages: []dto.Message{{Role: "user", Content: "Hi"}}, MaxTokens: &openAIOutput}
		if isAstra || dto.IsOpenAIReasoningOModel(target) || strings.HasPrefix(lower, "gpt-5") {
			chat.MaxTokens = nil
			chat.MaxCompletionTokens = &openAIOutput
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
	if stream {
		info.IsStream = true
		switch request := body.(type) {
		case *dto.GeneralOpenAIRequest:
			request.Stream = &stream
		case *dto.OpenAIResponsesRequest:
			request.Stream = &stream
		default:
			return "unsupported probe protocol"
		}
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
	if stream {
		c.Request.Header.Set("Accept", "text/event-stream")
	}
	adaptor := relay.GetAdaptor(apiType)
	adaptor.Init(info)
	if bedrock, ok := adaptor.(*aws.Adaptor); ok {
		data, nova, status, err := bedrock.ProbeMessages(c, info, client, body.(*dto.ClaudeRequest))
		if status != 0 && status != http.StatusOK {
			return fmt.Sprintf("HTTP %d", status)
		}
		if err != nil {
			return ownedProbeTransportFailure(ctx, err)
		}
		if nova {
			var response struct {
				Output struct {
					Message struct {
						Content []struct{ Text string }
					}
				}
			}
			if common.Unmarshal(data, &response) == nil && len(response.Output.Message.Content) > 0 &&
				strings.TrimSpace(response.Output.Message.Content[0].Text) != "" {
				return ""
			}
			return "invalid upstream response"
		}
		if validOwnedProbeResponse(data, endpoint, ch.Type) {
			return ""
		}
		return "invalid upstream response"
	}
	vertexAdaptor, isVertex := adaptor.(*vertex.Adaptor)
	if isVertex && endpoint == constant.EndpointTypeAnthropic {
		var err error
		body, err = vertexAdaptor.ConvertClaudeRequest(c, info, body.(*dto.ClaudeRequest))
		if err != nil {
			return "invalid model"
		}
	}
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
	if isVertex {
		var transport http.RoundTripper
		if testing.Testing() {
			transport, _ = ctx.Value(OwnedProbeTransportKey{}).(http.RoundTripper)
		}
		err = vertexAdaptor.ProbeRequestHeader(c, &upstream.Header, info, transport)
	} else {
		err = adaptor.SetupRequestHeader(c, &upstream.Header, info)
	}
	if err != nil {
		return "invalid credentials"
	}
	// Keep the smoke-test body and token limit fixed, even if normal requests
	// use a supplier-specified override. Only apply verified static headers.
	if nonemptyOverride(ch.HeaderOverride) && applyFetchModelsHeaderOverrides(ch, key, upstream.Header) != nil {
		return "invalid credentials"
	}
	response, err := client.Do(upstream)
	if err != nil {
		return ownedProbeTransportFailure(ctx, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == 403 || response.StatusCode == 404 {
			data, _ := io.ReadAll(io.LimitReader(response.Body, 16<<10))
			if code := supplierProbeFailure(data); code != "" {
				return code
			}
		}
		return fmt.Sprintf("HTTP %d", response.StatusCode)
	}
	const maxResponse = 256 << 10
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return ownedProbeTransportFailure(ctx, err)
	}
	if len(data) > maxResponse {
		return "invalid response"
	}
	if stream {
		if strict {
			if reason := strictSupplierStream(data, endpoint); reason != "" {
				return reason
			}
		}
		if !validSupplierTestStream(data, endpoint) {
			for line := range bytes.SplitSeq(data, []byte{'\n'}) {
				if part, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
					if code := supplierProbeFailure(part); code != "" {
						return code
					}
				}
			}
			return "invalid stream"
		}
		return ""
	}
	if !validOwnedProbeResponse(data, endpoint, ch.Type) {
		if code := supplierProbeFailure(data); code != "" {
			return code
		}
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
