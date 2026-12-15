package controller

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAstraRecoveryProbeRejectsOtherRequestModes(t *testing.T) {
	for _, query := range []string{
		"model=gpt-6.2-sol&endpoint_type=openai-response&stream=true&require_completed=true",
		"model=gpt-6.2-astra&endpoint_type=openai&stream=true&require_completed=true",
		"model=gpt-6.2-astra&endpoint_type=openai-response&stream=false&require_completed=true",
		"model=gpt-6.2-astra&endpoint_type=openai-response&stream=true&require_completed=",
		"require_completed=1",
		"require_completed=false&require_completed=true",
		"model=gpt-6.2-astra&endpoint_type=openai-response&stream=true&require_completed=true&require_completed=false",
	} {
		t.Run(query, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest(http.MethodGet, "/api/channel/test/1?"+query, nil)
			ctx.AddParam("id", "1")
			TestChannel(ctx)

			var response struct {
				Success   *bool `json:"success"`
				Completed *bool `json:"completed"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			require.NotNil(t, response.Success)
			require.False(t, *response.Success)
			require.Nil(t, response.Completed)
		})
	}
}

func TestAstraRecoveryProbeRequiresCompletedTextStream(t *testing.T) {
	const (
		created = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\"}}\n\n"
		text    = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Hello!\"}\n\n"
		ended   = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
		done    = "data: [DONE]\n\n"
	)
	for _, tc := range []struct {
		name string
		body string
		fail string
	}{
		{"visible delta and completed", created + text + ended, ""},
		{"visible terminal output", "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"Hello!\"}]}]}}\n\n", ""},
		{"done marker after completion", created + text + ended + done, ""},
		{"creation and EOF", created, "lacked a completed response"},
		{"text and done marker only", created + text + done, "lacked a completed response"},
		{"empty completion", created + ended, "lacked a completed response with visible text"},
		{"nested stream limit", created + text + "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"rate_limit_exceeded\"}}}\n\n", "rate_limit_exceeded"},
		{"top-level stream error", created + "data: {\"type\":\"error\",\"error\":{\"code\":\"deployment_not_found\"}}\n\n", "deployment_not_found"},
		{"incomplete after text", created + text + "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\"}}\n\n", "did not complete"},
		{"done before end", created + text + done + ended, "invalid Astra Responses test stream event"},
		{"output beyond original log bound", strings.Repeat(created, 150) + text + ended, ""},
		{"body beyond probe limit", strings.Repeat(" ", maxAstraTestBodyBytes+1) + text + ended, "exceeded the test limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := readTestResponseBody(io.NopCloser(strings.NewReader(tc.body)), true, true)
			require.NoError(t, err)
			err = validateAstraTestCompletion(body)
			if tc.fail != "" {
				require.ErrorContains(t, err, tc.fail)
				return
			}
			require.NoError(t, err)
		})
	}
}
