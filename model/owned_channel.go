package model

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// OwnedChannelTransaction serializes supplier actions with account suspension and
// database writers. Lock the owner before the channel, including at creation.
func OwnedChannelTransaction(ctx context.Context, ownerID, channelID int, change func(*gorm.DB, *Channel) error) error {
	return AuthorizedChannelTransaction(ctx, ownerID, channelID, nil, change)
}

// AuthorizedChannelTransaction lets a privileged writer revalidate and lock
// its actor before locking the channel, in the same order as weight changes.
func AuthorizedChannelTransaction(ctx context.Context, ownerID, channelID int, authorize func(*gorm.DB) error, change func(*gorm.DB, *Channel) error) error {
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) && ownerID > 0 {
		ownerLock := sqliteChannelKeyLock(-ownerID)
		ownerLock.Lock()
		defer ownerLock.Unlock()
	}
	if channelID > 0 {
		polling := GetChannelPollingLock(channelID)
		polling.Lock()
		defer polling.Unlock()
		if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			lock := sqliteChannelKeyLock(channelID)
			lock.Lock()
			defer lock.Unlock()
		}
	}
	return DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if authorize != nil {
			if err := authorize(tx); err != nil {
				return err
			}
		}
		if ownerID > 0 {
			var owner User
			if err := lockForUpdate(tx).Select("id", "role", "status").Take(&owner, ownerID).Error; err != nil {
				return err
			}
			if owner.Role != common.RoleChannelAdminUser || owner.Status != common.UserStatusEnabled {
				return gorm.ErrRecordNotFound
			}
		}
		channel := Channel{OwnerUserID: ownerID}
		if channelID > 0 {
			q := lockForUpdate(tx)
			if ownerID > 0 {
				q = q.Where("owner_user_id = ?", ownerID)
			}
			if err := q.Take(&channel, channelID).Error; err != nil {
				return err
			}
		}
		return change(tx, &channel)
	})
}

// OwnedChannelIDChunk limits SQL parameters per query, not IDs per operation.
// Keep space for the owner predicate on SQLite builds with 999 variables.
const OwnedChannelIDChunk = 500

