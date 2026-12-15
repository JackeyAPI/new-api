package controller

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func supplierLogQuery(c *gin.Context, ctx context.Context) (*model.SupplierLogQuery, bool) {
	owner := c.GetInt("id")
	if owner <= 0 || c.GetInt("role") != common.RoleChannelAdminUser {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return nil, false
	}
	// Never let customer filters become an oracle for names, IPs or tokens.
	for _, key := range []string{"username", "user_id", "owner_user_id", "token_name", "token_id", "ip"} {
		for _, value := range c.QueryArray(key) {
			if value != "" {
				common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("You do not have permission to perform this action."))
				return nil, false
			}
		}
	}
	var in struct {
		Type       int    `form:"type"`
		Channel    int    `form:"channel"`
		ChannelID  int    `form:"channel_id"`
		Start      int64  `form:"start_timestamp"`
		End        int64  `form:"end_timestamp"`
		Group      string `form:"group"`
		Model      string `form:"model_name"`
		Keyword    string `form:"keyword"`
		RequestID  string `form:"request_id"`
		UpstreamID string `form:"upstream_request_id"`
	}
	if c.ShouldBindQuery(&in) != nil || in.Channel < 0 || in.ChannelID < 0 ||
		(in.Channel != 0 && in.ChannelID != 0 && in.Channel != in.ChannelID) ||
		(in.Type != model.LogTypeUnknown && in.Type != model.LogTypeConsume && in.Type != model.LogTypeError) ||
		len(in.Model) > 512 || len(in.Keyword) > 512 || len(in.RequestID) > 64 || len(in.UpstreamID) > 128 {
		common.ApiErrorT(c, "Invalid parameters")
		return nil, false
	}
	if in.End == 0 || in.End > common.GetTimestamp() {
		in.End = common.GetTimestamp()
	}
	start, err := limitLogTimeRange(in.Start, in.End)
	if err != nil {
		common.ApiError(c, err)
		return nil, false
	}
	if in.Model == "" {
		in.Model = in.Keyword
	}
	query, err := model.NewSupplierLogQuery(ctx, owner, model.LogFilter{
		Type: in.Type, Channel: max(in.Channel, in.ChannelID), Group: in.Group,
		StartTimestamp: start, EndTimestamp: in.End, ModelName: in.Model,
		RequestId: in.RequestID, UpstreamRequestId: in.UpstreamID,
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorStatus(c, http.StatusNotFound, common.NewMessage("Channel does not exist"))
		return nil, false
	}
	if err != nil {
		common.ApiErrorT(c, "Failed to query logs")
		return nil, false
	}
	return query, true
}

func SupplierLogs(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	q, ok := supplierLogQuery(c, ctx)
	if !ok {
		return
	}
	total, err := q.Count()
	if err != nil {
		common.ApiErrorT(c, "Failed to query logs")
		return
	}
	page := ownedChannelPage(c)
	rows := make([]model.SupplierLogRow, 0, page.GetPageSize())
	if int64(page.GetStartIdx()) < total {
		err = q.Stream(page.GetStartIdx(), page.GetPageSize(), func(row model.SupplierLogRow) error {
			rows = append(rows, row)
			return nil
		})
		if err != nil {
			common.ApiErrorT(c, "Failed to query logs")
			return
		}
	}
	page.SetTotal(int(total))
	page.SetItems(rows)
	common.ApiSuccess(c, page)
}

func SupplierLogsStat(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	q, ok := supplierLogQuery(c, ctx)
	if !ok {
		return
	}
	stat, err := q.Stats()
	if err != nil {
		common.ApiErrorT(c, "Failed to query statistics")
		return
	}
	common.ApiSuccess(c, stat)
}

func ExportSupplierLogs(c *gin.Context) {
	if !operation_setting.GetLogSetting().UserExportEnabled {
		common.ApiErrorT(c, "Log export is disabled")
		return
	}
	ctx := c.Request.Context()
	q, ok := supplierLogQuery(c, ctx)
	if !ok {
		return
	}
	release, ok, err := service.AcquireLogExportLock(c.GetInt("id"))
	if err != nil {
		common.ApiErrorT(c, "Failed to export logs")
		return
	}
	if !ok {
		common.ApiErrorT(c, "Another log export is running. Try again after it finishes.")
		return
	}
	defer release()
	c.Header("Content-Type", "application/x-ndjson; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	count := 0
	err = q.Stream(0, 0, func(row model.SupplierLogRow) error {
		line, err := common.Marshal(row)
		if err != nil {
			return err
		}
		if _, err = c.Writer.Write(append(line, '\n')); err != nil {
			return err
		}
		count++
		return nil
	})
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		common.ApiErrorT(c, "Failed to export logs")
		return
	}
	common.ApiSuccess(c, gin.H{"count": count})
}
