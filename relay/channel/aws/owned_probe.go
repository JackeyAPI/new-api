package aws

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/gin-gonic/gin"
)

// ProbeMessages calls the same Bedrock API, model IDs and authentication as the
// relay without invoking its billing, response forwarding or retry behavior.
func (a *Adaptor) ProbeMessages(c *gin.Context, info *relaycommon.RelayInfo, client *http.Client, message *dto.ClaudeRequest) ([]byte, bool, int, error) {
	payload, err := common.Marshal(message)
	if err != nil {
		return nil, false, 0, err
	}
	if info.ChannelOtherSettings.AwsApiType == dto.AwsApiTypeMantle {
		req, err := a.newMantleRequest(c, info, bytes.NewReader(payload))
		if err != nil {
			return nil, false, 0, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, false, 0, err
		}
		defer resp.Body.Close()
		const maxBody = 256 << 10
		if resp.StatusCode != http.StatusOK {
			return nil, false, resp.StatusCode, nil
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		if len(data) > maxBody {
			return nil, false, 0, errors.New("Bedrock probe response is too large")
		}
		return data, false, resp.StatusCode, err
	}

	bounded := *client
	bounded.Transport = bedrockProbeTransport{client.Transport}
	sdk, err := newAWSRuntimeClient(info.ApiKey, &bounded, func(options *bedrockruntime.Options) {
		options.Retryer = aws.NopRetryer{}
	})
	if err != nil {
		return nil, false, 0, err
	}
	modelID := effectiveAwsModelID(info.UpstreamModelName, sdk.Options().Region)
	nova := isNovaModel(modelID)
	if nova {
		outputLimit := 16
		if message.MaxTokens != nil {
			outputLimit = int(min(*message.MaxTokens, 16))
		}
		payload, err = common.Marshal(NovaRequest{
			SchemaVersion:   "messages-v1",
			Messages:        []NovaMessage{{Role: "user", Content: []NovaContent{{Text: "Hi"}}}},
			InferenceConfig: &NovaInferenceConfig{MaxTokens: outputLimit},
		})
	} else {
		var request AwsClaudeRequest
		if err := common.Unmarshal(payload, &request); err != nil {
			return nil, false, 0, err
		}
		request.AnthropicVersion = "bedrock-2023-05-31"
		payload, err = common.Marshal(request)
	}
	if err != nil {
		return nil, false, 0, err
	}
	result, err := sdk.InvokeModel(c.Request.Context(), &bedrockruntime.InvokeModelInput{
		ModelId: aws.String(modelID), Accept: aws.String("application/json"),
		ContentType: aws.String("application/json"), Body: payload,
	})
	if err != nil {
		return nil, nova, getAwsErrorStatusCode(err), err
	}
	return result.Body, nova, http.StatusOK, nil
}

type bedrockProbeTransport struct{ http.RoundTripper }

func (tr bedrockProbeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := tr.RoundTripper.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	const maxBody = 256 << 10
	body, readError := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	resp.Body.Close()
	if readError != nil || len(body) > maxBody {
		return nil, errors.New("Bedrock probe response could not be read")
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}