// OwnedChannelBatchTransaction checks every target under the same owner lock
// before allowing any writes. A missing and a foreign row look identical.
func OwnedChannelBatchTransaction(ctx context.Context, owner int, ids []int, change func(*gorm.DB, []Channel) error) error {
	if owner <= 0 || len(ids) == 0 {
		return gorm.ErrRecordNotFound
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	if ids[0] <= 0 || len(slices.Compact(ids)) != len(ids) {
		return gorm.ErrRecordNotFound
	}
	return OwnedChannelTransaction(ctx, owner, 0, func(tx *gorm.DB, _ *Channel) error {
		var rows []Channel
		for batch := range slices.Chunk(ids, OwnedChannelIDChunk) {
			var part []Channel
			if err := lockForUpdate(tx).Where("owner_user_id = ? AND id IN ?", owner, batch).Order("id").Find(&part).Error; err != nil {
				return err
			}
			if len(part) != len(batch) {
				return gorm.ErrRecordNotFound
			}
			rows = append(rows, part...)
		}
		return change(tx, rows)
	})
}

// WriteChannelAudit records the authoritative event in the channel transaction.
// An independent log store must synchronously accept a receipt BEFORE that
// transaction commits. A receipt describes preparation, not a committed change;
// a later main database commit failure cannot create a false success event.
func WriteChannelAudit(tx *gorm.DB, c *gin.Context, entry AuditLog) error {
	if LOG_DB == nil {
		return errors.New("audit log database unavailable")
	}
	if entry.Username == "" {
		if err := tx.Model(&User{}).Where("id = ?", entry.UserId).Pluck("username", &entry.Username).Error; err != nil {
			return err
		}
	}
	entry = prepareAuditLog(c, entry)
	if err := insertAuditLog(tx, entry, false); err != nil {
		return err
	}
	if LOG_DB == DB {
		return nil
	}
	receipt := entry
	receipt.EventId = entry.EventId + "-receipt"
	receipt.Action = "channel.audit_receipt"
	receipt.Content = "Received proposed channel change; consult the channel audit ledger for commit status"
	receipt.Other.Op = &AuditOperation{
		Action: receipt.Action,
		Params: AuditFields{"id": entry.ChannelID, "proposed_action": entry.Action, "proposed_event_id": entry.EventId},
	}
	// A failed independent store must not hold the account/channel row locks
	// for the entire lifetime of a slow client connection.
	ctx, cancel := context.WithTimeout(tx.Statement.Context, 5*time.Second)
	defer cancel()
	return insertAuditLog(LOG_DB.WithContext(ctx), receipt, common.UsingLogDatabase(common.DatabaseTypeClickHouse))
}

// The v1 prototype let GORM fill "default" at creation. Its schema cannot
// distinguish that default from a platform assignment. Before introducing
// platform_blocked (the v2 schema boundary), remove only this ambiguous group,
// atomically with its routing rows. A retry before AutoMigrate sees empty groups;
// once the v2 column exists a later intentional "default" assignment is preserved.
func migrateUnassignedOwnedChannels(db *gorm.DB) error {
	migrator := db.Migrator()
	if !migrator.HasColumn(&Channel{}, "owner_user_id") || migrator.HasColumn(&Channel{}, "platform_blocked") {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var rows []Channel
		err := lockForUpdate(tx).Model(&Channel{}).Select("id", commonGroupCol).
			Where("owner_user_id <> 0 AND ("+commonGroupCol+" IN ? OR weight IS NULL OR weight = 0)", []string{"", "default"}).
			Order("id").Find(&rows).Error
		if err != nil {
			return err
		}
		for batch := range slices.Chunk(rows, 200) {
			var unassigned, unweighted []int
			for _, row := range batch {
				if row.Group == "" || row.Group == "default" {
					unassigned = append(unassigned, row.Id)
				} else {
					unweighted = append(unweighted, row.Id)
				}
			}
			if len(unassigned) != 0 {
				if err := tx.Where("channel_id IN ?", unassigned).Delete(&Ability{}).Error; err != nil {
					return err
				}
				if err := tx.Model(&Channel{}).Where("id IN ?", unassigned).UpdateColumn("group", "").Error; err != nil {
					return err
				}
			}
			if len(unweighted) != 0 {
				if err := tx.Model(&Ability{}).Where("channel_id IN ?", unweighted).UpdateColumn("enabled", false).Error; err != nil {
					return err
				}
			}
		}
		owners := tx.Model(&Channel{}).Select("id").Where("owner_user_id <> 0")
		return tx.Where("channel_id IN (?) AND (TRIM(model) = '' OR TRIM("+commonGroupCol+") = '')", owners).Delete(&Ability{}).Error
	})
}

// Legacy assignments were already approved by a platform operator. The time
// records when that assignment was recognized, not the result of a probe.
// AutoMigrate leaves the new column NULL on old rows. New drafts insert zero
// explicitly, so a restart can safely resume this backfill after interruption.
func migrateOwnedChannelAdmissions(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var rows []Channel
		if err := lockForUpdate(tx).Select("id", "group", "weight", "owner_user_id").
			Where("owned_approved_at IS NULL AND owner_user_id <> 0").Order("id").Find(&rows).Error; err != nil {
			return err
		}
		now := common.GetTimestamp()
		for batch := range slices.Chunk(rows, 200) {
			var approved, drafts []int
			for _, row := range batch {
				if row.HasOwnedRouteAssignment() {
					approved = append(approved, row.Id)
				} else {
					drafts = append(drafts, row.Id)
				}
			}
			for _, group := range []struct {
				ids []int
				at  int64
			}{{approved, now}, {drafts, 0}} {
				if len(group.ids) > 0 {
					if err := tx.Model(&Channel{}).Where("id IN ? AND owned_approved_at IS NULL", group.ids).UpdateColumn("owned_approved_at", group.at).Error; err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}
