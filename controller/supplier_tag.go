package controller

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Tags are not unique across owners. MySQL collations can also match case or
// accent variants, so require the same exact label on every database.
func supplierTagMembers(q *gorm.DB, owner int, tag string) ([]model.Channel, error) {
	var rows []model.Channel
	if owner <= 0 || tag == "" {
		return nil, gorm.ErrRecordNotFound
	}
	if err := q.Where("owner_user_id = ? AND tag = ?", owner, tag).Find(&rows).Error; err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(ch model.Channel) bool { return ch.GetTag() != tag })
	if len(rows) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	return rows, nil
}

func supplierTagQuery(c *gin.Context) (string, bool) {
	params, err := url.ParseQuery(c.Request.URL.RawQuery)
	tag := params.Get("tag")
	if err != nil || len(params["tag"]) > 1 || params.Has("tag[]") || !utf8.ValidString(tag) || strings.ContainsAny(tag, "\r\n") {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return "", false
	}
	if strings.TrimSpace(tag) == "" {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Tag cannot be empty"))
		return "", false
	}
	if _, _, err := validateOwnedConfig(c, ownedChannelConfig{Tag: &tag}, false); err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return "", false
	}
	return tag, true
}

// Browser confirmation is for an explicit set of IDs, even if the table
// only shows the first page of a tag or includes another filter.
func OwnedTagMembers(c *gin.Context) {
	tag, ok := supplierTagQuery(c)
	if !ok {
		return
	}
	rows, err := supplierTagMembers(model.DB.WithContext(c.Request.Context()).Select("id", "tag").Order("id"), c.GetInt("id"), tag)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	ids := make([]int, len(rows))
	for i := range rows {
		ids[i] = rows[i].Id
	}
	common.ApiSuccess(c, ids)
}

func OwnedEnableTagChannels(c *gin.Context) { setOwnedTagStatus(c, common.ChannelStatusEnabled) }
func OwnedDisableTagChannels(c *gin.Context) {
	setOwnedTagStatus(c, common.ChannelStatusManuallyDisabled)
}

