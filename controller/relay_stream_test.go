package controller

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRelayAzureGPT62Astra(t *testing.T) {
	const (
		modelName    = "gpt-6.2-astra"
		deployment   = "east-prod-astra"
		azureKey     = "local-test-azure-key"
		apiVersion   = "2025-04-01-preview"
		azureBaseURL = "https://azure-astra.example.test"
		privateInput = "private customer prompt"
		privateError = "sensitive upstream detail"
		azureTraceID = "49b52fcc-b49c-4890-9394-ab6aca55f707"
		responseID   = "resp_failed"
		failedEvent  = `{"type":"response.failed","response":{"id":"` + responseID + `","status":"failed","usage":null,"error":{"code":"rate_limit_exceeded","type":"rate_limit_error","message":"` + privateError + `"}}}`
	)
	user, token := setupResponsesWSRequestTest(t)
	previousEstimation := operation_setting.GPTTokenEstimationMode()
	require.NoError(t, operation_setting.ApplyGPTTokenEstimation("exact"))
	t.Cleanup(func() { require.NoError(t, operation_setting.ApplyGPTTokenEstimation(string(previousEstimation))) })
	previousBatch, previousLogs, previousDebug := common.BatchUpdateEnabled, common.LogConsumeEnabled, common.DebugEnabled
	common.BatchUpdateEnabled, common.LogConsumeEnabled, common.DebugEnabled = false, true, false
	previousTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	settings := model_setting.GetGlobalSettings()
	previousPassThrough := settings.PassThroughRequestEnabled
	settings.PassThroughRequestEnabled = false
	t.Cleanup(func() {
		common.BatchUpdateEnabled, common.LogConsumeEnabled, common.DebugEnabled = previousBatch, previousLogs, previousDebug
		constant.StreamingTimeout = previousTimeout
		settings.PassThroughRequestEnabled = previousPassThrough
	})
	client, err := service.GetHttpClientWithProxy("")
	require.NoError(t, err)
	previousTransport := client.Transport
	t.Cleanup(func() { client.Transport = previousTransport })
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Ability{}))
	require.NoError(t, model.LOG_DB.AutoMigrate(&model.Log{}))
	t.Cleanup(func() { require.NoError(t, model.LOG_DB.Where("token_id = ?", token.Id).Delete(&model.Log{}).Error) })
	require.NoError(t, model.DB.Model(user).Updates(map[string]any{"quota": 100000, "setting": `{"billing_preference":"wallet_only"}`}).Error)
	require.NoError(t, model.DB.Model(token).Update("remain_quota", 100000).Error)

	for _, test := range []struct {
		name         string
		path         string
		format       types.RelayFormat
		incoming     string
		upstreamPath string
		version      string
		wantBody     string
		reply        string
		outputPath   string
		errorCode    string
		errorType    string
		review       string
	}{
		{
			name:         "chat uses new token limit and Azure deployment URL",
			path:         "/v1/chat/completions",
			format:       types.RelayFormatOpenAI,
			incoming:     `{"model":"gpt-6.2-astra","messages":[{"role":"system","content":"Be brief"},{"role":"user","content":"Hi"}],"max_tokens":128,"max_completion_tokens":64,"temperature":0.2,"reasoning_effort":"high"}`,
			upstreamPath: "/openai/deployments/" + deployment + "/chat/completions",
			version:      apiVersion,
			wantBody:     `{"model":"east-prod-astra","messages":[{"role":"developer","content":"Answer in English.\nBe brief"},{"role":"user","content":"Hi"}],"max_completion_tokens":64,"reasoning_effort":"high"}`,
			reply:        `{"id":"chatcmpl-local","object":"chat.completion","model":"east-prod-astra","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`,
			outputPath:   "choices.0.message.content",
		},
		{
			name:         "native Responses uses its own token limit and Azure URL",
			path:         "/v1/responses",
			format:       types.RelayFormatOpenAIResponses,
			incoming:     `{"model":"gpt-6.2-astra","input":"Hi","max_output_tokens":64}`,
			upstreamPath: "/openai/v1/responses",
			version:      "preview",
			wantBody:     `{"model":"east-prod-astra","input":"Hi","max_output_tokens":64}`,
			reply:        `{"id":"resp_local","object":"response","model":"east-prod-astra","status":"completed","output":[{"id":"msg_local","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hello","annotations":[]}]}],"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}`,
			outputPath:   "output.0.content.0.text",
		},
		{
			name:         "native Responses with absent usage settles visible output",
			path:         "/v1/responses",
			format:       types.RelayFormatOpenAIResponses,
			incoming:     `{"model":"gpt-6.2-astra","input":"Hi"}`,
			upstreamPath: "/openai/v1/responses",
			version:      "preview",
			wantBody:     `{"model":"east-prod-astra","input":"Hi"}`,
			reply:        `{"id":"resp_review","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}]}`,
			review:       "missing_usage",
		},
		{
			name:         "created only then upstream EOF releases reservation with evidence",
			path:         "/v1/responses",
			format:       types.RelayFormatOpenAIResponses,
			incoming:     `{"model":"gpt-6.2-astra","input":"Hi","stream":true}`,
			upstreamPath: "/openai/v1/responses",
			version:      "preview",
			wantBody:     `{"model":"east-prod-astra","input":"Hi","stream":true}`,
			reply:        "data: " + `{"type":"response.created","response":{"id":"resp_review","status":"in_progress"}}` + "\n\n",
			review:       "upstream_empty",
		},
		{
			name:         "incomplete Responses records reason and real upstream output",
			path:         "/v1/responses",
			format:       types.RelayFormatOpenAIResponses,
			incoming:     `{"model":"gpt-6.2-astra","input":"` + privateInput + `","max_output_tokens":64}`,
			upstreamPath: "/openai/v1/responses",
			version:      "preview",
			wantBody:     `{"model":"east-prod-astra","input":"` + privateInput + `","max_output_tokens":64}`,
			reply:        `{"id":"resp_filter","object":"response","model":"east-prod-astra","status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[],"usage":{"input_tokens":5,"output_tokens":11,"total_tokens":16,"input_tokens_details":{"cached_tokens":0}}}`,
		},
		{
			name:         "native Responses preserves privacy and logs SSE failure diagnostics",
			path:         "/v1/responses",
			format:       types.RelayFormatOpenAIResponses,
			incoming:     `{"model":"gpt-6.2-astra","input":"` + privateInput + `","max_output_tokens":64,"stream":true}`,
			upstreamPath: "/openai/v1/responses",
			version:      "preview",
			wantBody:     `{"model":"east-prod-astra","input":"` + privateInput + `","max_output_tokens":64,"stream":true}`,
			reply:        "data: " + failedEvent + "\n\n",
			errorCode:    "rate_limit_exceeded",
			errorType:    "rate_limit_error",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stderr *os.File
			if test.errorCode != "" {
				logFile, err := os.CreateTemp(t.TempDir(), "azure-stream-")
				require.NoError(t, err)
				stderr = logFile
				common.LogWriterMu.Lock()
				previousWriter := gin.DefaultErrorWriter
				gin.DefaultErrorWriter = stderr
				common.LogWriterMu.Unlock()
				t.Cleanup(func() {
					common.LogWriterMu.Lock()
					gin.DefaultErrorWriter = previousWriter
					common.LogWriterMu.Unlock()
					require.NoError(t, stderr.Close())
				})
			}
			calls := 0
			client.Transport = probeTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				assert.Equal(t, http.MethodPost, req.Method)
				assert.Equal(t, "azure-astra.example.test", req.URL.Host)
				assert.Equal(t, test.upstreamPath, req.URL.Path)
				assert.Equal(t, test.version, req.URL.Query().Get("api-version"))
				assert.Equal(t, azureKey, req.Header.Get("api-key"))
				body, err := io.ReadAll(req.Body)
				if assert.NoError(t, err) {
					assert.JSONEq(t, test.wantBody, string(body))
				}
				upstream := probeTestReply(http.StatusOK, test.reply)
				if test.errorCode != "" || test.review == "upstream_empty" {
					upstream.Header.Set("Content-Type", "text/event-stream")
				}
				if test.errorCode != "" || test.review != "" {
					upstream.Header.Set("apim-request-id", azureTraceID)
				}
				return upstream, nil
			})

			mapping, err := common.Marshal(map[string]string{modelName: deployment})
			require.NoError(t, err)
			azure := &model.Channel{
				Name: "local Azure Astra", Type: constant.ChannelTypeAzure,
				Key: azureKey, BaseURL: new(azureBaseURL), Other: apiVersion,
				Models: modelName, Group: "default", ModelMapping: new(string(mapping)),
				Status: common.ChannelStatusEnabled,
			}
			azure.SetSetting(dto.ChannelSettings{SystemPrompt: "Answer in English.", SystemPromptOverride: true})
			require.NoError(t, model.DB.Create(azure).Error)
			ability := &model.Ability{ChannelId: azure.Id, Model: modelName, Group: azure.Group, Enabled: true}
			require.NoError(t, model.DB.Create(ability).Error)
			t.Cleanup(func() {
				require.NoError(t, model.DB.Delete(ability).Error)
				require.NoError(t, model.DB.Delete(azure).Error)
			})

			gateway := gin.New()
			gateway.POST(test.path, middleware.RequestId(), middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
				Relay(c, test.format)
			})
			request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.incoming))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer sk-"+token.Key)
			response := httptest.NewRecorder()
			before, err := model.GetUserQuota(user.Id, true)
			require.NoError(t, err)
			beforeToken, err := model.GetTokenById(token.Id)
			require.NoError(t, err)
			gateway.ServeHTTP(response, request)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Equal(t, 1, calls)
			var logged model.Log
			requestID := response.Header().Get(common.RequestIdKey)
			require.NotEmpty(t, requestID)
			require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", requestID, model.LogTypeConsume).Take(&logged).Error)
			if test.review != "" {
				after, err := model.GetUserQuota(user.Id, true)
				require.NoError(t, err)
				afterToken, err := model.GetTokenById(token.Id)
				require.NoError(t, err)
				assert.Equal(t, logged.Quota, before-after)
				assert.Equal(t, logged.Quota, beforeToken.RemainQuota-afterToken.RemainQuota)
				assert.Equal(t, azureTraceID, logged.UpstreamRequestId)
				assert.Equal(t, "resp_review", gjson.Get(logged.Other, "admin_info.response_id").String())
				assert.Equal(t, test.review, gjson.Get(logged.Other, "admin_info.usage_review.reason").String())
				assert.EqualValues(t, 1, gjson.Get(logged.Other, "admin_info.usage_review.prompt_estimate").Int())
				assert.Equal(t, "null", gjson.Get(logged.Other, "admin_info.upstream_usage").Raw)
				assert.NotContains(t, logged.Other, "Hello")
				if test.review == "upstream_empty" {
					assert.Zero(t, logged.PromptTokens)
					assert.Zero(t, logged.CompletionTokens)
					assert.Zero(t, logged.Quota)
					assert.Equal(t, "failed", gjson.Get(logged.Other, "stream_status.response_status").String())
					assert.Equal(t, "none", gjson.Get(logged.Other, "admin_info.usage_billing_path").String())
					assert.Contains(t, response.Body.String(), "upstream_stream_truncated")
				} else {
					assert.Equal(t, 1, logged.PromptTokens)
					assert.Equal(t, 1, logged.CompletionTokens)
					assert.Equal(t, 24, logged.Quota)
					assert.Equal(t, "local", gjson.Get(logged.Other, "admin_info.usage_billing_path").String())
					assert.Equal(t, "estimated_both", gjson.Get(logged.Other, "admin_info.usage_source").String())
					assert.JSONEq(t, test.reply, response.Body.String())
				}
				return
			}
			if test.errorCode == "" {
				assert.Equal(t, "upstream", gjson.Get(logged.Other, "admin_info.usage_source").String())
				assert.NotContains(t, logged.Other, privateInput)
				if test.outputPath == "" {
					assert.JSONEq(t, test.reply, response.Body.String())
					assert.Equal(t, 11, logged.CompletionTokens)
					assert.Equal(t, "content_filter", gjson.Get(logged.Other, "admin_info.incomplete_reason").String())
					assert.True(t, gjson.Get(logged.Other, "admin_info.content_filter").Bool())
					assert.EqualValues(t, 64, gjson.Get(logged.Other, "admin_info.max_output_tokens").Int())
					assert.False(t, gjson.Get(logged.Other, "admin_info.client_max_output_tokens").Exists())
					assert.False(t, gjson.Get(logged.Other, "admin_info.upstream_usage").Exists())
				} else {
					assert.Equal(t, "Hello", gjson.Get(response.Body.String(), test.outputPath).String())
					assert.False(t, gjson.Get(logged.Other, "admin_info.max_output_tokens").Exists())
				}
				return
			}
			assert.Contains(t, response.Body.String(), failedEvent)
			assert.True(t, logged.IsStream)
			assert.Zero(t, logged.Quota)
			assert.Equal(t, "failed", gjson.Get(logged.Other, "stream_status.response_status").String())
			assert.Equal(t, test.errorCode, gjson.Get(logged.Other, "stream_status.error_code").String())
			assert.Equal(t, test.errorType, gjson.Get(logged.Other, "stream_status.error_type").String())
			assert.Equal(t, azureTraceID, logged.UpstreamRequestId)
			assert.Equal(t, responseID, gjson.Get(logged.Other, "admin_info.response_id").String())
			assert.Equal(t, "none", gjson.Get(logged.Other, "admin_info.usage_source").String())
			assert.Equal(t, "sent", gjson.Get(logged.Other, "admin_info.request_policy.0.upstream_dispatched").String())
			assert.Equal(t, 200, int(gjson.Get(logged.Other, "admin_info.request_policy.0.upstream_http_status").Int()))
			consumeMetadata := logged.Content + logged.Other + logged.UpstreamRequestId
			for _, value := range []string{privateInput, privateError, azureKey} {
				assert.NotContains(t, consumeMetadata, value)
			}

			logOutput, err := os.ReadFile(stderr.Name())
			require.NoError(t, err)
			output := string(logOutput)
			assert.Equal(t, 1, strings.Count(output, "responses_stream_failed"))
			assert.Contains(t, output, requestID+" | responses_stream_failed")
			assert.Contains(t, output, "upstream_http_status=200")
			assert.Contains(t, output, `error_code="`+test.errorCode+`"`)
			assert.Contains(t, output, `error_type="`+test.errorType+`"`)
			assert.Contains(t, output, `upstream_request_id="`+azureTraceID+`"`)
			assert.Contains(t, output, `response_id="`+responseID+`"`)
			assert.NotContains(t, output, privateInput)
			assert.NotContains(t, output, privateError)
		})
	}
}

