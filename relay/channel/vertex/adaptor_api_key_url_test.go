package vertex

import (
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetRequestURLWithAPIKey(t *testing.T) {
	tests := []struct {
		name      string
		projectID string
		region    string
		stream    bool
		want      string
	}{
		{
			name:      "project ID keeps the global region",
			projectID: "my-project",
			region:    `{"default":"global"}`,
			want:      "https://aiplatform.googleapis.com/v1/projects/my-project/locations/global/publishers/google/models/gemini-4-argon:generateContent?key=test-key",
		},
		{
			name:      "project ID keeps a regional endpoint when streaming",
			projectID: "my-project",
			region:    `{"default":"us-central1"}`,
			stream:    true,
			want:      "https://us-central1-aiplatform.googleapis.com/v1/projects/my-project/locations/us-central1/publishers/google/models/gemini-4-argon:streamGenerateContent?alt=sse&key=test-key",
		},
		{
			name:   "model override selects the correct region",
			region: `{"default":"global","gemini-4-argon":"eu"}`,
			want:   "https://aiplatform.eu.rep.googleapis.com/v1/publishers/google/models/gemini-4-argon:generateContent?key=test-key",
		},
		{
			name:   "single region remains valid",
			region: "us-central1",
			want:   "https://us-central1-aiplatform.googleapis.com/v1/publishers/google/models/gemini-4-argon:generateContent?key=test-key",
		},
		{
			name:   "no project ID keeps the express-mode URL",
			region: `{"default":"global"}`,
			want:   "https://aiplatform.googleapis.com/v1/publishers/google/models/gemini-4-argon:generateContent?key=test-key",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{
				IsStream:        tt.stream,
				OriginModelName: "gemini-4-argon",
				ChannelMeta: &relaycommon.ChannelMeta{
					ApiVersion:        tt.region,
					ApiKey:            "test-key",
					UpstreamModelName: "gemini-4-argon",
					ChannelOtherSettings: dto.ChannelOtherSettings{
						VertexKeyType:   dto.VertexKeyTypeAPIKey,
						VertexProjectID: tt.projectID,
					},
				},
			}
			adaptor := &Adaptor{}
			adaptor.Init(info)

			got, err := adaptor.GetRequestURL(info)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestVertexImagenBilledCount(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, allFiltered := range []bool{false, true} {
			body := `{"predictions":[{"bytesBase64Encoded":"data"},{"raiFilteredReason":"safety"},{"mimeType":"image/png"}]}`
			if allFiltered {
				body = `{"predictions":[{"raiFilteredReason":"safety"}]}`
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/images", nil)
			info := &relaycommon.RelayInfo{IsStream: stream, RelayFormat: types.RelayFormatOpenAI, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "imagen-4.0"}}
			info.PriceData.UsePrice = true
			info.PriceData.AddOtherRatio("n", 3)
			resp := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
			usage, err := (&Adaptor{RequestMode: RequestModeGemini}).DoResponse(c, resp, info)
			if allFiltered {
				require.NotNil(t, err)
				require.True(t, types.IsSkipRetryError(err))
				require.False(t, c.Writer.Written())
				continue
			}
			require.Nil(t, err)
			require.Equal(t, 258, usage.(*dto.Usage).TotalTokens)
			require.Equal(t, 1.0, info.PriceData.OtherRatios()["n"])
			require.Contains(t, rec.Body.String(), "b64_json")
		}
	}
}

func TestVertexRejectsInvalidSavedRegionBeforeUsingCredentials(t *testing.T) {
	require.Empty(t, BuildAPIBaseURL("", DefaultAPIVersion, "project", "invalid.region"))
	require.Empty(t, BuildGoogleModelURL("", DefaultAPIVersion, "project", "bad/region", "demo", "generateContent"))
	require.Empty(t, BuildOpenSourceChatCompletionsURL("https://custom.example", "project", "bad/region"))
	for _, raw := range []string{"not.a.region", `{"default":"bad/region"}`, `{"default":"global","demo":42}`, `{"default":"global","demo":null}`, `{"default":`} {
		t.Run(raw, func(t *testing.T) {
			info := &relaycommon.RelayInfo{
				OriginModelName: "demo",
				ChannelMeta: &relaycommon.ChannelMeta{
					ApiVersion: raw, ApiKey: "test-secret", UpstreamModelName: "demo",
					ChannelOtherSettings: dto.ChannelOtherSettings{VertexKeyType: dto.VertexKeyTypeAPIKey},
				},
			}
			a := &Adaptor{RequestMode: RequestModeGemini}
			got, err := a.GetRequestURL(info)
			require.Error(t, err)
			require.Empty(t, got)
			require.NotContains(t, err.Error(), info.ApiKey)
		})
	}
}