func setOwnedTagStatus(c *gin.Context, status int) {
	var tag string
	req := ChannelStatusBatchRequest{Status: status}
	if !decodeOwnedBatch(c, &req.Ids, map[string]any{"tag": &tag}) || strings.TrimSpace(tag) == "" || strings.ContainsAny(tag, "\r\n") {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	if _, _, err := validateOwnedConfig(c, ownedChannelConfig{Tag: &tag}, false); err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	applySupplierChannels(c, req, false, tag)
}

func SupplierTagModels(c *gin.Context) {
	tag, ok := supplierTagQuery(c)
	if !ok {
		return
	}
	// Preserve the standard editor's tie break and original comma-separated
	// string. Neither a union nor the longest string in bytes is equivalent.
	q := model.DB.WithContext(c.Request.Context()).Order("id DESC")
	rows, err := supplierTagMembers(q.Select("id", "tag", "models", "type", "owner_user_id", "base_url", "group", "weight", "priority"), c.GetInt("id"), tag)
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	grant := supplierReadGrant(c)
	var longest string
	var bestPriority int64
	maxCount := 0
	for i := range rows {
		row := &rows[i]
		if row.Models == "" {
			continue
		}
		_, _, priority := visibleOwnedRoute(row, grant)
		if n := strings.Count(row.Models, ",") + 1; n > maxCount || n == maxCount && priority > bestPriority {
			longest, maxCount, bestPriority = row.Models, n, priority
		}
	}
	common.ApiSuccess(c, longest)
}

type supplierTagEdit struct {
	tag      string
	config   ownedChannelConfig
	columns  []string
	rows     []model.Channel
	revision int64
}

// Use only the standard tag editor fields. Repeated selectors or misspelled
// fields must never turn a narrower request into a different bulk operation.
func (edit *supplierTagEdit) prepare(c *gin.Context) error {
	var body common.RawMessage
	invalid := common.NewMessage("Invalid parameters")
	if common.DecodeJsonBody(c.Request.Body, &body) != nil || !utf8.Valid(body) {
		return invalid
	}
	cfg := &edit.config
	fields := map[string]any{
		"tag": &edit.tag, "new_tag": &cfg.Tag, "models": &cfg.Models, "model_mapping": &cfg.ModelMapping,
		"groups": &cfg.Group, "weight": &cfg.Weight, "priority": &cfg.Priority,
		"header_override": &cfg.HeaderOverride, "param_override": &cfg.ParamOverride,
	}
	var err error
	ojson.ParseBytes(body).ForEach(func(key, value ojson.Result) bool {
		name := key.Str
		dest, ok := fields[name]
		delete(fields, name)
		if !ok || common.UnmarshalJsonStr(value.Raw, dest) != nil {
			err = invalid
			return false
		}
		// Importers can send null for an omitted optional field. An explicit
		// null priority remains invalid under the shared 0/1 validator.
		if value.Type == ojson.Null || name == "tag" {
			return true
		}
		switch name {
		case "new_tag":
			name = "tag"
		case "groups":
			name = "group"
		}
		edit.columns = append(edit.columns, name)
		return true
	})
	if err != nil || len(edit.columns) == 0 || strings.ContainsAny(edit.tag, "\r\n") || cfg.Tag != nil && strings.ContainsAny(*cfg.Tag, "\r\n") {
		return invalid
	}
	if _, _, err := validateOwnedConfig(c, ownedChannelConfig{Tag: &edit.tag}, false); err != nil {
		return err
	}
	if edit.tag == "" {
		return common.NewMessage("Tag cannot be empty")
	}
	edit.config, _, err = validateOwnedConfig(c, edit.config, false)
	if err != nil {
		return err
	}
	if cfg.Models != nil && *cfg.Models == "" || cfg.Group != nil && strings.TrimSpace(*cfg.Group) == "" {
		return invalid
	}
	owner := c.GetInt("id")
	db := model.DB.WithContext(c.Request.Context())
	grant, err := model.ReadSupplierGrant(db, owner)
	if err != nil {
		return err
	}
	if cfg.Weight != nil && (*cfg.Weight <= 0 || *cfg.Weight > grant.MaxWeight) {
		return common.NewMessage("Channel weight is outside the allowed range.")
	}
	edit.revision = grant.Revision
	edit.rows, err = supplierTagMembers(db.Order("id"), owner, edit.tag)
	return err
}

func (edit *supplierTagEdit) update(c *gin.Context, tx *gorm.DB, grant model.SupplierGrant, before *model.Channel) (bool, error) {
	after := *before
	cfg := edit.config
	if err := cfg.apply(&after, nil); err != nil {
		return false, err
	}
	if cfg.Group != nil {
		after.Group = *cfg.Group
	}
	if cfg.Weight != nil {
		after.Weight = new(uint(*cfg.Weight))
	}
	// Tag edits never admit or start a channel. Paused assignments still
	// require the current grant, including for a supplier changing only models.
	if after.Status == common.ChannelStatusEnabled {
		if after.PlatformBlocked {
			return false, errSupplierPlatformBlocked
		}
		if after.OwnedApprovedAt <= 0 || len(after.GetKeys()) == 0 || !hasEnabledMultiKey(&after) {
			return false, common.NewMessage("Invalid parameters")
		}
	}
	if before.OwnedApprovedAt > 0 || before.HasOwnedRouteAssignment() || cfg.Group != nil || cfg.Weight != nil {
		if err := validateSupplierRoute(c.Request.Context(), grant, &after); err != nil {
			return false, common.NewMessage("Production channel configuration requires platform approval")
		}
	}

	info := after.GetOtherInfo()
	if info == nil {
		return false, common.NewMessage("Invalid parameters")
	}
	held := model.ClearSKU429Recovery(info)
	if !held && ownedVerificationMatches(before, &after) {
		return false, nil
	}
	if held && !after.PlatformBlocked {
		info["status_reason"], info["status_time"] = "manual operation", common.GetTimestamp()
	}
	if before.Group != after.Group || before.Models != after.Models || before.GetPriority() != after.GetPriority() || before.GetWeight() != after.GetWeight() {
		alert, err := supplierShareAlert(tx, before, &after)
		if err != nil {
			return false, err
		}
		if alert {
			info["share_alert_at"] = strconv.FormatInt(common.GetTimestamp(), 10)
		}
	}
	supplierManualChange(&after, info)

	columns := append(slices.Clone(edit.columns), "other_info")
	// The single-channel validator also removes obsolete aliases and a test
	// model that is no longer available when the caller replaces models.
	if cfg.ModelMapping == nil && !equalStringPtr(before.ModelMapping, after.ModelMapping) {
		columns = append(columns, "model_mapping")
	}
	if !equalStringPtr(before.TestModel, after.TestModel) {
		columns = append(columns, "test_model")
	}
	result := tx.Model(&model.Channel{}).Where("id = ? AND owner_user_id = ? AND tag = ?", before.Id, grant.OwnerUserID, edit.tag).Select(columns).Updates(&after)
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected != 1 {
		return false, model.ErrChannelWeightConflict
	}
	if err := after.UpdateAbilities(tx); err != nil {
		return false, err
	}
	return true, writeOwnedAudit(c, tx, &after, "channel.update", "tag_edit", ownedAuditSnapshot(before), ownedAuditSnapshot(&after))
}

func (edit *supplierTagEdit) commit(c *gin.Context) (bool, error) {
	identity, ok := middleware.GetStepUpIdentity(c)
	owner := c.GetInt("id")
	if !ok || owner <= 0 || identity.UserID != owner {
		return false, common.NewMessage("Unauthorized, insufficient privileges")
	}
	ids := make([]int, len(edit.rows))
	for i := range edit.rows {
		ids[i] = edit.rows[i].Id
	}
	changed := false
	err := model.OwnedChannelBatchTransaction(c.Request.Context(), owner, ids, func(tx *gorm.DB, rows []model.Channel) error {
		if model.ValidateSupplierWriter(tx, owner, identity) != nil {
			return common.NewMessage("Unauthorized, insufficient privileges")
		}
		grant, err := model.ReadSupplierGrant(tx, owner)
		if err != nil {
			return err
		}
		// Locked IDs alone cannot detect a channel newly added to this tag.
		members, err := supplierTagMembers(tx.Select("id", "tag").Order("id"), owner, edit.tag)
		if err != nil {
			return err
		}
		if grant.Revision != edit.revision || len(members) != len(ids) {
			return model.ErrChannelWeightConflict
		}
		for i := range rows {
			if members[i].Id != ids[i] || !ownedVerificationMatches(&edit.rows[i], &rows[i]) {
				return model.ErrChannelWeightConflict
			}
		}
		for i := range rows {
			wrote, err := edit.update(c, tx, grant, &rows[i])
			if err != nil {
				return err
			}
			changed = changed || wrote
		}
		if changed {
			return model.BumpChannelSyncInTx(tx)
		}
		return nil
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = model.ErrChannelWeightConflict
	}
	return changed && err == nil, err
}

func SupplierEditTagChannels(c *gin.Context) {
	var edit supplierTagEdit
	if err := edit.prepare(c); err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	changed, err := edit.commit(c)
	if errors.Is(err, model.ErrChannelWeightConflict) {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Channel changed during verification. Reload and retry"))
		return
	}
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	if changed {
		markAuditLogged(c)
		model.InitChannelCache()
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
}