func TestRelayKeepAliveDuringImagePreparation(t *testing.T) {
	settings := operation_setting.GetGeneralSetting()
	previousEnabled, previousInterval := settings.PingIntervalEnabled, settings.PingIntervalSeconds
	previousCount, previousMedia := constant.CountToken, constant.GetMediaToken
	fetchSettings := system_setting.GetFetchSetting()
	previousFetchSettings := *fetchSettings
	fetchSettings.AllowPrivateIp = true
	fetchSettings.AllowedPorts = []string{"1-65535"}
	settings.PingIntervalEnabled, settings.PingIntervalSeconds = true, 1
	constant.CountToken, constant.GetMediaToken = true, true
	t.Cleanup(func() {
		settings.PingIntervalEnabled, settings.PingIntervalSeconds = previousEnabled, previousInterval
		constant.CountToken, constant.GetMediaToken = previousCount, previousMedia
		*fetchSettings = previousFetchSettings
	})
	service.InitHttpClient()

	imageRequested := make(chan struct{})
	releaseImage := make(chan struct{})
	var releaseOnce sync.Once
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(imageRequested)
		<-releaseImage
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer imageServer.Close()
	engine := gin.New()
	engine.POST("/v1/messages", func(c *gin.Context) {
		common.SetContextKey(c, constant.ContextKeyOriginalModel, "claude-sonnet-4-20250514")
		Relay(c, types.RelayFormatClaude)
	})
	gateway := httptest.NewServer(engine)
	defer gateway.Close()
	defer releaseOnce.Do(func() { close(releaseImage) })

	body := `{"model":"claude-sonnet-4-20250514","max_tokens":16,"stream":true,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"` + imageServer.URL + `"}}]}]}`
	client := &http.Client{Timeout: 4 * time.Second}
	response, err := client.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	require.NoError(t, err, "the gateway must send keepalive while its image download is blocked")
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
	reader := bufio.NewReader(response.Body)
	for range 2 {
		line, readErr := reader.ReadString('\n')
		require.NoError(t, readErr)
		require.Equal(t, ": PING\n", line)
		line, readErr = reader.ReadString('\n')
		require.NoError(t, readErr)
		require.Equal(t, "\n", line)
	}
	select {
	case <-imageRequested:
	default:
		t.Fatal("the request never reached image preparation")
	}
	releaseOnce.Do(func() { close(releaseImage) })
	remaining, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Contains(t, string(remaining), "event: error\n")
	require.Contains(t, string(remaining), `"type":"error"`)
	require.Contains(t, string(remaining), "data: ")
}

