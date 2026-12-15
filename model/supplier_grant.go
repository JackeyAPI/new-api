package model

import (
	"context"
	"errors"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// SupplierGrant is an explicit, revocable routing permission. An absent record
// means the original draft-only workflow. Each save invalidates pending writes.
type SupplierGrant struct {
	OwnerUserID int      `json:"owner_user_id" gorm:"primaryKey;autoIncrement:false"`
	Enabled     bool     `json:"enabled" gorm:"not null"`
	Groups      []string `json:"groups" gorm:"column:allowed_groups;type:text;serializer:json;not null"`
	Hosts       []string `json:"hosts" gorm:"column:allowed_hosts;type:text;serializer:json;not null"`
	MaxWeight   int      `json:"max_weight" gorm:"not null"`
	Revision    int64    `json:"revision" gorm:"type:bigint;not null"`
}

func ReadSupplierGrant(tx *gorm.DB, owner int) (SupplierGrant, error) {
	if owner <= 0 {
		return SupplierGrant{}, gorm.ErrRecordNotFound
	}
	var g SupplierGrant
	err := tx.Where("owner_user_id = ?", owner).Limit(1).Find(&g).Error
	if err == nil && g.OwnerUserID == 0 {
		return SupplierGrant{OwnerUserID: owner, Groups: []string{}, Hosts: []string{}}, nil
	}
	return g, err
}

// Use the same owner lock as OwnedChannelTransaction, including the first
// grant. Never rewrite or re-enable existing routes when a grant changes.
func SaveSupplierGrant(tx *gorm.DB, g *SupplierGrant, identity AuthSessionIdentity) (SupplierGrant, error) {
	var prior SupplierGrant
	if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
		return prior, err
	}
	var operator User
	if err := tx.Select("id", "role").Take(&operator, identity.UserID).Error; err != nil {
		return prior, err
	}
	if operator.Role != common.RoleRootUser {
		return prior, ErrUserSessionInactive
	}
	var owner User
	if err := lockForUpdate(tx).Select("id", "role", "status").Take(&owner, g.OwnerUserID).Error; err != nil {
		return prior, err
	}
	if owner.Role != common.RoleChannelAdminUser || (g.Enabled && owner.Status != common.UserStatusEnabled) {
		return prior, gorm.ErrRecordNotFound
	}
	err := lockForUpdate(tx).Where("owner_user_id = ?", g.OwnerUserID).Take(&prior).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return prior, err
	}
	if g.Revision != prior.Revision {
		return prior, ErrChannelWeightConflict
	}
	g.Revision++
	if prior.OwnerUserID == 0 {
		return prior, tx.Create(g).Error
	}
	result := tx.Model(g).Where("revision = ?", prior.Revision).
		Select("Enabled", "Groups", "Hosts", "MaxWeight", "Revision").Updates(g)
	if result.Error != nil {
		return prior, result.Error
	}
	if result.RowsAffected != 1 {
		return prior, ErrChannelWeightConflict
	}
	return prior, nil
}

// Revalidate the live session or supplier token under the owner lock. The identity
// is supplied only by the authenticated middleware, never the request body.
func ValidateSupplierWriter(tx *gorm.DB, owner int, identity AuthSessionIdentity) error {
	if identity.UserID != owner {
		return ErrUserSessionInactive
	}
	if err := ValidateAuthSessionWithTx(tx, identity); err != nil {
		return err
	}
	if id, ok := ParseAccessTokenSessionID(identity.SessionID); ok {
		var token UserAccessToken
		if err := lockForUpdate(tx).Where("user_id = ? AND id = ?", owner, id).Take(&token).Error; err != nil {
			return err
		}
		if !token.ValidSupplierGrant(common.GetTimestamp()) || !slices.Contains(token.GetScopes(), SupplierWriteScope) {
			return ErrUserSessionInactive
		}
	}
	return nil
}

// SupplierTaskActorActive is a cancellation signal only. It doesn't grant
// permission to write. Use one non-locking read of the original credential
// and its owner, without trusting cached identities or loading secrets.
func SupplierTaskActorActive(ctx context.Context, identity AuthSessionIdentity) bool {
	if identity.UserID <= 0 || identity.UserAuthVersion <= 0 || identity.SessionID == "" || identity.SessionVersion <= 0 {
		return false
	}
	db := DB.WithContext(ctx)
	owner := db.Model(&User{}).Select("id").Where("id = ? AND role = ? AND status = ? AND auth_version = ?",
		identity.UserID, common.RoleChannelAdminUser, common.UserStatusEnabled, identity.UserAuthVersion)
	if id, ok := ParseAccessTokenSessionID(identity.SessionID); ok {
		var token UserAccessToken
		row := db.Select("scopes", "expires_at").Where("id = ? AND user_id IN (?)", id, owner).Limit(1).Find(&token)
		return identity.SessionVersion == AccessTokenSessionVersion && row.Error == nil && row.RowsAffected == 1 &&
			token.ValidSupplierGrant(common.GetTimestamp()) && slices.Contains(token.GetScopes(), SupplierWriteScope)
	}
	var n int64
	err := db.Model(&UserSession{}).Where("user_id IN (?) AND sid = ? AND version = ? AND user_auth_version = ?",
		owner, identity.SessionID, identity.SessionVersion, identity.UserAuthVersion).
		Where("status = ? AND revoked_at = 0 AND expires_at > ?", UserSessionStatusActive, common.GetTimestamp()).Count(&n).Error
	return err == nil && n == 1
}

// Capture the exact task ID rather than looking up the newest task after
// commit, which may already belong to a different platform or supplier change.
func BumpSupplierSyncInTx(tx *gorm.DB) (string, error) {
	var prior SystemTask
	topic := SyncTaskType(SyncTopicChannels)
	if err := lockForUpdate(tx).Where("type = ?", topic).Select("id").Order("id desc").Limit(1).Find(&prior).Error; err != nil {
		return "", err
	}
	var task SystemTask
	if err := insertSyncTask(tx, SyncTopicChannels, &task); err != nil {
		return "", err
	}
	return task.TaskID, nil
}
