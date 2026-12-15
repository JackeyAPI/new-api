package controller

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOwnedModelDiscoveryUsesBoundCredentialsWithoutWriting(t *testing.T) {
	t.Setenv("OWNED_CHANNEL_PROBES_PER_MINUTE", "1000")
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "1000")
	var outbound []string
	db, router := ownedConfigFixture(t, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		assert.Equal(t, http.MethodGet, req.Method)
		assert.Equal(t, "https", req.URL.Scheme)
		assert.Equal(t, "1.1.1.1", req.URL.Hostname())
		assert.Empty(t, req.Header.Get("Cookie"))
		assert.Empty(t, req.Header.Get("X-Platform-Secret"))
		_, bounded := req.Context().Deadline()
		assert.True(t, bounded)
		outbound = append(outbound, req.URL.Path+":"+req.Header.Get("Authorization"))
		return probeTestReply(http.StatusOK, `{"data":[{"id":"ordinary-model"},{"id":"ordinary-model"},{"id":"fixture-saved-allowed"},{"id":"second-candidate"},{"id":"unsupported,comma"},{"id":"bad\r\nline"}]}`), nil
	}))
	channel := model.Channel{Name: "assigned", Type: constant.ChannelTypeOpenAI, OwnerUserID: 21, BaseURL: new("https://1.1.1.1/one"),
		OwnedApprovedAt: 1, PlatformBlocked: true, Group: "assigned", Weight: new(uint(10)),
		Key: "fixture-saved-disabled\nfixture-saved-allowed", Models: "saved-model",
		ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeyMode: constant.MultiKeyModePolling, MultiKeyPollingIndex: 0,
			MultiKeyStatusList: map[int]int{0: common.ChannelStatusManuallyDisabled}}, HeaderOverride: new(`{"X-Platform-Secret":"irrelevant-platform-value"}`)}
	require.NoError(t, db.Create(&channel).Error)
	request := func(owner int, channelID int, channelType int, url, key string) (int, string) {
		body := fmt.Sprintf(`{"channel_id":%d,"type":%d,"base_url":%q,"key":%q,"header_override":"ignored","proxy":"ignored"}`, channelID, channelType, url, key)
		reply := ownedConfigRequest(router, http.MethodPost, "/fetch_models", owner, body)
		return reply.Code, reply.Body.String()
	}
	status, response := request(21, channel.Id, 1, "https://1.1.1.1:443/one/", "")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, response, `"data":["ordinary-model","second-candidate"]`)
	require.NotContains(t, response, "fixture-saved-allowed")
	require.Len(t, outbound, 1)

	t.Run("another owner is not found", func(t *testing.T) {
		status, response := request(22, channel.Id, 1, "https://1.1.1.1/one", "fixture-different")
		assert.Equal(t, http.StatusNotFound, status)
		assert.NotContains(t, response, "fixture-saved")
	})
	for _, candidate := range []struct {
		typeID int
		url    string
		key    string
	}{
		{1, "https://1.1.1.1/two", ""},
		{1, "https://1.1.1.1/two", "fresh-first\nfixture-saved-allowed"},
		{1, "https://8.8.8.8/one", ""},
		{constant.ChannelTypeNewAPI, "https://1.1.1.1/one", ""},
		{1, "https://127.0.0.1/one", "fixture-different"},
		{1, "http://1.1.1.1/one", "fixture-different"},
		{1, "https://user:password@1.1.1.1/one", "fixture-different"},
		{constant.ChannelTypeOllama, "https://1.1.1.1/one", "fixture-different"},
	} {
		_, response := request(21, channel.Id, candidate.typeID, candidate.url, candidate.key)
		require.Contains(t, response, `"success":false`)
	}
	require.Len(t, outbound, 1)
	_, response = request(21, channel.Id, 1, "https://1.1.1.1/two", "fresh-candidate\nsecond-candidate")
	require.Contains(t, response, `"data":["ordinary-model"]`)
	_, response = request(21, 0, 1, "https://1.1.1.1/preview", "fresh-unsaved")
	require.Contains(t, response, `"success":true`)
	require.Equal(t, []string{"/one/v1/models:Bearer fixture-saved-allowed", "/two/v1/models:Bearer fresh-candidate", "/preview/v1/models:Bearer fresh-unsaved"}, outbound)
	var persisted model.Channel
	require.NoError(t, db.First(&persisted, channel.Id).Error)
	assert.Equal(t, channel.GetBaseURL(), persisted.GetBaseURL())
	assert.Equal(t, channel.Key, persisted.Key)
	assert.Equal(t, channel.Models, persisted.Models)
	assert.True(t, persisted.PlatformBlocked, "read-only discovery must not resume a channel")
	assert.Zero(t, persisted.ChannelInfo.MultiKeyPollingIndex)
}

