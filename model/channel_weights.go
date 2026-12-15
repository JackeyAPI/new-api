package model

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"gorm.io/gorm"
)

const channelWeightAuditAction = "channel.batch_weight"

type ChannelWeightItem struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Type        int    `json:"type"`
	Weight      int    `json:"weight"`
	Priority    int64  `json:"priority"`
	Status      int    `json:"status"`
	Group       string `json:"group"`
	Models      string `json:"models"`
	Tag         string `json:"tag"`
	OwnerUserID int    `json:"owner_user_id"`
	Protected   bool   `json:"protected"`
	Routable    bool   `json:"routable"`
}

type ChannelWeightHistory struct {
	EventID   string                `json:"event_id"`
	CreatedAt int64                 `json:"created_at"`
	Username  string                `json:"username"`
	Operation string                `json:"operation"`
	Value     string                `json:"value"`
	UndoOf    string                `json:"undo_of"`
	Changes   []ChannelWeightChange `json:"changes"`
	after     string
}

type ChannelWeightSnapshot struct {
	Revision    string                 `json:"revision"`
	Items       []ChannelWeightItem    `json:"items"`
	History     []ChannelWeightHistory `json:"history"`
	MemoryCache bool                   `json:"memory_cache"`
}

func channelWeightDigest(value any) string {
	data, _ := common.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Including the last event prevents replay even after an undo restores every
// weight to its starting value. Exclude metering counters and probe timestamps.
func (s *ChannelWeightSnapshot) revision(lastEvent string) string {
	return channelWeightDigest([]any{lastEvent, s.MemoryCache, s.Items})
}

func protectChannelWeight(ch *Channel) bool {
	if ch.PlatformBlocked || (ch.OwnerUserID != 0 && (ch.OwnedApprovedAt <= 0 || !ch.HasOwnedRouteAssignment())) {
		return true
	}
	if ch.OtherInfo == "" {
		return false
	}
	var info map[string]json.RawMessage
	if common.UnmarshalJsonStr(ch.OtherInfo, &info) != nil {
		return true
	}
	return info["automation_state"] != nil || info[SKU429RecoveryLeaseKey] != nil || info[SKU429RecoveryPhaseKey] != nil
}

func readWeightItems(tx *gorm.DB) ([]ChannelWeightItem, error) {
	q := tx.Model(&Channel{}).Select("id", "name", "type", "weight", "priority", "status",
		tx.Statement.Quote("group"), "models", "tag", "owner_user_id", "owned_approved_at", "platform_blocked", "other_info").Order("id")
	var channels []Channel
	if err := q.Find(&channels).Error; err != nil {
		return nil, err
	}
	items := make([]ChannelWeightItem, 0, len(channels))
	for i := range channels {
		ch := &channels[i]
		items = append(items, ChannelWeightItem{
			ID: ch.Id, Name: ch.Name, Type: ch.Type, Weight: ch.GetWeight(), Priority: ch.GetPriority(),
			Status: ch.Status, Group: ch.Group, Models: ch.Models, Tag: ch.GetTag(), OwnerUserID: ch.OwnerUserID,
			Protected: protectChannelWeight(ch), Routable: ch.routingEnabled(),
		})
	}
	return items, nil
}

func readChannelWeights(tx *gorm.DB, historyLimit int) (ChannelWeightSnapshot, error) {
	s := ChannelWeightSnapshot{MemoryCache: common.MemoryCacheEnabled, History: []ChannelWeightHistory{}}
	var err error
	s.Items, err = readWeightItems(tx)
	if err != nil {
		return s, err
	}
	// WriteChannelAudit puts the authoritative event on the main database,
	// even when an external log store is configured.
	var audit []AuditLog
	if err := tx.Table("audit_logs").Select("event_id", "created_at", "username", "other").
		Where("category = ? AND action = ? AND actor_role = ? AND success = ?", AuditCategoryOperation, channelWeightAuditAction, common.RoleRootUser, true).
		Order("id DESC").Limit(historyLimit).Find(&audit).Error; err != nil {
		return s, err
	}
	lastEvent := ""
	for i, row := range audit {
		var entry ChannelWeightHistory
		raw, ok := row.Other.RootInfo["weight_edit"].(json.RawMessage)
		after, hasAfter := row.Other.RootInfo["after"].(json.RawMessage)
		if !ok || !hasAfter || common.Unmarshal(raw, &entry) != nil || len(entry.Changes) == 0 ||
			common.Unmarshal(after, &entry.after) != nil || entry.after == "" {
			// Never offer undo of an older action in place of a damaged latest one.
			if i > 0 {
				continue
			}
			return s, errors.New("invalid channel weight audit record")
		}
		entry.EventID, entry.Username, entry.CreatedAt = row.EventId, row.Username, row.CreatedAt
		if i == 0 {
			lastEvent = row.EventId
		}
		s.History = append(s.History, entry)
	}
	s.Revision = s.revision(lastEvent)
	return s, nil
}

// RootChannelAccess rechecks scoped tokens against the primary database. Legacy
// credentials have no token ID and cannot delegate these operations. For writes
// lock the actor and PAT in issuance order through the end of the transaction.
func RootChannelAccess(tx *gorm.DB, c *gin.Context, scope string, write bool) bool {
	if c == nil || c.GetInt("role") != common.RoleRootUser || c.GetInt("id") <= 0 {
		return false
	}
	if !c.GetBool("use_access_token") {
		return true // RootAuth validated the browser session. Sensitive edits still require a proof.
	}
	tokenID, ref := c.GetInt("access_token_id"), c.GetString("access_token_ref")
	if c.GetBool("access_token_legacy") || tokenID <= 0 || ref == "" || len(c.Request.Header.Values("Authorization")) != 1 ||
		!slices.Contains(c.GetStringSlice("access_token_scopes"), scope) {
		return false
	}
	var actor User
	query := tx
	if write {
		query = lockForUpdate(tx)
	}
	if query.Select("id", "role", "status", "auth_version").Take(&actor, c.GetInt("id")).Error != nil ||
		actor.Role != common.RoleRootUser || actor.Status != common.UserStatusEnabled || actor.AuthVersion != c.GetInt64("auth_version") {
		return false
	}
	query = tx
	if write {
		query = lockForUpdate(tx)
	}
	var token UserAccessToken
	return query.Where("id = ? AND user_id = ? AND token_hash = ?", tokenID, actor.Id, ref).Take(&token).Error == nil &&
		!token.Expired(common.GetTimestamp()) && !token.HasSupplierScope() && slices.Contains(token.GetScopes(), scope)
}

func GetChannelWeights(c *gin.Context) (ChannelWeightSnapshot, error) {
	if !RootChannelAccess(DB, c, "channel:read", false) {
		return ChannelWeightSnapshot{}, ErrChannelWeightForbidden
	}
	return readChannelWeights(DB.WithContext(c.Request.Context()), 20)
}

// Tie confirmation to the root user, exact operation, inputs and database
// snapshot. Nodes share CryptoSecret; no local state or extra table is needed.
func weightPreviewToken(uid int, req ChannelWeightRequest, plan ChannelWeightResult) string {
	req.PreviewToken = ""
	return common.GenerateHMAC(fmt.Sprintf("channel-weight-preview/v1/%d/%s", uid, channelWeightDigest([]any{req, plan})))
}

func ChangeChannelWeights(c *gin.Context, req ChannelWeightRequest, preview bool) (ChannelWeightResult, error) {
	if c == nil || c.GetInt("role") != common.RoleRootUser || c.GetInt("id") <= 0 {
		return ChannelWeightResult{}, ErrChannelWeightForbidden
	}
	var result ChannelWeightResult
	err := DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if !RootChannelAccess(tx, c, "channel:write", !preview) {
			return ErrChannelWeightForbidden
		}
		if !preview {
			if req.PreviewToken == "" {
				return ErrChannelWeightConflict
			}
			// Serialize the shared undo history before the first snapshot read.
			// Use one ordered row rather than locking every unrelated channel.
			var first Channel
			if err := lockForUpdate(tx).Select("id").Order("id").Limit(1).Find(&first).Error; err != nil {
				return err
			}
		}
		snapshot, err := readChannelWeights(tx, 1)
		if err != nil {
			return err
		}
		result, err = planChannelWeights(snapshot, req)
		if err != nil {
			return err
		}
		token := weightPreviewToken(c.GetInt("id"), req, result)
		if preview {
			result.PreviewToken = token
			return nil
		}
		if len(result.Changes) == 0 || !hmac.Equal([]byte(req.PreviewToken), []byte(token)) {
			return ErrChannelWeightConflict
		}
		if err = saveChannelWeights(tx, snapshot.Items, result.Changes); err != nil {
			return err
		}
		if err = BumpChannelSyncInTx(tx); err != nil {
			return err
		}
		changed := 0
		for i := range snapshot.Items {
			if changed < len(result.Changes) && snapshot.Items[i].ID == result.Changes[changed].ID {
				snapshot.Items[i].Weight = result.Changes[changed].Weight
				changed++
			}
		}
		result.EventID = common.NewRequestId()
		result.Revision = snapshot.revision(result.EventID)
		history := ChannelWeightHistory{
			Operation: req.Operation, Value: req.Value, UndoOf: req.UndoOf, Changes: result.Changes,
		}
		return WriteChannelAudit(tx, c, AuditLog{
			EventId: result.EventID, UserId: c.GetInt("id"), Username: c.GetString("username"), ActorRole: common.RoleRootUser,
			Category: AuditCategoryOperation, Action: channelWeightAuditAction, Status: 200, Success: true,
			Content: "Updated channel weights in bulk",
			Other: AuditOther{
				Op:       &AuditOperation{Action: channelWeightAuditAction, Params: AuditFields{"count": len(result.Changes), "operation": req.Operation}},
				RootInfo: AuditFields{"weight_edit": history, "after": affectedChannelRevision(snapshot.Items, result.Changes)},
			},
		})
	})
	if err != nil {
		return ChannelWeightResult{}, err
	}
	return result, nil
}

