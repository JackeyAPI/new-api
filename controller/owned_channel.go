package controller

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type ownedChannelSummary struct {
	BaseURL         string `json:"base_url" gorm:"column:base_url"`
	PlatformBlocked bool   `json:"platform_blocked"`
	Id              int    `json:"id"`
	Name            string `json:"name"`
	Type            int    `json:"type"`
	Status          int    `json:"status"`
	Models          string `json:"models"`
	Remark          string `json:"remark"`
}

func GetOwnedChannels(c *gin.Context) {
	page := ownedChannelPage(c)
	channels := make([]ownedChannelSummary, 0)
	query := model.DB.WithContext(c.Request.Context()).Model(&model.Channel{}).
		Where("owner_user_id = ?", c.GetInt("id"))
	if name := strings.TrimSpace(c.Query("name")); name != "" {
		escaped := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(name)
		query = query.Where("name LIKE ? ESCAPE '!'", "%"+escaped+"%")
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if err := query.Select("id", "name", "type", "status", "models", "remark", "base_url", "platform_blocked").
		Order("id desc").Offset(page.GetStartIdx()).Limit(page.GetPageSize()).Find(&channels).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	for i := range channels {
		if _, err := service.OwnedChannelOrigin(channels[i].BaseURL); err != nil {
			channels[i].BaseURL = ""
		}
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
