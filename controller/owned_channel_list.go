package controller

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Keep the standard supplier API and the dashboard on the same owner scope.
// Type counts are facets: they include every filter except the selected type.
type ownedChannelList struct {
	*common.PageInfo
	TypeCounts map[int]int `json:"type_counts"`
	grant      model.SupplierGrant
	rows       []model.Channel
}

type ownedChannelFilters struct {
	tag, group, keyword string
	channelType, status int
	sortBy, sortOrder   string
}

func parseOwnedChannelFilters(params url.Values, standard bool) (ownedChannelFilters, bool) {
	f := ownedChannelFilters{
		tag:         strings.TrimSpace(params.Get("tag")),
		group:       strings.TrimSpace(params.Get("group")),
		channelType: -1,
		sortBy:      strings.ToLower(strings.TrimSpace(params.Get("sort_by"))),
		sortOrder:   strings.ToLower(strings.TrimSpace(params.Get("sort_order"))),
	}
	for key, values := range params {
		field, _, array := strings.Cut(key, "[")
		switch field {
		case "tag", "group", "status", "type", "sort_by", "sort_order":
			if array || len(values) != 1 {
				return f, false
			}
		}
	}
	if params.Has("tag") && (f.tag == "" || !utf8.ValidString(f.tag) ||
		utf8.RuneCountInString(f.tag) > 255 || strings.ContainsAny(params.Get("tag"), "\x00\r\n")) {
		return f, false
	}
	// Only the standard client sends an empty group or all/null sentinel.
	if params.Has("group") && !(standard && params.Get("group") == "") {
		if f.group == "" || !utf8.ValidString(f.group) || len(f.group) > 64 || strings.ContainsAny(params.Get("group"), ",\x00\r\n") {
			return f, false
		}
	}
	if standard {
		f.group = model.NormalizeChannelGroupFilter(f.group)
		f.keyword = strings.ToLower(strings.TrimSpace(params.Get("keyword")))
	}
	rawType := params.Get("type")
	if params.Has("type") && !(standard && slices.Contains([]string{"", "-1", "all", "null"}, rawType)) {
		kind, err := strconv.Atoi(rawType)
		if err != nil || kind < 0 || !standard && kind == 0 {
			return f, false
		}
		f.channelType = kind
	}
	status := strings.ToLower(params.Get("status"))
	f.status = parseStatusFilter(status)
	if f.status < 0 && status != "" && !(standard && slices.Contains([]string{"all", "null", "-1"}, status)) {
		return f, false
	}
	if f.sortBy == "" {
		f.sortBy = "id"
	}
	return f, true
}

func listOwnedChannels(c *gin.Context, standard bool) (*ownedChannelList, bool) {
	// URL.Query would silently drop malformed filters.
	params, err := url.ParseQuery(c.Request.URL.RawQuery)
	f, valid := parseOwnedChannelFilters(params, standard)
	if err != nil || !valid {
		common.ApiErrorT(c, "Invalid parameters")
		return nil, false
	}
	query := applyChannelStatusFilter(supplierRows(c), f.status).Omit("key", "used_quota")
	if f.tag != "" {
		// A MySQL table may have a case- and accent-insensitive collation.
		if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
			query = query.Where("BINARY tag = BINARY ?", f.tag)
		} else {
			query = query.Where("tag = ?", f.tag)
		}
	}
	escape := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	if term := strings.TrimSpace(params.Get("name")); term != "" {
		pattern := "%" + escape.Replace(term) + "%"
		if id, err := strconv.Atoi(term); err == nil && id > 0 {
			query = query.Where("(id = ? OR name LIKE ? ESCAPE '!')", id, pattern)
		} else {
			query = query.Where("name LIKE ? ESCAPE '!'", pattern)
		}
	}
	if term := strings.TrimSpace(params.Get("model")); term != "" {
		query = query.Where("models LIKE ? ESCAPE '!'", "%"+escape.Replace(term)+"%")
	}
	result := &ownedChannelList{PageInfo: ownedChannelPage(c), TypeCounts: make(map[int]int), grant: supplierReadGrant(c)}
	if err := result.load(query, f); err != nil {
		common.ApiErrorT(c, "Failed to load channel")
		return nil, false
	}
	return result, true
}

