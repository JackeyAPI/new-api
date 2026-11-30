package helper

import (
	"errors"
	"fmt"

	rootcommon "github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	hostreasoning "github.com/QuantumNous/new-api/setting/reasoning"
	"github.com/gin-gonic/gin"
)

func ModelMappedHelper(c *gin.Context, info *relaycommon.RelayInfo, request dto.Request) error {
	if info.ChannelMeta == nil {
		info.ChannelMeta = &relaycommon.ChannelMeta{}
	}

	// map model name
	modelMapping := c.GetString("model_mapping")
	if modelMapping != "" && modelMapping != "{}" {
		modelMap := make(map[string]string)
		err := rootcommon.Unmarshal([]byte(modelMapping), &modelMap)
		if err != nil {
			return fmt.Errorf("unmarshal_model_mapping_failed")
		}

		currentModel, directSelfMap, err := ResolveChannelModel(modelMap, info.OriginModelName)
		if err != nil {
			return err
		}
		if directSelfMap {
			info.IsModelMapped = false
			return nil
		}
		if currentModel != info.OriginModelName {
			info.IsModelMapped = true
		}
		if info.IsModelMapped {
			info.UpstreamModelName = currentModel
		}
	}

	if request != nil {
		request.SetModelName(info.UpstreamModelName)
	}
	return nil
}

// ResolveChannelModel follows one channel's mapping to the upstream name, including
// reasoning aliases. A direct self-map preserves the relay's request passthrough.
func ResolveChannelModel(mapping map[string]string, origin string) (string, bool, error) {
	current := origin
	visited := map[string]bool{origin: true}
	for {
		target := mapping[current]
		if target == "" {
			target = mapping[hostreasoning.BaseModelName(current)]
		}
		if target == "" {
			return current, false, nil
		}
		if target == current {
			return current, current == origin, nil
		}
		if visited[target] {
			return "", false, errors.New("model_mapping_contains_cycle")
		}
		visited[target] = true
		current = target
	}
}