// Update only weight in both copies of the route. Grouping equal targets
// avoids two writes per channel when applying a common value to a large pool.
func saveChannelWeights(tx *gorm.DB, items []ChannelWeightItem, changes []ChannelWeightChange) error {
	byWeight := make(map[int][]int)
	byID := make(map[int]ChannelWeightItem, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	for _, change := range changes {
		byWeight[change.Weight] = append(byWeight[change.Weight], change.ID)
	}
	// Lock only changed rows, in ID order. Recheck under the lock in case
	// an operator or the recovery worker changed one during planning.
	for batch := range slices.Chunk(changes, 500) {
		ids := make([]int, 0, len(batch))
		for _, change := range batch {
			ids = append(ids, change.ID)
		}
		current, err := readWeightItems(lockForUpdate(tx).Where("id IN ?", ids))
		if err != nil {
			return err
		}
		if len(current) != len(ids) {
			return ErrChannelWeightConflict
		}
		for _, item := range current {
			if item != byID[item.ID] {
				return ErrChannelWeightConflict
			}
		}
	}
	for _, target := range slices.Sorted(maps.Keys(byWeight)) {
		for ids := range slices.Chunk(byWeight[target], 500) {
			result := tx.Model(&Channel{}).Where("id IN ?", ids).Update("weight", target)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != int64(len(ids)) {
				return ErrChannelWeightConflict
			}
			if err := tx.Model(&Ability{}).Where("channel_id IN ?", ids).Update("weight", target).Error; err != nil {
				return err
			}
			// MySQL can report zero affected rows when the routing copy was
			// already at target. Count the resulting rows instead. Do not
			// silently recreate routes, which could enable unintended traffic.
			var counts []struct {
				ChannelID int
				Total     int
			}
			if err := tx.Model(&Ability{}).Select("channel_id, count(*) AS total").
				Where("channel_id IN ? AND weight = ?", ids, target).Group("channel_id").Scan(&counts).Error; err != nil {
				return err
			}
			got := make(map[int]int, len(counts))
			for _, row := range counts {
				got[row.ChannelID] = row.Total
			}
			for _, id := range ids {
				item := byID[id]
				if item.Routable && got[id] != len(lo.Uniq(channelRouteNames(item.Group)))*len(lo.Uniq(channelRouteNames(item.Models))) {
					return ErrChannelWeightConflict
				}
			}
		}
	}
	return nil
}
