package controller

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel/vertex"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

// Cloud options are an explicit allowlist. The other provider settings and
// request overrides are platform-managed and never accepted through this DTO.
type ownedCloudOptions struct {
	AzureVersion          string            `json:"azure_version,omitempty"`
	AzureResponsesVersion string            `json:"azure_responses_version,omitempty"`
	AwsKeyType            dto.AwsKeyType    `json:"aws_key_type,omitempty"`
	AwsAPI                dto.AwsApiType    `json:"aws_api_type,omitempty"`
	VertexKeyType         dto.VertexKeyType `json:"vertex_key_type,omitempty"`
	VertexVersion         string            `json:"vertex_api_version,omitempty"`
	VertexProject         string            `json:"vertex_project_id,omitempty"`
	VertexRegion          string            `json:"vertex_region,omitempty"`
}

const maxOwnedCloudCredentials = 16

var (
	ownedAzureVersion = regexp.MustCompile(`^(v1|preview|[0-9]{4}-[0-9]{2}-[0-9]{2}(-preview)?)$`)
	ownedAWSRegion    = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]{2,12}){1,3}-[1-9][0-9]?$`)
	ownedVertexRegion = regexp.MustCompile(`^(global|us|eu|[a-z]{2,15}-[a-z0-9]{2,22})$`)
	ownedVertexID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,126}$`)
	ownedAzureModel   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	ownedVertexAPIKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`)
)

func isOwnedCloudChannel(channelType int) bool {
	return channelType == constant.ChannelTypeAzure || channelType == constant.ChannelTypeAws || channelType == constant.ChannelTypeVertexAi
}

func ownedCloudConfig(ch *model.Channel) *ownedCloudOptions {
	if !isOwnedCloudChannel(ch.Type) {
		return nil
	}
	var settings dto.ChannelOtherSettings
	if ch.OtherSettings != "" && common.UnmarshalJsonStr(ch.OtherSettings, &settings) != nil {
		return nil
	}
	switch ch.Type {
	case constant.ChannelTypeAzure:
		return &ownedCloudOptions{AzureVersion: ch.Other, AzureResponsesVersion: settings.AzureResponsesVersion}
	case constant.ChannelTypeAws:
		return &ownedCloudOptions{AwsAPI: settings.AwsApiType, AwsKeyType: settings.AwsKeyType}
	default:
		return &ownedCloudOptions{VertexKeyType: settings.VertexKeyType, VertexVersion: settings.VertexAPIVersion, VertexProject: settings.VertexProjectID, VertexRegion: ch.Other}
	}
}

var supplierCloudSettingFields = []string{
	"azure_responses_version", "aws_key_type", "aws_api_type",
	"vertex_key_type", "vertex_api_version", "vertex_project_id",
}

func setOwnedCloudOptions(ch *model.Channel, cfg *ownedCloudOptions) error {
	settings := make(map[string]json.RawMessage)
	if ch.OtherSettings != "" && (common.UnmarshalJsonStr(ch.OtherSettings, &settings) != nil || settings == nil) {
		return common.NewMessage("Invalid parameters")
	}
	for _, field := range supplierCloudSettingFields {
		delete(settings, field)
	}
	ch.Other = ""
	var values map[string]string
	if cfg != nil {
		switch ch.Type {
		case constant.ChannelTypeAzure:
			ch.Other = strings.TrimSpace(cfg.AzureVersion)
			values = map[string]string{"azure_responses_version": strings.TrimSpace(cfg.AzureResponsesVersion)}
		case constant.ChannelTypeAws:
			values = map[string]string{"aws_key_type": string(cfg.AwsKeyType), "aws_api_type": string(cfg.AwsAPI)}
		case constant.ChannelTypeVertexAi:
			ch.Other = strings.TrimSpace(cfg.VertexRegion)
			values = map[string]string{"vertex_key_type": string(cfg.VertexKeyType), "vertex_api_version": strings.TrimSpace(cfg.VertexVersion), "vertex_project_id": strings.TrimSpace(cfg.VertexProject)}
		default:
			return common.NewMessage("Invalid parameters")
		}
	}
	for name, value := range values {
		if value != "" {
			settings[name], _ = json.Marshal(value)
		}
	}
	encoded, err := common.Marshal(settings)
	if err != nil {
		return err
	}
	ch.OtherSettings = string(encoded)
	return nil
}

func ownedAWSBaseURL(region string, api dto.AwsApiType) string {
	if api == dto.AwsApiTypeMantle {
		return "https://bedrock-mantle." + region + ".api.aws"
	}
	suffix := ".amazonaws.com"
	if strings.HasPrefix(region, "cn-") {
		suffix += ".cn"
	}
	return "https://bedrock-runtime." + region + suffix
}

func ownedCredentialBindingChanged(from, to *model.Channel) bool {
	if from.Type != to.Type || channelOrigin(from.GetBaseURL()) != channelOrigin(to.GetBaseURL()) {
		return true
	}
	old, next := ownedCloudConfig(from), ownedCloudConfig(to)
	return old != nil && next != nil && (old.AwsKeyType != next.AwsKeyType || old.AwsAPI != next.AwsAPI || old.VertexKeyType != next.VertexKeyType)
}

func validateOwnedCloudChannel(ch *model.Channel, keys []string, deriveURL bool) error {
	if !isOwnedCloudChannel(ch.Type) {
		return nil
	}
	invalid := common.NewMessage("Invalid cloud upstream configuration or credential format")
	cfg := ownedCloudConfig(ch)
	if cfg == nil || len(keys) == 0 || len(keys) > maxOwnedCloudCredentials {
		return invalid
	}
	switch ch.Type {
	case constant.ChannelTypeAzure:
		if !ownedAzureVersion.MatchString(cfg.AzureVersion) || cfg.AzureVersion == "v1" || cfg.AzureVersion == "preview" ||
			cfg.AzureResponsesVersion != "" && !ownedAzureVersion.MatchString(cfg.AzureResponsesVersion) ||
			channelOrigin(ch.GetBaseURL()) == "" {
			return invalid
		}
	case constant.ChannelTypeAws:
		if cfg.AwsAPI != dto.AwsApiTypeInvokeModel && cfg.AwsAPI != dto.AwsApiTypeMantle {
			return invalid
		}
		partsRequired := 2
		if cfg.AwsKeyType == dto.AwsKeyTypeAKSK {
			partsRequired = 3
		} else if cfg.AwsKeyType != dto.AwsKeyTypeApiKey {
			return invalid
		}
		region := ""
		for _, key := range keys {
			parts := strings.Split(key, "|")
			if len(parts) != partsRequired || slices.Contains(parts, "") || !ownedAWSRegion.MatchString(parts[len(parts)-1]) {
				return invalid
			}
			if region == "" {
				region = parts[len(parts)-1]
			}
			if region != parts[len(parts)-1] {
				return common.NewMessage("All AWS credentials for a channel must use the same region")
			}
		}
		baseURL := ownedAWSBaseURL(region, cfg.AwsAPI)
		if deriveURL && (ch.BaseURL == nil || *ch.BaseURL == "") {
			ch.BaseURL = &baseURL
		}
		if strings.TrimRight(ch.GetBaseURL(), "/") != baseURL {
			return common.NewMessage("AWS endpoint must match the selected API and credential region")
		}
	case constant.ChannelTypeVertexAi:
		region := cfg.VertexRegion
		if !ownedVertexRegion.MatchString(region) ||
			cfg.VertexVersion != "v1" && cfg.VertexVersion != "v1beta1" ||
			cfg.VertexProject != "" && !ownedVertexID.MatchString(cfg.VertexProject) {
			return invalid
		}
		for _, key := range keys {
			if cfg.VertexKeyType == dto.VertexKeyTypeAPIKey && ownedVertexAPIKey.MatchString(key) {
				continue
			}
			if cfg.VertexKeyType == dto.VertexKeyTypeJSON && strings.HasPrefix(key, "{") {
				var credential vertex.Credentials
				if common.UnmarshalJsonStr(key, &credential) == nil && validOwnedVertexIdentity(credential) {
					continue
				}
			}
			return invalid
		}
		defaultBase := strings.TrimRight(vertex.BuildAPIBaseURL("", "", "", region), "/")
		if deriveURL && (ch.BaseURL == nil || *ch.BaseURL == "") {
			ch.BaseURL = &defaultBase
		}
		base, err := url.Parse(ch.GetBaseURL())
		if err != nil || channelOrigin(ch.GetBaseURL()) != channelOrigin(defaultBase) ||
			(base.Path != "" && base.Path != "/" && strings.TrimRight(base.Path, "/") != "/"+cfg.VertexVersion) {
			return common.NewMessage("Vertex AI endpoint must match the selected Google Cloud region")
		}
	}
	return nil
}

func validOwnedVertexIdentity(credential vertex.Credentials) bool {
	return ownedVertexID.MatchString(credential.ProjectID) && ownedVertexID.MatchString(credential.PrivateKeyID) &&
		strings.HasSuffix(credential.ClientEmail, ".gserviceaccount.com") && len(credential.ClientEmail) <= 254 &&
		len(credential.PrivateKey) <= 8192 && strings.HasPrefix(credential.PrivateKey, "-----BEGIN PRIVATE KEY-----")
}

func parseOwnedCredentials(channelType int, input string) ([]string, error) {
	trimmed := strings.TrimSpace(input)
	if channelType == constant.ChannelTypeVertexAi && (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) {
		return parseOwnedVertexCredentials(input)
	}
	if channelType == constant.ChannelTypeAws {
		return parseOwnedKeyLines(input, 8192, maxOwnedCloudCredentials)
	}
	return parseOwnedChannelKeys(input)
}

func ownedCredentialHint(channelType int, key string) string {
	if channelType == constant.ChannelTypeAws {
		key, _, _ = strings.Cut(key, "|")
	} else if channelType == constant.ChannelTypeVertexAi && strings.HasPrefix(key, "{") {
		var account vertex.Credentials
		if common.UnmarshalJsonStr(key, &account) != nil {
			return "••••"
		}
		key = account.PrivateKeyID
	}
	return ownedKeyHint(key)
}

func parseOwnedVertexCredentials(input string) ([]string, error) {
	invalid := common.NewMessage("Invalid Vertex AI service account JSON")
	raw := strings.TrimSpace(input)
	if len(raw) > maxOwnedCloudCredentials*12288 {
		return nil, invalid
	}
	var accounts []vertex.Credentials
	if strings.HasPrefix(raw, "[") {
		if common.UnmarshalJsonStr(raw, &accounts) != nil {
			return nil, invalid
		}
	} else {
		accounts = make([]vertex.Credentials, 1)
		if common.UnmarshalJsonStr(raw, &accounts[0]) != nil {
			return nil, invalid
		}
	}
	if len(accounts) == 0 || len(accounts) > maxOwnedCloudCredentials {
		return nil, invalid
	}
	keys := make([]string, 0, len(accounts))
	for _, account := range accounts {
		if !validOwnedVertexIdentity(account) || vertex.ValidateServiceAccountKey(account) != nil {
			return nil, invalid
		}
		encoded, err := common.Marshal(account)
		if err != nil {
			return nil, invalid
		}
		if key := string(encoded); !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}
