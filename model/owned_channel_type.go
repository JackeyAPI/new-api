package model

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
)

func (channel *Channel) SupportsOwnedChannelAPIKeys() bool {
	switch channel.Type {
	case constant.ChannelTypeOpenAI, constant.ChannelTypeAnthropic, constant.ChannelTypeGemini,
		constant.ChannelTypeDeepSeek, constant.ChannelTypeSub2API, constant.ChannelTypeNewAPI,
		constant.ChannelTypeAdvancedCustom, constant.ChannelTypeAzure, constant.ChannelTypeAws, constant.ChannelTypeVertexAi:
		return true
	}
	return false
}

// CanUseTaskCredential prevents a stored task token or request from following a
// change of upstream. Older owned tasks lacking origin evidence fail closed.
func (channel *Channel) CanUseTaskCredential(task *Task) bool {
	if channel.OwnerUserID == 0 {
		return true
	}
	if task == nil || channel.Status != common.ChannelStatusEnabled || !channel.SupportsOwnedChannelAPIKeys() || task.PrivateData.OwnedChannelType != channel.Type {
		return false
	}
	origin, err := common.OwnedChannelOrigin(channel.GetBaseURL())
	return err == nil && task.PrivateData.OwnedChannelOrigin == origin
}