func TestRelayKeepAliveAcrossUpstreamRetries(t *testing.T) {
	settings := operation_setting.GetGeneralSetting()
	previousEnabled, previousInterval := settings.PingIntervalEnabled, settings.PingIntervalSeconds
	settings.PingIntervalEnabled, settings.PingIntervalSeconds = true, 1
	t.Cleanup(func() {
		settings.PingIntervalEnabled, settings.PingIntervalSeconds = previousEnabled, previousInterval
	})
	service.InitHttpClient()
	var attempts atomic.Int32
	retryStarted, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		close(retryStarted)
		select {
		case <-release:
			_, _ = io.WriteString(w, "data: ok\n\n")
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	engine := gin.New()
	engine.POST("/v1/messages", func(c *gin.Context) {
		stop := helper.StartStreamKeepAlive(c, 10*time.Millisecond)
		defer stop()
		if !assert.NoError(t, http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(5*time.Second))) {
			return
		}
		info := &relaycommon.RelayInfo{IsStream: true, ChannelMeta: &relaycommon.ChannelMeta{}}
		for range 2 {
			request, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, upstream.URL, strings.NewReader("{}"))
			if !assert.NoError(t, err) {
				return
			}
			response, err := channel.DoRequest(c, request, info)
			if !assert.NoError(t, err) {
				return
			}
			if response.StatusCode == http.StatusTooManyRequests {
				response.Body.Close()
				continue
			}
			_, _ = io.Copy(c.Writer, response.Body)
			response.Body.Close()
		}
	})
	gateway := httptest.NewServer(engine)
	defer gateway.Close()
	defer releaseOnce.Do(func() { close(release) })
	client := &http.Client{Timeout: 4 * time.Second}
	response, err := client.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	defer response.Body.Close()
	select {
	case <-retryStarted:
	case <-time.After(time.Second):
		t.Fatal("the upstream retry did not start")
	}
	reader := bufio.NewReader(response.Body)
	for range 2 {
		line, readErr := reader.ReadString('\n')
		require.NoError(t, readErr)
		require.Equal(t, ": PING\n", line)
		line, readErr = reader.ReadString('\n')
		require.NoError(t, readErr)
		require.Equal(t, "\n", line)
	}
	releaseOnce.Do(func() { close(release) })
	body, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Contains(t, string(body), "data: ok\n\n")
	require.Equal(t, int32(2), attempts.Load())
}