func (list *ownedChannelList) load(query *gorm.DB, f ownedChannelFilters) error {
	// The default (including legacy id_sort) has always been descending ID.
	order := model.NewChannelSortOptions(f.sortBy, f.sortOrder, true)
	if f.group != "" || f.keyword != "" || f.sortBy == "weight" || f.sortBy == "priority" {
		return list.loadVisible(query, f, order)
	}

	var counts []struct{ Type, Total int }
	if err := query.Session(&gorm.Session{}).Select("type, count(*) AS total").Group("type").Scan(&counts).Error; err != nil {
		return err
	}
	for _, row := range counts {
		list.TypeCounts[row.Type] = row.Total
		if f.channelType < 0 || f.channelType == row.Type {
			list.Total += row.Total
		}
	}
	if f.channelType >= 0 {
		query = query.Where("type = ?", f.channelType)
	}
	return order.Apply(query).Limit(list.PageSize).Offset(list.GetStartIdx()).Find(&list.rows).Error
}

// Route visibility depends on the entire group set and the canonical upstream
// host. Filter and rank using the same visible values as the response, before
// pagination. Stream only the needed columns and hydrate at most one page.
func (list *ownedChannelList) loadVisible(query *gorm.DB, f ownedChannelFilters, order model.ChannelSortOptions) error {
	if f.group != "" && (!list.grant.Enabled || !slices.Contains(list.grant.Groups, f.group)) {
		return nil
	}
	routeSort := f.sortBy == "weight" || f.sortBy == "priority"
	candidates := query.Session(&gorm.Session{}).Select("id", "type", "owner_user_id", "name", "base_url", "group", "weight", "priority")
	if !routeSort {
		candidates = order.Apply(candidates)
	}
	cursor, err := candidates.Rows()
	if err != nil {
		return err
	}
	defer cursor.Close()
	type rankedID struct {
		id    int
		value int64
	}
	var matches []rankedID
	keywordID, _ := strconv.Atoi(f.keyword)
	for cursor.Next() {
		var ch model.Channel
		if err := candidates.ScanRows(cursor, &ch); err != nil {
			return err
		}
		if f.keyword != "" && ch.Id != keywordID &&
			!strings.Contains(strings.ToLower(ch.Name), f.keyword) &&
			!strings.Contains(strings.ToLower(visibleOwnedBaseURL(&ch)), f.keyword) {
			continue
		}
		var rank int64
		if f.group != "" || routeSort {
			group, weight, priority := visibleOwnedRoute(&ch, list.grant)
			if f.group != "" && !slices.Contains(strings.Split(group, ","), f.group) {
				continue
			}
			rank = priority
			if f.sortBy == "weight" {
				rank = int64(weight)
			}
		}
		list.TypeCounts[ch.Type]++
		if f.channelType >= 0 && f.channelType != ch.Type {
			continue
		}
		list.Total++
		if routeSort || list.Total > list.GetStartIdx() && list.Total <= list.GetEndIdx() {
			matches = append(matches, rankedID{ch.Id, rank})
		}
	}
	if err := cursor.Err(); err != nil {
		return err
	}
	if list.Total <= list.GetStartIdx() {
		return nil
	}
	if routeSort {
		slices.SortFunc(matches, func(a, b rankedID) int {
			if a.value == b.value {
				return cmp.Compare(b.id, a.id)
			}
			if f.sortOrder == "asc" {
				return cmp.Compare(a.value, b.value)
			}
			return cmp.Compare(b.value, a.value)
		})
		matches = matches[list.GetStartIdx():min(list.GetEndIdx(), list.Total)]
	}
	ids := make([]int, len(matches))
	positions := make(map[int]int, len(matches))
	for i, match := range matches {
		ids[i], positions[match.id] = match.id, i
	}
	if err := query.Where("id IN ?", ids).Find(&list.rows).Error; err != nil {
		return err
	}
	slices.SortFunc(list.rows, func(a, b model.Channel) int {
		return cmp.Compare(positions[a.Id], positions[b.Id])
	})
	return nil
}
