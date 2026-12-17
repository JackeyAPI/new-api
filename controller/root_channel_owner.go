package controller

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func hasChannelOwnerParam(c *gin.Context) bool {
	params, err := url.ParseQuery(c.Request.URL.RawQuery)
	return err != nil || containsChannelOwnerParam(params)
}

func containsChannelOwnerParam(params url.Values) bool {
	for name := range params {
		if name == "owner_user_id" || strings.HasPrefix(name, "owner_user_id[") {
			return true
		}
	}
	return false
}

// Absence keeps the existing global view. Explicit zero selects only current
// channels without a supplier. Never widen an invalid selector to all owners.
func rootChannelOwnerFilter(c *gin.Context) (*int, bool) {
	params, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return nil, false
	}
	if !containsChannelOwnerParam(params) {
		return nil, true
	}
	if c.GetInt("role") != common.RoleRootUser {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return nil, false
	}
	raw := params.Get("owner_user_id")
	owner, err := strconv.Atoi(raw)
	if len(params["owner_user_id"]) != 1 || err != nil || owner < 0 || strconv.Itoa(owner) != raw {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return nil, false
	}
	for name := range params {
		if strings.HasPrefix(name, "owner_user_id[") {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return nil, false
		}
	}
	// A UI on a newer release can distinguish this response from one
	// served by an older node that silently ignored the owner selector.
	c.Header("X-Channel-Owner-Id", raw)
	return &owner, true
}

func recordChannelTagAudit(c *gin.Context, scope model.ChannelOwnerScope, action string, params map[string]any) {
	if scope.OwnerID != nil {
		params["owner_user_id"] = *scope.OwnerID
	}
	recordManageAudit(c, action, params)
}

type channelOwnerOption struct {
	ID       int    `json:"id"`
	Username string `json:"username"`
}

// Include owners that were suspended or demoted but still hold channels.
func GetRootChannelOwners(c *gin.Context) {
	db := model.DB.WithContext(c.Request.Context())
	ids := db.Model(&model.Channel{}).Select("owner_user_id").Where("owner_user_id > 0")
	var owners []channelOwnerOption
	if err := db.Model(&model.User{}).Select("id", "username").Where("id IN (?)", ids).
		Order("username, id").Find(&owners).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, owners)
}

type rootChannelRow struct {
	*model.Channel
	OwnerUsername string `json:"owner_username,omitempty"`
}

// Project usernames only on Root list pages. Do not add a field to the
// persisted Channel type or copy account data into the routing cache.
func channelListItems(c *gin.Context, channels []*model.Channel) (any, error) {
	ids := make([]int, 0, len(channels))
	for _, ch := range channels {
		clearChannelInfo(ch)
		if ch.OwnerUserID > 0 {
			ids = append(ids, ch.OwnerUserID)
		}
	}
	if c.GetInt("role") != common.RoleRootUser || len(ids) == 0 {
		return channels, nil
	}
	slices.Sort(ids)
	names := make(map[int]string)
	for batch := range slices.Chunk(slices.Compact(ids), model.OwnedChannelIDChunk) {
		var owners []channelOwnerOption
		if err := model.DB.WithContext(c.Request.Context()).Model(&model.User{}).
			Select("id", "username").Where("id IN ?", batch).Find(&owners).Error; err != nil {
			return nil, err
		}
		for _, o := range owners {
			names[o.ID] = o.Username
		}
	}
	rows := make([]rootChannelRow, len(channels))
	for i, ch := range channels {
		rows[i] = rootChannelRow{Channel: ch, OwnerUsername: names[ch.OwnerUserID]}
	}
	return rows, nil
}

// New clients send scoped_tag instead of tag when a supplier is selected.
// An older server will see an empty tag and reject the write. If an intermediary
// strips the query, this handler must also refuse to perform a global write.
func readPlatformChannelTag(c *gin.Context) (ChannelTag, model.ChannelOwnerScope, bool) {
	owner, ok := rootChannelOwnerFilter(c)
	scope := model.ChannelOwnerScope{OwnerID: owner}
	var body struct {
		ChannelTag
		ScopedTag *string         `json:"scoped_tag"`
		BodyOwner json.RawMessage `json:"owner_user_id"`
	}
	if !ok {
		return ChannelTag{}, scope, false
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.BodyOwner != nil ||
		(body.ScopedTag != nil && (owner == nil || body.Tag != "")) {
		common.ApiErrorT(c, "Invalid parameters")
		return ChannelTag{}, scope, false
	}
	if body.ScopedTag != nil {
		body.Tag = *body.ScopedTag
	}
	if body.Tag == "" {
		common.ApiErrorT(c, "Tag cannot be empty")
		return ChannelTag{}, scope, false
	}
	return body.ChannelTag, scope, true
}

// A scoped client sends scoped_ids so older nodes or a stripped query fail
// closed. Existing callers may still supply ids with the owner query.
func readPlatformIDBatch(c *gin.Context) (ChannelStatusBatchRequest, model.ChannelOwnerScope, bool) {
	owner, ok := rootChannelOwnerFilter(c)
	scope := model.ChannelOwnerScope{OwnerID: owner}
	var req struct {
		ChannelStatusBatchRequest
		ScopedIDs []int           `json:"scoped_ids"`
		BodyOwner json.RawMessage `json:"owner_user_id"`
	}
	if !ok {
		return req.ChannelStatusBatchRequest, scope, false
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.BodyOwner != nil || req.ScopedIDs != nil && (owner == nil || req.Ids != nil) {
		common.ApiErrorT(c, "Invalid parameters")
		return ChannelStatusBatchRequest{}, scope, false
	}
	if req.ScopedIDs != nil {
		req.Ids = req.ScopedIDs
	}
	slices.Sort(req.Ids)
	req.Ids = slices.Compact(req.Ids)
	if len(req.Ids) == 0 || req.Ids[0] <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return ChannelStatusBatchRequest{}, scope, false
	}
	return req.ChannelStatusBatchRequest, scope, true
}
