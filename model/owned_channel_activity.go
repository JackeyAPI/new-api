package model

import (
	"context"
	"errors"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"gorm.io/gorm/clause"
)

// The management channel tester records this fixed signature on legacy usage
// rows. A real consumer can choose the same token name, so match all fields.
const ownedCallFilter = "NOT (COALESCE(token_id, 0) = 0 AND COALESCE(token_name, '') = 'Model test' AND COALESCE(content, '') = 'Model test')"

func LatestOwnedChannelCalls(ctx context.Context, ids []int) (map[int]int64, error) {
	result := make(map[int]int64, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	type lastCall struct {
		ChannelID int
		CreatedAt int64
	}
	var rows []lastCall
	if LOG_DB == nil {
		return nil, errors.New("log database unavailable")
	}
	db := LOG_DB.WithContext(ctx)
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		err := db.Model(&Log{}).Select("channel_id, max(created_at) AS created_at").
			Where("channel_id IN ? AND type IN ?", ids, []int{LogTypeConsume, LogTypeError}).
			Where(ownedCallFilter).Group("channel_id").Scan(&rows).Error
		if err != nil {
			return nil, err
		}
	} else {
		// Each branch is a backwards range lookup on the consumption index.
		// Grouping the entire history of every channel on every list view is expensive.
		var branches []string
		var args []any
		for _, id := range ids {
			for _, typ := range []int{LogTypeConsume, LogTypeError} {
				branches = append(branches, "SELECT * FROM (SELECT channel_id, created_at FROM logs WHERE channel_id = ? AND type = ? AND "+ownedCallFilter+" ORDER BY created_at DESC LIMIT 1) AS latest")
				args = append(args, id, typ)
			}
		}
		if err := db.Raw(strings.Join(branches, " UNION ALL "), args...).Scan(&rows).Error; err != nil {
			return nil, err
		}
	}
	for _, row := range rows {
		result[row.ChannelID] = max(result[row.ChannelID], row.CreatedAt)
	}
	return result, nil
}

// MissingOwnedRoutes compares the previous platform allocation with committed
// routing abilities. The result is for operators only.
func MissingOwnedRoutes(ctx context.Context, groups, models string) ([]string, error) {
	previous := Channel{Group: groups, Models: models}
	groupNames, modelNames := previous.GetGroups(), previous.GetModels()
	if len(groupNames) == 0 || len(modelNames) == 0 {
		return nil, nil
	}
	candidates := append([]string{}, modelNames...)
	for _, name := range modelNames {
		candidates = append(candidates, ratio_setting.RoutingMatchModelName(name))
	}
	var pairs []Ability
	err := DB.WithContext(ctx).Model(&Ability{}).Distinct("group", "model").
		Where("? IN ?", clause.Column{Name: "group"}, groupNames).Where("enabled = ? AND model IN ?", true, candidates).Find(&pairs).Error
	if err != nil {
		return nil, err
	}
	available := make(map[[2]string]bool, len(pairs))
	for _, pair := range pairs {
		available[[2]string{pair.Group, pair.Model}] = true
	}
	var missing []string
	for _, group := range groupNames {
		for _, name := range modelNames {
			if !available[[2]string{group, name}] && !available[[2]string{group, ratio_setting.RoutingMatchModelName(name)}] {
				missing = append(missing, group+" / "+name)
			}
		}
	}
	return missing, nil
}

type OwnedWindowCounts struct{ BeforeOK, BeforeError, AfterOK, AfterError int64 }

func OwnedChangeErrorCounts(ctx context.Context, id int, change int64) (OwnedWindowCounts, error) {
	var counts OwnedWindowCounts
	err := LOG_DB.WithContext(ctx).Model(&Log{}).Select(
		"COUNT(CASE WHEN created_at < ? AND type = ? THEN 1 END) AS before_ok, "+
			"COUNT(CASE WHEN created_at < ? AND type = ? THEN 1 END) AS before_error, "+
			"COUNT(CASE WHEN created_at >= ? AND type = ? THEN 1 END) AS after_ok, "+
			"COUNT(CASE WHEN created_at >= ? AND type = ? THEN 1 END) AS after_error",
		change, LogTypeConsume, change, LogTypeError, change, LogTypeConsume, change, LogTypeError).
		Where("channel_id = ? AND type IN ? AND created_at >= ? AND created_at < ?", id, []int{LogTypeConsume, LogTypeError}, change-300, change+300).
		Where(ownedCallFilter).Scan(&counts).Error
	return counts, err
}