func TestRelayKeepAlivePreservesValidationErrors(t *testing.T) {
	settings := operation_setting.GetGeneralSetting()
	previousEnabled := settings.PingIntervalEnabled
	settings.PingIntervalEnabled = true
	t.Cleanup(func() { settings.PingIntervalEnabled = previousEnabled })
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-20250514","stream":true}`))
	c.Request.Header.Set("Content-Type", "application/json")
	Relay(c, types.RelayFormatClaude)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Header().Get("Content-Type"), "application/json")
	require.NotContains(t, recorder.Body.String(), ": PING")
}

func TestStreamKeepAlivePreservesFastHTTPFailures(t *testing.T) {
	settings := operation_setting.GetGeneralSetting()
	previousEnabled, previousInterval := settings.PingIntervalEnabled, settings.PingIntervalSeconds
	settings.PingIntervalEnabled, settings.PingIntervalSeconds = true, 60
	t.Cleanup(func() {
		settings.PingIntervalEnabled, settings.PingIntervalSeconds = previousEnabled, previousInterval
	})
	service.InitHttpClient()
	for _, status := range []int{http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":"request rejected"}`)
			}))
			defer upstream.Close()
			engine := gin.New()
			engine.POST("/v1/messages", func(c *gin.Context) {
				stop := helper.StartStreamKeepAlive(c, time.Minute)
				defer stop()
				request, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, upstream.URL, strings.NewReader("{}"))
				if !assert.NoError(t, err) {
					return
				}
				info := &relaycommon.RelayInfo{IsStream: true, ChannelMeta: &relaycommon.ChannelMeta{}}
				response, err := channel.DoRequest(c, request, info)
				if !assert.NoError(t, err) {
					return
				}
				defer response.Body.Close()
				body, err := io.ReadAll(response.Body)
				if assert.NoError(t, err) {
					c.Header("Content-Type", "application/json")
					c.Data(response.StatusCode, "application/json", body)
				}
			})
			gateway := httptest.NewServer(engine)
			defer gateway.Close()
			client := &http.Client{Timeout: 4 * time.Second}
			response, err := client.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader("{}"))
			require.NoError(t, err)
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.Equal(t, status, response.StatusCode)
			require.Equal(t, "application/json", response.Header.Get("Content-Type"))
			require.JSONEq(t, `{"error":"request rejected"}`, string(body))
		})
	}
}

