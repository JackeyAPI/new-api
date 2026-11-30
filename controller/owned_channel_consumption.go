package controller

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

func GetOwnedChannelConsumption(c *gin.Context) {
	id, ok := ownedChannelID(c)
	if !ok {
		return
	}
	parse := func(key string) (int64, error) {
		value, present := c.GetQuery(key)
		if !present {
			return 0, nil
		}
		return strconv.ParseInt(value, 10, 64)
	}
	start, startErr := parse("start_timestamp")
	end, endErr := parse("end_timestamp")
	name := c.Query("model_name")
	upstreamID := c.Query("upstream_request_id")
	if len(upstreamID) > 128 || startErr != nil || endErr != nil || strings.Contains(name, "%") || len(name) > 512 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if end == 0 || end > common.GetTimestamp() {
		end = common.GetTimestamp()
	}
	if start == 0 && end >= 0 {
		window := min(int64(7*24*60*60), operation_setting.GetLogSetting().MaxRangeSeconds())
		start = max(0, min(end, common.GetTimestamp())-window)
	}
	start, err := limitLogTimeRange(start, end)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	page := ownedChannelPage(c)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	rows, total, capped, err := model.FindOwnedChannelConsumption(ctx, id, start, end, name, upstreamID, page.GetStartIdx(), page.GetPageSize())
	if err != nil {
		common.ApiErrorT(c, "Failed to query logs")
		return
	}
	page.SetTotal(total)
	page.SetItems(rows)
	common.ApiSuccess(c, struct {
		*common.PageInfo
		CountCapped bool `json:"count_capped"`
	}{page, capped})
}