func TestOwnedModelDiscoveryReadsFullInventory(t *testing.T) {
	page := 0
	_, router := ownedConfigFixture(t, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		if page != 0 {
			require.Equal(t, fmt.Sprint(page), req.URL.Query().Get("after_id"))
		}
		page++
		require.LessOrEqual(t, page, 9)
		names := make([]map[string]string, 120)
		for i := range names {
			names[i] = map[string]string{"id": fmt.Sprintf("model-%d-%d", page, i)}
		}
		payload, err := common.Marshal(map[string]any{"data": names, "has_more": page < 9, "last_id": fmt.Sprint(page)})
		require.NoError(t, err)
		return probeTestReply(200, string(payload)), nil
	}))
	response := ownedConfigRequest(router, http.MethodPost, "/fetch_models", 21, `{"type":14,"base_url":"https://1.1.1.1/claude","key":"fixture-claude-key"}`)
	var result struct {
		Data []string `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	require.Len(t, result.Data, 1080)
	assert.Equal(t, "model-9-119", result.Data[1079])
}

func TestOwnedModelDiscoveryProtocolPaginationAndRedirects(t *testing.T) {
	t.Setenv("OWNED_CHANNEL_PROBES_PER_MINUTE", "1000")
	t.Setenv("OWNED_CHANNEL_PROBE_REQUESTS_PER_OWNER_MINUTE", "1000")
	var calls int
	_, router := ownedConfigFixture(t, probeTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		switch req.URL.Path {
		case "/claude/v1/models":
			require.Equal(t, "fixture-claude-key", req.Header.Get("x-api-key"))
			if req.URL.Query().Get("after_id") == "" {
				return probeTestReply(200, `{"data":[{"id":"claude-a"}],"has_more":true,"last_id":"claude /a"}`), nil
			}
			require.Equal(t, "claude /a", req.URL.Query().Get("after_id"))
			return probeTestReply(200, `{"data":[{"id":"claude-b"}]}`), nil
		case "/gemini/v1beta/models":
			require.Equal(t, "fixture-gemini-key", req.Header.Get("x-goog-api-key"))
			if req.URL.Query().Get("pageToken") == "" {
				return probeTestReply(200, `{"models":[{"name":"models/gemini-a"}],"nextPageToken":"token&fixture=unsafe"}`), nil
			}
			require.Equal(t, "token&fixture=unsafe", req.URL.Query().Get("pageToken"))
			require.Empty(t, req.URL.Query().Get("fixture"))
			return probeTestReply(200, `{"models":[{"name":"models/gemini-b"}]}`), nil
		case "/redirect/v1/models":
			response := probeTestReply(302, `{"error":"fixture-private-redirect"}`)
			response.Header.Set("Location", "https://1.1.1.1/other")
			return response, nil
		default:
			return nil, fmt.Errorf("unexpected outbound path: %s", req.URL.Path)
		}
	}))
	claude := ownedConfigRequest(router, http.MethodPost, "/fetch_models", 21, `{"type":14,"base_url":"https://1.1.1.1/claude","key":"fixture-claude-key"}`)
	require.Contains(t, claude.Body.String(), `"data":["claude-a","claude-b"]`)
	gemini := ownedConfigRequest(router, http.MethodPost, "/fetch_models", 21, `{"type":24,"base_url":"https://1.1.1.1/gemini","key":"fixture-gemini-key"}`)
	require.Contains(t, gemini.Body.String(), `"data":["gemini-a","gemini-b"]`)
	redirect := ownedConfigRequest(router, http.MethodPost, "/fetch_models", 21, `{"type":1,"base_url":"https://1.1.1.1/redirect","key":"fixture-private-redirect"}`)
	require.Contains(t, redirect.Body.String(), `"success":false`)
	require.NotContains(t, redirect.Body.String(), "fixture-private-redirect")
	require.Equal(t, 5, calls)
}
