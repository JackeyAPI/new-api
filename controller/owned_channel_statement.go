package controller

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func GetOwnedChannelStatement(c *gin.Context) {
	if id, ok := ownedChannelID(c); ok {
		channelUsageStatement(c, id)
	}
}

func GetPlatformChannelStatement(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
		return
	}
	err = model.DB.WithContext(c.Request.Context()).Model(&model.Channel{}).Select("id").
		Where("id = ? AND owner_user_id > 0", id).Take(&model.Channel{}).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
		return
	}
	if err != nil {
		common.ApiErrorT(c, "Failed to query logs")
		return
	}
	channelUsageStatement(c, id)
}

func channelUsageStatement(c *gin.Context, id int) {
	month, err := time.Parse("2006-01", c.Query("month"))
	if err != nil || month.Year() < 1970 || month.After(time.Now()) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	start := month.Unix()
	end := min(month.AddDate(0, 1, 0).Unix(), time.Now().Unix()+1)
	cursor, until := start, end
	if raw, present := c.GetQuery("cursor"); present {
		cursor, err = strconv.ParseInt(raw, 10, 64)
		if err != nil {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		until, err = strconv.ParseInt(c.Query("until"), 10, 64)
		if err != nil || cursor < start || until > end || cursor >= until {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
	}
	batch := 0
	if raw, ok := c.GetQuery("batch_size"); ok {
		batch, err = strconv.Atoi(raw)
		if err != nil || batch <= 0 {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	lines, err := model.ChannelUsageStatementPage(ctx, id, cursor, until, batch)
	if errors.Is(err, model.ErrStatementBatch) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if errors.Is(err, model.ErrStatementBusy) {
		c.Header("Retry-After", "5")
		common.ApiErrorStatus(c, http.StatusTooManyRequests, common.NewMessage("Too many requests"))
		return
	}
	if err != nil {
		common.ApiErrorT(c, "Failed to query logs")
		return
	}
	common.ApiSuccess(c, lines)
}
