package model

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// ChannelOwnerScope is an admin query constraint, never a relay filter.
// The zero value is the legacy all-channel selection. A pointer to 0 means
// platform-managed channels only, including historical unassigned rows.
type ChannelOwnerScope struct {
	OwnerID                *int
	AllowKeyLookup         bool
	AllowPlatformKeyLookup bool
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
	escape := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	pattern := "%" + escape.Replace(keyword) + "%"
	match := "(id = ? OR name LIKE ? ESCAPE '!' OR " + quote("base_url") + " LIKE ? ESCAPE '!'"
	args := []any{common.String2Int(keyword), pattern, pattern}
	if (s.AllowKeyLookup || s.AllowPlatformKeyLookup) && keyword != "" {
		exact := quote("key") + " = ?"
		if q.Dialector.Name() == "mysql" {
			exact = "BINARY " + quote("key") + " = BINARY ?"
		}
		if !s.AllowKeyLookup {
			exact = "(" + quote("owner_user_id") + " = 0 AND " + exact + ")"
		}
		match += " OR " + exact
		args = append(args, keyword)
	}
	q = q.Where(match+")", args...).Where(quote("models")+" LIKE ? ESCAPE '!'", "%"+escape.Replace(model)+"%")
	return ApplyChannelGroupFilter(q, group)
}
