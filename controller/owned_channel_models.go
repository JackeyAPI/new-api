package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type ownedModelPreview struct {
	Proxy          *string `json:"proxy"`
	Setting        *string `json:"setting"`
	HeaderOverride *string `json:"header_override"`
	// Populated only after validation and credential binding checks.
	proxy          string
	headers        *string
	ChannelID      int                       `json:"channel_id"`
	Type           int                       `json:"type"`
	BaseURL        string                    `json:"base_url"`
	Key            string                    `json:"key"`
	AdvancedCustom *dto.AdvancedCustomConfig `json:"advanced_custom"`
}

type ownedDiscoveryCredential struct {
	key         string
	protected   []string
	shortValues []string
	sameTarget  bool
}

// Short proxy usernames and header flags often occur inside ordinary model
// names. Suppress an exact echo of these, while keys always use substring matching.
func (c *ownedDiscoveryCredential) protectOption(values ...string) {
	for _, value := range values {
		if len(value) >= 4 {
			c.protected = append(c.protected, value)
		} else if value != "" {
			c.shortValues = append(c.shortValues, value)
		}
	}
}

func GetOwnedChannelDefaultBaseURLs(c *gin.Context) {
	baseURLs := make(map[int]string)
	for channelType, baseURL := range constant.ChannelBaseURLs {
		if supportsOwnedChannelAPIKeys(&model.Channel{Type: channelType}) && channelOrigin(baseURL) != "" {
			baseURLs[channelType] = baseURL
		}
	}
	common.ApiSuccess(c, baseURLs)
}

// FetchOwnedChannelModels supplies suggestions for the editor without updating
// the channel, routing state or key-rotation cursor.
func FetchOwnedChannelModels(c *gin.Context) {
	var preview ownedModelPreview
	if err := common.DecodeJsonBody(c.Request.Body, &preview); err != nil || preview.ChannelID < 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	fetchOwnedModels(c, preview)
}

func fetchOwnedModels(c *gin.Context, preview ownedModelPreview) {
	owner := c.GetInt("id")
	if owner <= 0 {
		common.ApiErrorStatus(c, http.StatusUnauthorized, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	var stored *model.Channel
	if preview.ChannelID > 0 {
		stored = new(model.Channel)
		err := model.DB.WithContext(ctx).Where("id = ? AND owner_user_id = ?", preview.ChannelID, owner).Take(stored).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
			return
		}
		if err != nil {
			common.ApiErrorT(c, "Failed to fetch models")
			return
		}
	}
	preview.BaseURL = strings.TrimSpace(preview.BaseURL)
	if !supportsOwnedChannelAPIKeys(&model.Channel{Type: preview.Type}) {
		common.ApiErrorT(c, "This channel type does not support self-service key management")
		return
	}
	if preview.Type == constant.ChannelTypeAws || preview.Type == constant.ChannelTypeVertexAi {
		common.ApiErrorT(c, "Enter the upstream model or inference profile ID for this channel")
		return
	}
	if len(preview.BaseURL) > 2048 || channelOrigin(preview.BaseURL) == "" {
		common.ApiErrorT(c, "Invalid base URL")
		return
	}
	if preview.Type == constant.ChannelTypeAdvancedCustom {
		if preview.AdvancedCustom == nil && stored != nil && stored.Type == preview.Type {
			preview.AdvancedCustom, _ = readOwnedAdvancedCustom(stored)
		}
		if err := validateOwnedAdvancedCustom(preview.AdvancedCustom); err != nil {
			common.ApiError(c, err)
			return
		}
		if _, ok := preview.AdvancedCustom.ModelListRoute(); !ok {
			common.ApiErrorT(c, "Configure a Model List route before fetching models")
			return
		}
	}
	credential, err := preview.discoveryCredential(stored)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !middleware.AllowOwnedChannelProbe(c) {
		return
	}
	select {
	case ownedProbeBatches <- struct{}{}:
		defer func() { <-ownedProbeBatches }()
	default:
		common.ApiErrorT(c, "Connectivity tests are busy; try again shortly")
		return
	}
	if service.ValidateOwnedChannelBaseURL(ctx, preview.BaseURL) != nil {
		common.ApiErrorT(c, "Invalid base URL")
		return
	}
	if err := preview.resolveTransport(ctx, stored, &credential); err != nil {
		common.ApiError(c, err)
		return
	}
	models, err := preview.fetch(ctx, owner, credential)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, models)
}