func TestRelayKeepAliveHonorsStreamSettings(t *testing.T) {
	settings := operation_setting.GetGeneralSetting()
	previousEnabled := settings.PingIntervalEnabled
	previousCount, previousMedia, previousNonStreamMedia := constant.CountToken, constant.GetMediaToken, constant.GetMediaTokenNotStream
	constant.CountToken, constant.GetMediaToken, constant.GetMediaTokenNotStream = true, true, true
	t.Cleanup(func() {
		settings.PingIntervalEnabled = previousEnabled
		constant.CountToken, constant.GetMediaToken, constant.GetMediaTokenNotStream = previousCount, previousMedia, previousNonStreamMedia
	})
	for _, test := range []struct {
		name    string
		enabled bool
		stream  bool
	}{
		{name: "ping disabled", enabled: false, stream: true},
		{name: "non-streaming", enabled: true, stream: false},
		{name: "fast streaming failure", enabled: true, stream: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings.PingIntervalEnabled = test.enabled
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			body := `{"model":"claude-sonnet-4-20250514","max_tokens":16,"stream":` + strconv.FormatBool(test.stream) + `,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"!"}}]}]}`
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			common.SetContextKey(c, constant.ContextKeyOriginalModel, "claude-sonnet-4-20250514")
			Relay(c, types.RelayFormatClaude)
			require.Equal(t, http.StatusInternalServerError, recorder.Code)
			require.Contains(t, recorder.Header().Get("Content-Type"), "application/json")
			require.NotContains(t, recorder.Body.String(), ": PING")
			var response map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			require.Equal(t, "error", response["type"])
		})
	}
}

