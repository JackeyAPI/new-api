package controller

import (
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func GetChannelAutomationCounts(c *gin.Context) {
	end, err := strconv.ParseInt(c.Query("end"), 10, 64)
	now := time.Now().Unix()
	if err != nil || end%60 != 0 || end > now || end < now-900 {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	c.Header("Cache-Control", "no-store")
	common.ApiSuccess(c, gin.H{"end": end, "minutes": service.RouteCounts(c.Request.Context(), end)})
}