func (preview ownedModelPreview) discoveryCredential(stored *model.Channel) (ownedDiscoveryCredential, error) {
	var keys []string
	if strings.TrimSpace(preview.Key) != "" {
		var err error
		keys, err = parseOwnedChannelKeys(preview.Key)
		if err != nil {
			return ownedDiscoveryCredential{}, err
		}
	}
	protected := keys
	sameTarget := false
	if stored != nil {
		sameTarget = stored.Type == preview.Type && sameOwnedChannelAddress(stored.GetBaseURL(), preview.BaseURL)
		if sameTarget && preview.Type == constant.ChannelTypeAdvancedCustom {
			previous, err := readOwnedAdvancedCustom(stored)
			savedRoute, saved := previous.ModelListRoute()
			requestedRoute, requested := preview.AdvancedCustom.ModelListRoute()
			sameTarget = err == nil && saved && requested &&
				strings.TrimSpace(savedRoute.UpstreamPath) == strings.TrimSpace(requestedRoute.UpstreamPath) &&
				reflect.DeepEqual(savedRoute.Auth, requestedRoute.Auth)
		}
		storedKeys := stored.GetKeys()
		if !sameTarget && (len(keys) == 0 || slices.ContainsFunc(keys, func(key string) bool { return slices.Contains(storedKeys, key) })) {
			return ownedDiscoveryCredential{}, common.NewMessage("Changing upstream requires new credentials")
		}
		protected = slices.Concat(protected, storedKeys)
		if sameTarget && len(keys) == 0 {
			for index, key := range storedKeys {
				status := stored.ChannelInfo.MultiKeyStatusList[index]
				if key != "" && (status == 0 || status == common.ChannelStatusEnabled) {
					return ownedDiscoveryCredential{key: key, protected: protected, sameTarget: true}, nil
				}
			}
		}
	}
	if len(keys) == 0 {
		return ownedDiscoveryCredential{}, common.NewMessage("Please enter API key first")
	}
	return ownedDiscoveryCredential{key: keys[0], protected: protected, sameTarget: sameTarget}, nil
}

// An omitted option inherits a verified value only for the same model-list
// destination. An explicit empty value clears it for this preview only.
// Never silently bypass a configured proxy or forward a stored secret to a
// different destination. No discovery request changes the saved channel.
func (preview *ownedModelPreview) resolveTransport(ctx context.Context, stored *model.Channel, credential *ownedDiscoveryCredential) error {
	invalid := common.NewMessage("Invalid parameters")
	parsed, explicitProxy, err := parseSupplierProxy(preview.Setting, preview.Proxy)
	if err != nil {
		return err
	}
	if stored != nil {
		if (explicitProxy || preview.HeaderOverride != nil) && strings.TrimSpace(preview.Key) == "" && !supplierProvided(stored, supplierKeyProof, &stored.Key) {
			return common.NewMessage("Changing upstream requires new credentials")
		}
		var settings struct {
			Proxy string `json:"proxy"`
		}
		if stored.Setting != nil && *stored.Setting != "" && common.UnmarshalJsonStr(*stored.Setting, &settings) != nil {
			return invalid
		}
		if settings.Proxy != "" && !explicitProxy {
			if !credential.sameTarget || !supplierProvided(stored, supplierProxyProof, &settings.Proxy) {
				return common.NewMessage("Remove platform overrides before changing upstream")
			}
			parsed, _, err = parseSupplierProxy(nil, &settings.Proxy)
			if err != nil || parsed == nil {
				return invalid
			}
		}
		if preview.HeaderOverride == nil && supplierProvided(stored, supplierHeaderProof, stored.HeaderOverride) {
			if !credential.sameTarget {
				return common.NewMessage("Changing upstream requires new credentials")
			}
			preview.HeaderOverride = stored.HeaderOverride
		}
	}
	if preview.HeaderOverride != nil {
		preview.headers, err = cleanSupplierOption(preview.HeaderOverride, maxSupplierOverrideBytes, supplierHeaderAllowed)
		if err != nil {
			return err
		}
	}
	if parsed != nil {
		preview.proxy = parsed.String()
		if service.ValidateOwnedChannelProxy(ctx, preview.proxy) != nil {
			return invalid
		}
		if parsed.User != nil {
			password, _ := parsed.User.Password()
			credential.protectOption(parsed.User.Username(), password, parsed.User.String())
		}
	}
	return nil
}