func TestRelayStreamErrorAfterKeepAlive(t *testing.T) {
	for _, format := range []types.RelayFormat{types.RelayFormatClaude, types.RelayFormatOpenAI} {
		t.Run(string(format), func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/stream", nil)
			helper.SetEventStreamHeaders(c)
			require.NoError(t, helper.PingData(c))
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://provider.example")
			common.SetContextKey(c, constant.ContextKeyUpstreamRequestOrigin, "https://provider.example")
			apiError := types.NewErrorWithStatusCode(errors.New("upstream rejected input at https://provider.example/v1/messages"), types.ErrorCodeBadResponseStatusCode, http.StatusBadRequest)
			writeRelayStreamError(c, format, apiError)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
			require.Contains(t, recorder.Body.String(), "upstream rejected input")
			require.NotContains(t, recorder.Body.String(), "provider.example")
			status, ok := common.GetContextKeyType[*relaycommon.StreamStatus](c, constant.ContextKeyResponseStreamStatus)
			require.True(t, ok)
			require.True(t, status.ResponseFailed(), "stream errors must not consume the successful-request rate limit")
			require.Equal(t, http.StatusBadRequest, status.OutcomeSnapshot().ErrorStatus)
			if format == types.RelayFormatClaude {
				require.Contains(t, recorder.Body.String(), "event: error\n")
			} else {
				require.Contains(t, recorder.Body.String(), "data: [DONE]")
			}
		})
	}
}

func TestStreamKeepAliveCancellation(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	requestContext, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/stream", nil).WithContext(requestContext)
	stop := helper.StartStreamKeepAlive(c, time.Hour)
	cancel()
	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("keepalive did not stop after client cancellation")
	}
	_, err := c.Writer.WriteString("data: done\n\n")
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(recorder.Body.String(), "data: done\n\n"))
}

