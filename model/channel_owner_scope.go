package model

import (
	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// ChannelOwnerScope is an admin query constraint, never a relay filter.
// The zero value is the legacy all-channel selection. A pointer to 0 means
// platform-managed channels only, including historical unassigned rows.
type ChannelOwnerScope struct {
	OwnerID *int
}

func (s ChannelOwnerScope) Apply(query *gorm.DB) *gorm.DB {
	if s.OwnerID == nil {
		return query
	}
	return query.Where("owner_user_id = ?", *s.OwnerID)
}

// Apply ownership before discovering tags as well as before expanding them.
func (s ChannelOwnerScope) channelSearch(keyword, group, model string) *gorm.DB {
	q := s.Apply(DB.Model(&Channel{}).Omit("key"))
	quote := q.Statement.Quote
	match := "(id = ? OR name LIKE ? OR " + quote("key") + " = ? OR " + quote("base_url") + " LIKE ?) AND " + quote("models") + " LIKE ?"
	pattern := "%" + keyword + "%"
	return ApplyChannelGroupFilter(q.Where(match, common.String2Int(keyword), pattern, keyword, pattern, "%"+model+"%"), group)
}