func (preview ownedModelPreview) fetch(ctx context.Context, owner int, credential ownedDiscoveryCredential) ([]string, error) {
	failed := common.NewMessage("Failed to fetch models")
	baseClient, err := service.GetHttpClientWithProxySettings(preview.proxy, dto.ChannelSettings{OwnedBaseURL: &preview.BaseURL})
	if err != nil {
		return nil, failed
	}
	client := *baseClient
	// Each HTTP request consumes one unit from the connectivity request budget.
	// Refuse redirects so credentials only go to the intended discovery endpoint.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if testing.Testing() {
		if rt, ok := ctx.Value(OwnedProbeTransportKey{}).(http.RoundTripper); ok {
			client.Transport = rt
		}
	}
	path, header, cursorParam := "/v1/models", GetAuthHeader(credential.key), ""
	params := url.Values{}
	switch preview.Type {
	case constant.ChannelTypeAzure:
		path = "/openai/v1/models"
		header = http.Header{"Api-Key": {credential.key}}
	case constant.ChannelTypeAnthropic:
		header, cursorParam = GetClaudeAuthHeader(credential.key), "after_id"
		params.Set("limit", "1000")
	case constant.ChannelTypeGemini:
		path, cursorParam = "/v1beta/models", "pageToken"
		header = http.Header{"X-Goog-Api-Key": {credential.key}}
		params.Set("pageSize", "1000")
	case constant.ChannelTypeAdvancedCustom:
		route, _ := preview.AdvancedCustom.ModelListRoute()
		path = strings.TrimSpace(route.UpstreamPath)
		if route.Auth != nil {
			header = http.Header{}
			header.Set(strings.TrimSpace(route.Auth.Name), strings.ReplaceAll(route.Auth.Value, "{api_key}", credential.key))
		}
	}
	if preview.headers != nil {
		if err := applyFetchModelsHeaderOverrides(&model.Channel{HeaderOverride: preview.headers}, credential.key, header); err != nil {
			return nil, failed
		}
		for _, values := range header {
			credential.protectOption(values...)
		}
	}
	header.Set("Accept", "application/json")
	models := make([]string, 0)
	seenModels, seenCursors := map[string]bool{}, map[string]bool{}
	remainingBytes := service.OwnedChannelInventoryLimit
	// Honour upstream pagination to the end. The deadline, combined response
	// size and per-request probe budget bound the whole discovery operation.
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(preview.BaseURL, "/")+path, nil)
		if err != nil {
			return nil, failed
		}
		request.URL.RawQuery, request.Header = params.Encode(), header.Clone()
		if err := middleware.ReserveOwnedProbeRequests(ctx, owner, 1); err != nil {
			return nil, err
		}
		response, err := client.Do(request)
		if err != nil {
			return nil, failed
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			return nil, failed
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, remainingBytes+1))
		response.Body.Close()
		if err != nil || int64(len(body)) > remainingBytes {
			return nil, failed
		}
		remainingBytes -= int64(len(body))
		names, cursor, ok := parseOwnedModelDiscoveryPage(preview.Type, body)
		if !ok {
			return nil, failed
		}
		for _, name := range names {
			name = strings.TrimSpace(name)
			if name == "" || len(name) > 255 || strings.Contains(name, ",") || strings.IndexFunc(name, unicode.IsControl) >= 0 || seenModels[name] ||
				slices.Contains(credential.shortValues, name) || slices.ContainsFunc(credential.protected, func(key string) bool { return key != "" && strings.Contains(name, key) }) {
				continue
			}
			seenModels[name] = true
			models = append(models, name)
		}
		if cursor == "" {
			return models, nil
		}
		if seenCursors[cursor] || len(cursor) > 2048 {
			return nil, failed
		}
		seenCursors[cursor] = true
		params.Set(cursorParam, cursor)
	}
}

func parseOwnedModelDiscoveryPage(channelType int, body []byte) (models []string, cursor string, ok bool) {
	var result struct {
		Data          []struct{ ID string }   `json:"data"`
		Models        []struct{ Name string } `json:"models"`
		HasMore       bool                    `json:"has_more"`
		LastID        string                  `json:"last_id"`
		NextPageToken string                  `json:"nextPageToken"`
		Error         *json.RawMessage        `json:"error"`
	}
	if common.Unmarshal(body, &result) != nil || result.Error != nil {
		return nil, "", false
	}
	if channelType == constant.ChannelTypeGemini {
		for _, item := range result.Models {
			models = append(models, strings.TrimPrefix(item.Name, "models/"))
		}
		return models, result.NextPageToken, result.Models != nil
	}
	for _, item := range result.Data {
		models = append(models, item.ID)
	}
	if channelType == constant.ChannelTypeAnthropic && result.HasMore {
		cursor = result.LastID
		if cursor == "" {
			return nil, "", false
		}
	}
	return models, cursor, result.Data != nil
}