func TestResponsesReconciliationErrorRow(t *testing.T) {
	user, token := setupResponsesWSRequestTest(t)
	require.NoError(t, model.LOG_DB.AutoMigrate(&model.Log{}))
	prev := constant.ErrorLogEnabled
	constant.ErrorLogEnabled = true
	t.Cleanup(func() {
		constant.ErrorLogEnabled = prev
		require.NoError(t, model.LOG_DB.Where("token_id = ?", token.Id).Delete(&model.Log{}).Error)
	})
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	ctx.Set("id", user.Id)
	ctx.Set("token_id", token.Id)
	raw := []byte(`{"id":"resp_fixture","usage":{"input_tokens":70,"output_tokens":11,"input_tokens_details":{"cached_tokens":50,"cache_write_tokens":5}}}`)
	var response dto.OpenAIResponsesResponse
	require.NoError(t, common.Unmarshal(raw, &response))
	info := &relaycommon.RelayInfo{}
	info.UsageEvidence.ObserveResponses(raw, false, &response)
	apiErr := types.WithOpenAIError(types.OpenAIError{Type: "server_error", Code: "server_error", Message: "fixture"}, http.StatusBadGateway)
	service.RecordRelayErrorLog(ctx, 42, apiErr, info)
	var row model.Log
	require.NoError(t, model.LOG_DB.Where("token_id = ? AND type = ?", token.Id, model.LogTypeError).First(&row).Error)
	assert.Zero(t, row.Quota)
	assert.Zero(t, row.PromptTokens)
	assert.Zero(t, row.CompletionTokens)
	assert.Equal(t, "resp_fixture", gjson.Get(row.Other, "admin_info.response_id").String())
	assert.JSONEq(t, `{"input_tokens":70,"output_tokens":11,"cached_tokens":50,"cache_write_tokens":5}`, gjson.Get(row.Other, "admin_info.upstream_usage").Raw)
}

// An interrupted buffered attempt fails before consumption settlement. Keep
// its reconciliation evidence even when general error logging is off.
func TestBufferedAttemptEvidenceSurvivesExport(t *testing.T) {
	user, token := setupResponsesWSRequestTest(t)
	require.NoError(t, model.LOG_DB.AutoMigrate(&model.Log{}))
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}))
	wasError, wasConsume := constant.ErrorLogEnabled, common.LogConsumeEnabled
	constant.ErrorLogEnabled, common.LogConsumeEnabled = false, true
	t.Cleanup(func() {
		constant.ErrorLogEnabled, common.LogConsumeEnabled = wasError, wasConsume
		require.NoError(t, model.LOG_DB.Where("token_id = ?", token.Id).Delete(&model.Log{}).Error)
	})
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Set("id", user.Id)
	ctx.Set("token_id", token.Id)
	ctx.Set(common.RequestIdKey, "req_reconcile_test")
	ctx.Set(common.UpstreamRequestIdKey, "up_reconcile_test")
	info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus()}
	info.UsageEvidence.Observed = true
	info.UsageEvidence.ResponseID = "resp_evidence"
	info.SetEstimatePromptTokens(601)
	apiErr := types.WithOpenAIError(types.OpenAIError{Type: "server_error", Code: "server_error", Message: "private upstream text"}, http.StatusBadGateway)
	service.RecordRelayErrorLog(ctx, 42, apiErr, info) // ordinary non-billing error
	info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonEOF, nil)
	p := service.StreamProgress{Frames: 1}
	p.Finish(info, false, false)
	service.RecordRelayErrorLog(ctx, 43, apiErr, info)
	var records []model.Log
	require.NoError(t, model.LOG_DB.Where("token_id = ?", token.Id).Find(&records).Error)
	require.Len(t, records, 1)
	row := records[0]
	require.Equal(t, model.LogTypeError, row.Type)
	require.Equal(t, 43, row.ChannelId)
	require.Zero(t, row.Quota)
	require.NotContains(t, row.Other+row.Content, "private upstream text")
	require.Equal(t, "upstream_empty", gjson.Get(row.Other, "admin_info.usage_review.reason").String())
	require.EqualValues(t, 601, gjson.Get(row.Other, "admin_info.usage_review.prompt_estimate").Int())
	require.Equal(t, "null", gjson.Get(row.Other, "admin_info.upstream_usage").Raw)
	admin := callLogHandler(t, ExportAllLogs, user.Id, common.RoleRootUser, "request_id=req_reconcile_test")
	require.Len(t, admin, 2)
	require.Contains(t, admin[0]["other"], "usage_review")
	require.Equal(t, "up_reconcile_test", admin[0]["upstream_request_id"])
	personal := callLogHandler(t, ExportUserLogs, user.Id, common.RoleCommonUser, "request_id=req_reconcile_test")
	require.Len(t, personal, 2)
	require.NotContains(t, personal[0]["other"], "usage_review")
	require.NotContains(t, personal[0], "upstream_request_id")
}
