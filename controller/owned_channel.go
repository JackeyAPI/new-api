package controller

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type ownedChannelSummary struct {
	Id     int    `json:"id"`
	Name   string `json:"name"`
	Type   int    `json:"type"`
	Status int    `json:"status"`
	Models string `json:"models"`
	Remark string `json:"remark"`
}

func GetOwnedChannels(c *gin.Context) {
	page := ownedChannelPage(c)
	channels := make([]ownedChannelSummary, 0)
	query := model.DB.WithContext(c.Request.Context()).Model(&model.Channel{}).
		Where("owner_user_id = ?", c.GetInt("id"))
	var total int64
	if err := query.Count(&total).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if err := query.Select("id", "name", "type", "status", "models", "remark").
		Order("id desc").Offset(page.GetStartIdx()).Limit(page.GetPageSize()).Find(&channels).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	page.SetTotal(int(total))
	page.SetItems(channels)
	common.ApiSuccess(c, page)
}

func ownedChannelPage(c *gin.Context) *common.PageInfo {
	page := common.GetPageQuery(c)
	page.PageSize = max(1, page.PageSize)
	page.Page = min(max(1, page.Page), math.MaxInt/page.PageSize)
	return page
}

func CreateOwnedChannel(c *gin.Context) {
	var request struct {
		Name string `json:"name"`
		Keys string `json:"keys"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	name := strings.TrimSpace(request.Name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	keys, err := parseOwnedChannelKeys(request.Keys)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	// A partner registers credentials while the platform sets the upstream,
	// models and route. A new channel cannot receive traffic until enabled.
	channel := model.Channel{
		OwnerUserID: c.GetInt("id"), Name: name, Type: constant.ChannelTypeOpenAI,
		Status: common.ChannelStatusManuallyDisabled, CreatedTime: common.GetTimestamp(),
	}
	setOwnedChannelKeys(&channel, nil, keys)
	channels := []model.Channel{channel}
	if err := model.BatchInsertChannels(channels); err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	id := channels[0].Id
	recordManageAudit(c, "channel.create", map[string]any{"id": id, "name": name, "type": channel.Type, "count": 1})
	common.ApiSuccess(c, gin.H{"id": id})
}

func ownedChannelID(c *gin.Context) (int, bool) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
		return 0, false
	}
	err = model.DB.WithContext(c.Request.Context()).Model(&model.Channel{}).
		Select("id").Where("id = ? AND owner_user_id = ?", id, c.GetInt("id")).
		Take(&model.Channel{}).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
		return 0, false
	}
	if err != nil {
		common.ApiError(c, err)
		return 0, false
	}
	return id, true
}

type ownedChannelConsumption struct {
	CreatedAt        int64  `json:"created_at"`
	ModelName        string `json:"model_name"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	Quota            int    `json:"quota"`
}

func GetOwnedChannelConsumption(c *gin.Context) {
	id, ok := ownedChannelID(c)
	if !ok {
		return
	}
	startTimestamp, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	startTimestamp, err := limitLogTimeRange(startTimestamp, endTimestamp)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	// Channel owners see billing fields only, regardless of who called a model.
	// Keep private log fields out of both the filters and the response.
	filter := model.LogFilter{
		Type: model.LogTypeConsume, Channel: id, ModelName: c.Query("model_name"),
		StartTimestamp: startTimestamp, EndTimestamp: endTimestamp,
	}
	page := ownedChannelPage(c)
	logs, total, err := model.GetAllLogs(filter, page.GetStartIdx(), page.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	consumption := make([]ownedChannelConsumption, 0, len(logs))
	for _, log := range logs {
		consumption = append(consumption, ownedChannelConsumption{
			CreatedAt: log.CreatedAt, ModelName: log.ModelName, PromptTokens: log.PromptTokens,
			CompletionTokens: log.CompletionTokens, Quota: log.Quota,
		})
	}
	page.SetTotal(int(total))
	page.SetItems(consumption)
	common.ApiSuccess(c, page)
}

func PauseOwnedChannel(c *gin.Context) {
	id, ok := ownedChannelID(c)
	if !ok {
		return
	}
	pollingLock := model.GetChannelPollingLock(id)
	pollingLock.Lock()
	defer pollingLock.Unlock()
	_, err := model.UpdateChannelLocked(id, func(channel *model.Channel) error {
		if channel.OwnerUserID != c.GetInt("id") {
			return gorm.ErrRecordNotFound
		}
		channel.Status = common.ChannelStatusManuallyDisabled
		info := channel.GetOtherInfo()
		info["status_reason"] = "manual operation"
		info["status_time"] = common.GetTimestamp()
		channel.SetOtherInfo(info)
		return nil
	})
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	model.InitChannelCache()
	closeActiveChannelWebSockets([]int{id})
	recordManageAudit(c, "channel.status_update", map[string]any{"id": id, "status": common.ChannelStatusManuallyDisabled})
	common.ApiSuccess(c, nil)
}
