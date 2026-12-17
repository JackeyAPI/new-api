package model

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"

	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Channel struct {
	Id                 int     `json:"id"`
	OwnerUserID        int     `json:"owner_user_id" gorm:"not null;default:0;index"`
	OwnedApprovedAt    int64   `json:"owned_approved_at" gorm:"type:bigint"`
	PlatformBlocked    bool    `json:"platform_blocked" gorm:"not null;default:false"`
	Type               int     `json:"type" gorm:"default:0"`
	Key                string  `json:"key" gorm:"not null"`
	OpenAIOrganization *string `json:"openai_organization"`
	TestModel          *string `json:"test_model"`
	Status             int     `json:"status" gorm:"default:1"`
	Name               string  `json:"name" gorm:"index"`
	Weight             *uint   `json:"weight" gorm:"default:0"`
	CreatedTime        int64   `json:"created_time" gorm:"bigint"`
	TestTime           int64   `json:"test_time" gorm:"bigint"`
	ResponseTime       int     `json:"response_time"` // in milliseconds
	BaseURL            *string `json:"base_url" gorm:"column:base_url;default:''"`
	Other              string  `json:"other"`
	Balance            float64 `json:"balance"` // in USD
	BalanceUpdatedTime int64   `json:"balance_updated_time" gorm:"bigint"`
	Models             string  `json:"models"`
	Group              string  `json:"group" gorm:"type:varchar(64);default:'default'"`
	UsedQuota          int64   `json:"used_quota" gorm:"bigint;default:0"`
	ModelMapping       *string `json:"model_mapping" gorm:"type:text"`
	//MaxInputTokens     *int    `json:"max_input_tokens" gorm:"default:0"`
	StatusCodeMapping *string `json:"status_code_mapping" gorm:"type:varchar(1024);default:''"`
	Priority          *int64  `json:"priority" gorm:"bigint;default:0"`
	AutoBan           *int    `json:"auto_ban" gorm:"default:1"`
	OtherInfo         string  `json:"other_info"`
	Tag               *string `json:"tag" gorm:"index"`
	Setting           *string `json:"setting" gorm:"type:text"` // 渠道额外设置
	ParamOverride     *string `json:"param_override" gorm:"type:text"`
	HeaderOverride    *string `json:"header_override" gorm:"type:text"`
	Remark            *string `json:"remark" gorm:"type:varchar(255)" validate:"max=255"`
	// add after v0.8.5
	ChannelInfo ChannelInfo `json:"channel_info" gorm:"type:json"`

	OtherSettings string `json:"settings" gorm:"column:settings"` // 其他设置，存储azure版本等不需要检索的信息，详见dto.ChannelOtherSettings

	// cache info
	Keys          []string `json:"-" gorm:"-"`
	pollingCursor *atomic.Int64
	readSnapshot  *channelReadSnapshot
	// BalanceDetail is the last balance query in channel responses; see
	// GetBalanceDetail.
	BalanceDetail *ChannelBalanceDetail `json:"balance_detail,omitempty" gorm:"-"`
}

const ChannelStatusReasonAllKeysDisabled = "All keys are disabled"

type ChannelInfo struct {
	IsMultiKey             bool                  `json:"is_multi_key"`                        // 是否多Key模式
	MultiKeySize           int                   `json:"multi_key_size"`                      // 多Key模式下的Key数量
	MultiKeyStatusList     map[int]int           `json:"multi_key_status_list"`               // key状态列表，key index -> status
	MultiKeyDisabledReason map[int]string        `json:"multi_key_disabled_reason,omitempty"` // key禁用原因列表，key index -> reason
	MultiKeyDisabledTime   map[int]int64         `json:"multi_key_disabled_time,omitempty"`   // key禁用时间列表，key index -> time
	MultiKeyPollingIndex   int                   `json:"multi_key_polling_index"`             // 多Key模式下轮询的key索引
	MultiKeyMode           constant.MultiKeyMode `json:"multi_key_mode"`
}

type ChannelSortOptions struct {
	SortBy    string
	SortOrder string
	IDSort    bool
}

var channelSortColumns = map[string]string{
	"id":            "id",
	"name":          "name",
	"priority":      "priority",
	"balance":       "balance",
	"response_time": "response_time",
	"test_time":     "test_time",
}

func NewChannelSortOptions(sortBy string, sortOrder string, idSort bool) ChannelSortOptions {
	normalizedSortBy := strings.ToLower(strings.TrimSpace(sortBy))
	normalizedSortOrder := strings.ToLower(strings.TrimSpace(sortOrder))
	if _, ok := channelSortColumns[normalizedSortBy]; !ok {
		normalizedSortBy = ""
		normalizedSortOrder = ""
	} else if normalizedSortOrder != "asc" {
		normalizedSortOrder = "desc"
	}

	return ChannelSortOptions{
		SortBy:    normalizedSortBy,
		SortOrder: normalizedSortOrder,
		IDSort:    idSort,
	}
}

func (options ChannelSortOptions) Apply(query *gorm.DB) *gorm.DB {
	if columnName, ok := channelSortColumns[options.SortBy]; ok {
		column := clause.Column{Name: columnName}
		if columnName == "priority" {
			// Routing treats a missing priority as zero on every database.
			column = clause.Column{Name: "COALESCE(priority, 0)", Raw: true}
		}
		return query.Order(clause.OrderByColumn{
			Column: column,
			Desc:   options.SortOrder != "asc",
		}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true})
	}
	if options.IDSort {
		return query.Order(clause.OrderByColumn{
			Column: clause.Column{Name: "id"},
			Desc:   true,
		})
	}
	return query.Order(clause.OrderByColumn{
		Column: clause.Column{Name: "COALESCE(priority, 0)", Raw: true},
		Desc:   true,
	}).Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true})
}

func resolveChannelSortOptions(idSort bool, sortOptions []ChannelSortOptions) ChannelSortOptions {
	if len(sortOptions) == 0 {
		return NewChannelSortOptions("", "", idSort)
	}
	options := sortOptions[0]
	options.IDSort = options.IDSort || idSort
	return options
}

func NormalizeChannelGroupFilter(group string) string {
	group = strings.TrimSpace(group)
	if group == "" || strings.EqualFold(group, "all") || strings.EqualFold(group, "null") {
		return ""
	}
	return group
}

func channelGroupFilterCondition(groupCol string) string {
	if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		return `CONCAT(',', ` + groupCol + `, ',') LIKE ? ESCAPE '!'`
	}
	return `(',' || ` + groupCol + ` || ',') LIKE ? ESCAPE '!'`
}

func channelGroupFilterPattern(group string) string {
	group = strings.NewReplacer(
		"!", "!!",
		"%", "!%",
		"_", "!_",
	).Replace(group)
	return "%," + group + ",%"
}

func ApplyChannelGroupFilter(query *gorm.DB, group string) *gorm.DB {
	group = NormalizeChannelGroupFilter(group)
	if group == "" {
		return query
	}
	return query.Where(channelGroupFilterCondition(query.Statement.Quote("group")), channelGroupFilterPattern(group))
}

// Value implements driver.Valuer interface
// 必须返回 string 而非 []byte:PG simple protocol 下 []byte 参数按 bytea
// 编码,写 json 列会触发 SQLSTATE 22P02。
func (c ChannelInfo) Value() (driver.Value, error) {
	b, err := common.Marshal(&c)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// Scan implements sql.Scanner interface
func (c *ChannelInfo) Scan(value any) error {
	return common.Unmarshal(jsonScanBytes(value), c)
}

func (channel *Channel) GetKeys() []string {
	if channel.Key == "" {
		return []string{}
	}
	if len(channel.Keys) > 0 {
		return channel.Keys
	}
	trimmed := strings.TrimSpace(channel.Key)
	// If the key starts with '[', try to parse it as a JSON array (e.g., for Vertex AI scenarios)
	if strings.HasPrefix(trimmed, "[") {
		var arr []json.RawMessage
		if err := common.Unmarshal([]byte(trimmed), &arr); err == nil {
			res := make([]string, len(arr))
			for i, v := range arr {
				res[i] = string(v)
			}
			return res
		}
	}
	// Otherwise, fall back to splitting by newline
	keys := strings.Split(strings.Trim(channel.Key, "\n"), "\n")
	return keys
}

func (channel *Channel) GetNextEnabledKey() (string, int, *types.NewAPIError) {
	// If not in multi-key mode, return the original key string directly.
	if !channel.ChannelInfo.IsMultiKey {
		return channel.Key, 0, nil
	}

	// Obtain all keys (split by \n)
	keys := channel.GetKeys()
	if len(keys) == 0 {
		// No keys available, return error, should disable the channel
		return "", 0, types.NewError(errors.New("no keys available"), types.ErrorCodeChannelNoAvailableKey)
	}

	// Published snapshots never share the management lock (including its
	// audit I/O). CAS preserves round-robin order across cache generations.
	if snap := channel.readSnapshot; snap != nil {
		enabled := snap.enabled
		if len(enabled) == 0 {
			return "", 0, types.NewError(errors.New("no enabled keys"), types.ErrorCodeChannelNoAvailableKey)
		}
		switch channel.ChannelInfo.MultiKeyMode {
		case constant.MultiKeyModeRandom:
			i := enabled[rand.Intn(len(enabled))]
			return keys[i], i, nil
		case constant.MultiKeyModePolling:
			if cursor := channel.pollingCursor; cursor != nil {
				for {
					old := cursor.Load()
					pos, _ := slices.BinarySearch(enabled, int(old))
					i := enabled[pos%len(enabled)]
					if cursor.CompareAndSwap(old, int64((i+1)%len(keys))) {
						return keys[i], i, nil
					}
				}
			}
		default:
			return keys[enabled[0]], enabled[0], nil
		}
	}

	lock := GetChannelPollingLock(channel.Id)
	lock.Lock()
	defer lock.Unlock()

	statusList := channel.ChannelInfo.MultiKeyStatusList
	// helper to get key status, default to enabled when missing
	getStatus := func(idx int) int {
		if statusList == nil {
			return common.ChannelStatusEnabled
		}
		if status, ok := statusList[idx]; ok {
			return status
		}
		return common.ChannelStatusEnabled
	}

	// Collect indexes of enabled keys
	enabledIdx := make([]int, 0, len(keys))
	for i := range keys {
		if getStatus(i) == common.ChannelStatusEnabled {
			enabledIdx = append(enabledIdx, i)
		}
	}
	// If no specific status list or none enabled, return an explicit error so caller can
	// properly handle a channel with no available keys (e.g. mark channel disabled).
	// Returning the first key here caused requests to keep using an already-disabled key.
	if len(enabledIdx) == 0 {
		return "", 0, types.NewError(errors.New("no enabled keys"), types.ErrorCodeChannelNoAvailableKey)
	}

	switch channel.ChannelInfo.MultiKeyMode {
	case constant.MultiKeyModeRandom:
		// Randomly pick one enabled key
		selectedIdx := enabledIdx[rand.Intn(len(enabledIdx))]
		return keys[selectedIdx], selectedIdx, nil
	case constant.MultiKeyModePolling:
		start := channel.ChannelInfo.MultiKeyPollingIndex
		cursor := channel.pollingCursor
		if common.MemoryCacheEnabled && cursor == nil {
			if cached, err := CacheGetChannel(channel.Id); err == nil && cached.Key == channel.Key {
				cursor = cached.pollingCursor
			}
		}
		if cursor != nil {
			start = int(cursor.Load())
		} else if !common.MemoryCacheEnabled {
			info, err := CacheGetChannelInfo(channel.Id)
			if err != nil {
				return "", 0, types.NewError(err, types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
			}
			start = info.MultiKeyPollingIndex
		}
		if start < 0 || start >= len(keys) {
			start = 0
		}
		for i := range keys {
			idx := (start + i) % len(keys)
			if getStatus(idx) == common.ChannelStatusEnabled {
				// update polling index for next call (point to the next position)
				next := (idx + 1) % len(keys)
				if cursor != nil {
					cursor.Store(int64(next))
				} else if !common.MemoryCacheEnabled {
					channel.ChannelInfo.MultiKeyPollingIndex = next
					_ = channel.SaveChannelInfo()
				}
				return keys[idx], idx, nil
			}
		}
		// Fallback – should not happen, but return first enabled key
		return keys[enabledIdx[0]], enabledIdx[0], nil
	default:
		// Unknown mode, default to first enabled key (or original key string)
		return keys[enabledIdx[0]], enabledIdx[0], nil
	}
}

func (channel *Channel) SaveChannelInfo() error {
	if channel.OwnerUserID != 0 {
		// Another node may have rotated the credentials since the request
		// selected this channel. Only the cursor of an unchanged key set is ours.
		_, err := UpdateChannelOtherInfo(channel.Id, func(stored *Channel) (map[string]any, error) {
			if stored.Key != channel.Key || stored.ChannelInfo.MultiKeyMode != constant.MultiKeyModePolling {
				return nil, nil
			}
			stored.ChannelInfo.MultiKeyPollingIndex = channel.ChannelInfo.MultiKeyPollingIndex
			return map[string]any{"channel_info": stored.ChannelInfo}, nil
		})
		return err
	}
	return DB.Model(channel).Update("channel_info", channel.ChannelInfo).Error
}

func channelRouteNames(value string) []string {
	result := make([]string, 0)
	for part := range strings.SplitSeq(value, ",") {
		if name := strings.TrimSpace(part); name != "" {
			result = append(result, name)
		}
	}
	return result
}

// NormalizeOwnedChannelModels validates each model name for every partner
// channel writer, including platform and bulk model changes.
func NormalizeOwnedChannelModels(raw string) (string, error) {
	seen := make(map[string]bool)
	var names []string
	for part := range strings.SplitSeq(raw, ",") {
		name := strings.TrimSpace(part)
		if name == "" || seen[name] {
			continue
		}
		if len(name) > 255 || strings.ContainsAny(name, "\x00\r\n") {
			return "", common.NewMessage("Invalid parameters")
		}
		names = append(names, name)
		seen[name] = true
	}
	return strings.Join(names, ","), nil
}

func (channel *Channel) GetModels() []string {
	return channelRouteNames(channel.Models)
}

func (channel *Channel) GetGroups() []string {
	return channelRouteNames(channel.Group)
}

func (channel *Channel) GetOtherInfo() map[string]any {
	otherInfo := make(map[string]any)
	if channel.OtherInfo != "" {
		err := common.Unmarshal([]byte(channel.OtherInfo), &otherInfo)
		if err != nil {
			common.SysLog(common.LogText("failed to unmarshal other info: channel_id=%d, tag=%s, name=%s, error=%v", channel.Id, channel.GetTag(), channel.Name, err))
		}
	}
	return otherInfo
}

func (channel *Channel) SetOtherInfo(otherInfo map[string]any) {
	otherInfoBytes, err := json.Marshal(otherInfo)
	if err != nil {
		common.SysLog(common.LogText("failed to marshal other info: channel_id=%d, tag=%s, name=%s, error=%v", channel.Id, channel.GetTag(), channel.Name, err))
		return
	}
	channel.OtherInfo = string(otherInfoBytes)
}

func (channel *Channel) GetTag() string {
	if channel.Tag == nil {
		return ""
	}
	return *channel.Tag
}

func (channel *Channel) SetTag(tag string) {
	channel.Tag = &tag
}

func (channel *Channel) GetAutoBan() bool {
	if channel.AutoBan == nil {
		return false
	}
	return *channel.AutoBan == 1
}

// ErrChannelOtherInfoBusy reports a channel whose other_info other writers
// kept changing through every attempt of UpdateChannelOtherInfo.
var ErrChannelOtherInfoBusy = errors.New("channel other_info kept changing during the update")

const channelOtherInfoAttempts = 5

// UpdateChannelOtherInfo runs update on the stored channel and writes the
// other_info it leaves, with the columns update returns, only while the
// stored other_info is still the one read. When another writer, on any node,
// changed it in between, the channel is read again and update runs on that,
// so neither change is lost: update may run more than once and must not wait
// on the network. It returns nil to write nothing, and written reports a
// write. Only the returned columns and other_info are written, so a stale
// read never puts back the key, counters or settings. On SQLite, which serves
// one node, the channel's key lock also keeps the locked updates of this
// process out.
func UpdateChannelOtherInfo(channelID int, update func(channel *Channel) (map[string]any, error)) (written bool, err error) {
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		lock := sqliteChannelKeyLock(channelID)
		lock.Lock()
		defer lock.Unlock()
	}
	for range channelOtherInfoAttempts {
		var channel Channel
		if err := DB.First(&channel, "id = ?", channelID).Error; err != nil {
			return false, err
		}
		if channel.OwnerUserID != 0 {
			return updateOwnedChannelOtherInfo(channelID, update)
		}
		read := channel.OtherInfo
		updates, err := update(&channel)
		if err != nil || updates == nil {
			return false, err
		}
		updates["other_info"] = channel.OtherInfo
		query := DB.Model(&Channel{}).Where("id = ?", channelID)
		if read == "" {
			query = query.Where("(other_info IS NULL OR other_info = ?)", "")
		} else {
			query = query.Where("other_info = ?", read)
		}
		result := query.Updates(updates)
		if result.Error != nil {
			return false, result.Error
		}
		if result.RowsAffected > 0 {
			return true, nil
		}
		// MySQL counts changed rows only: when other_info is still the one
		// read, the row matched and already held every value written.
		if common.UsingMainDatabase(common.DatabaseTypeMySQL) && channel.OtherInfo == read {
			var stored Channel
			if err := DB.Select("other_info").First(&stored, "id = ?", channelID).Error; err != nil {
				return false, err
			}
			if stored.OtherInfo == read {
				return true, nil
			}
		}
	}
	return false, ErrChannelOtherInfoBusy
}

// Owned channels may also change through their owner's key controls. Keep
// other-info updates and any resulting routing status under the same row lock.
// The caller already holds the matching SQLite key lock.
func updateOwnedChannelOtherInfo(channelID int, update func(channel *Channel) (map[string]any, error)) (bool, error) {
	written := false
	err := DB.Transaction(func(tx *gorm.DB) error {
		var channel Channel
		if err := lockForUpdate(tx).Take(&channel, channelID).Error; err != nil {
			return err
		}
		status := channel.Status
		updates, err := update(&channel)
		if err != nil || updates == nil {
			return err
		}
		updates["other_info"] = channel.OtherInfo
		if err := tx.Model(&Channel{}).Where("id = ?", channelID).Updates(updates).Error; err != nil {
			return err
		}
		if _, writesStatus := updates["status"]; writesStatus && channel.Status != status {
			if err := tx.Model(&Ability{}).Where("channel_id = ?", channelID).
				Update("enabled", channel.routingEnabled()).Error; err != nil {
				return err
			}
		}
		if _, writesStatus := updates["status"]; writesStatus {
			if err := BumpChannelSyncInTx(tx); err != nil {
				return err
			}
		}
		written = true
		return nil
	})
	return written && err == nil, err
}

func GetAllChannels(startIdx int, num int, selectAll bool, idSort bool, sortOptions ...ChannelSortOptions) ([]*Channel, error) {
	var channels []*Channel
	var err error
	order := resolveChannelSortOptions(idSort, sortOptions)
	if selectAll {
		err = order.Apply(DB).Find(&channels).Error
	} else {
		err = order.Apply(DB).Limit(num).Offset(startIdx).Omit("key").Find(&channels).Error
	}
	return channels, err
}

func GetChannelsByTag(tag string, idSort bool, selectAll bool, sortOptions ...ChannelSortOptions) ([]*Channel, error) {
	return ChannelOwnerScope{}.GetChannelsByTag(tag, idSort, selectAll, sortOptions...)
}

func (scope ChannelOwnerScope) GetChannelsByTag(tag string, idSort bool, selectAll bool, sortOptions ...ChannelSortOptions) ([]*Channel, error) {
	var channels []*Channel
	order := resolveChannelSortOptions(idSort, sortOptions)
	query := order.Apply(scope.Apply(DB.Where("tag = ?", tag)))
	if !selectAll {
		query = query.Omit("key")
	}
	err := query.Find(&channels).Error
	return channels, err
}

func SearchChannels(keyword string, group string, model string, idSort bool, sortOptions ...ChannelSortOptions) ([]*Channel, error) {
	return ChannelOwnerScope{}.SearchChannels(keyword, group, model, idSort, sortOptions...)
}

func (scope ChannelOwnerScope) SearchChannels(keyword string, group string, model string, idSort bool, sortOptions ...ChannelSortOptions) ([]*Channel, error) {
	var channels []*Channel
	order := resolveChannelSortOptions(idSort, sortOptions)
	baseQuery := scope.channelSearch(keyword, group, model)
	err := order.Apply(baseQuery).Find(&channels).Error
	if err != nil {
		return nil, err
	}
	return channels, nil
}

// GetChannelById loads a channel directly from the database, bypassing the
// in-memory channel cache.
//
// WARNING: do NOT call this on request hot paths (middleware, distribution,
// relay submit/retry, polling). Every call is a synchronous DB query and will
// not see cache-only state. Use CacheGetChannel instead: it serves from the
// in-memory cache and falls back to this function automatically when
// MemoryCacheEnabled is false. Direct use is appropriate only where fresh DB
// state is required, e.g. admin CRUD, channel testing, or cache (re)building.
func GetChannelById(id int, selectAll bool) (*Channel, error) {
	channel := &Channel{Id: id}
	var err error = nil
	if selectAll {
		err = DB.First(channel, "id = ?", id).Error
	} else {
		err = DB.Omit("key").First(channel, "id = ?", id).Error
	}
	if err != nil {
		return nil, err
	}
	return channel, nil
}

func BatchInsertChannels(channels []Channel) error {
	if len(channels) == 0 {
		return nil
	}
	tx := DB.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
			panic(r)
		}
	}()

	// Keep each chunk backed by channels so generated IDs reach the caller.
	for chunk := range slices.Chunk(channels, 50) {
		if err := tx.Create(&chunk).Error; err != nil {
			tx.Rollback()
			return err
		}
		for _, channel_ := range chunk {
			if err := channel_.AddAbilities(tx); err != nil {
				tx.Rollback()
				return err
			}
		}
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	BumpSyncTopic(SyncTopicChannels)
	return nil
}

func BatchDeleteChannels(ids []int) (int64, error) {
	return DeleteChannelRecords(context.Background(), ids, nil)
}

// DeleteChannelRecords executes the hook on the locked configuration before
// deleting the channel and its abilities. A hook failure rolls back the batch.
func DeleteChannelRecords(ctx context.Context, ids []int, beforeDelete func(*gorm.DB, *Channel) error) (int64, error) {
	return ChannelOwnerScope{}.DeleteChannelRecords(ctx, ids, beforeDelete)
}
func (scope ChannelOwnerScope) DeleteChannelRecords(ctx context.Context, ids []int, beforeDelete func(*gorm.DB, *Channel) error) (int64, error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	var count int64
	var supplier bool
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for chunk := range slices.Chunk(slices.Compact(ids), 200) {
			var rows []Channel
			if err := scope.Apply(lockForUpdate(tx)).Where("id IN ?", chunk).Order("id").Find(&rows).Error; err != nil {
				return err
			}
			if scope.OwnerID != nil && len(rows) != len(chunk) {
				return gorm.ErrRecordNotFound
			}
			for i := range rows {
				supplier = supplier || rows[i].OwnerUserID != 0
				if beforeDelete != nil {
					if err := beforeDelete(tx, &rows[i]); err != nil {
						return err
					}
				}
			}
			result := scope.Apply(tx).Where("id IN ?", chunk).Delete(&Channel{})
			if result.Error != nil {
				return result.Error
			}
			count += result.RowsAffected
			if err := tx.Where("channel_id IN ?", chunk).Delete(&Ability{}).Error; err != nil {
				return err
			}
		}
		if supplier {
			return BumpChannelSyncInTx(tx)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if !supplier && count > 0 {
		BumpSyncTopic(SyncTopicChannels)
	}
	return count, nil
}

func (channel *Channel) GetPriority() int64 {
	if channel.Priority == nil {
		return 0
	}
	return *channel.Priority
}

func (channel *Channel) GetWeight() int {
	if channel.Weight == nil {
		return 0
	}
	return int(*channel.Weight)
}

func (channel *Channel) GetBaseURL() string {
	if channel.BaseURL == nil {
		// Relay and retry must resolve the same origin. Only native OpenAI
		// opts into a default for NULL. Keep other providers fail-closed.
		if channel.Type == constant.ChannelTypeOpenAI {
			return constant.GetChannelBaseURL(channel.Type)
		}
		return ""
	}
	url := *channel.BaseURL
	if url == "" {
		url = constant.GetChannelBaseURL(channel.Type)
	}
	return url
}

func (channel *Channel) GetModelMapping() string {
	if channel.ModelMapping == nil {
		return ""
	}
	return *channel.ModelMapping
}

func (channel *Channel) GetStatusCodeMapping() string {
	if channel.StatusCodeMapping == nil {
		return ""
	}
	return *channel.StatusCodeMapping
}

func (channel *Channel) Insert() error {
	var err error
	err = DB.Create(channel).Error
	if err != nil {
		return err
	}
	defer BumpSyncTopic(SyncTopicChannels)
	err = channel.AddAbilities(nil)
	return err
}

// Update writes an edited channel, all but its key: a key changes only through
// UpdateChannelLocked, so an edit never writes back a key a refresh replaced
// after the edit read it.
func (channel *Channel) Update() error {
	// If this is a multi-key channel, recalculate MultiKeySize based on the stored key list to avoid inconsistency after editing keys
	if channel.ChannelInfo.IsMultiKey {
		var keyStr string
		if existing, err := GetChannelById(channel.Id, true); err == nil {
			keyStr = existing.Key
		}
		// Parse the key list (supports newline separation or JSON array)
		keys := []string{}
		if keyStr != "" {
			trimmed := strings.TrimSpace(keyStr)
			if strings.HasPrefix(trimmed, "[") {
				var arr []json.RawMessage
				if err := common.Unmarshal([]byte(trimmed), &arr); err == nil {
					keys = make([]string, len(arr))
					for i, v := range arr {
						keys[i] = string(v)
					}
				}
			}
			if len(keys) == 0 { // fallback to newline split
				keys = strings.Split(strings.Trim(keyStr, "\n"), "\n")
			}
		}
		channel.ChannelInfo.MultiKeySize = len(keys)
		// Clean up status data that exceeds the new key count to prevent index out of range
		if channel.ChannelInfo.MultiKeyStatusList != nil {
			for idx := range channel.ChannelInfo.MultiKeyStatusList {
				if idx >= channel.ChannelInfo.MultiKeySize {
					delete(channel.ChannelInfo.MultiKeyStatusList, idx)
				}
			}
		}
	}
	var err error
	err = DB.Model(channel).Omit("key").Updates(channel).Error
	if err != nil {
		return err
	}
	defer BumpSyncTopic(SyncTopicChannels)
	DB.Model(channel).First(channel, "id = ?", channel.Id)
	err = channel.UpdateAbilities(nil)
	return err
}

// UpdateOwnedRouting writes platform configuration separately from an owner's
// key state. Rebuild the routing abilities from the committed channel status
// while holding the same row that orders changes to keys and status.
func (channel *Channel) UpdateOwnedRouting() error {
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		lock := sqliteChannelKeyLock(channel.Id)
		lock.Lock()
		defer lock.Unlock()
	}
	var stored Channel
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := lockForUpdate(tx).Select("id").Take(&stored, channel.Id).Error; err != nil {
			return err
		}
		if err := tx.Model(&Channel{}).Where("id = ?", channel.Id).
			Omit("id", "owner_user_id", "key", "channel_info", "status", "platform_blocked", "other_info").Updates(channel).Error; err != nil {
			return err
		}
		if err := tx.Take(&stored, channel.Id).Error; err != nil {
			return err
		}
		return stored.UpdateAbilities(tx)
	})
	if err != nil {
		return err
	}
	*channel = stored
	BumpSyncTopic(SyncTopicChannels)
	return nil
}

func (channel *Channel) UpdateResponseTime(responseTime int64) {
	err := DB.Model(channel).Select("response_time", "test_time").Updates(Channel{
		TestTime:     common.GetTimestamp(),
		ResponseTime: int(responseTime),
	}).Error
	if err != nil {
		common.SysLog(common.LogText("failed to update response time: channel_id=%d, error=%v", channel.Id, err))
	}
}

func (channel *Channel) UpdateBalance(balance float64) {
	err := DB.Model(channel).Select("balance_updated_time", "balance").Updates(Channel{
		BalanceUpdatedTime: common.GetTimestamp(),
		Balance:            balance,
	}).Error
	if err != nil {
		common.SysLog(common.LogText("failed to update balance: channel_id=%d, error=%v", channel.Id, err))
	}
}

func (channel *Channel) Delete() error {
	if channel.Id <= 0 {
		return gorm.ErrMissingWhereClause
	}
	_, err := BatchDeleteChannels([]int{channel.Id})
	return err
}

// Fixed stripes cannot be evicted while held. Only offline/management
// operations use these locks, never the immutable cached key selector.
var channelPollingLocks [4096]sync.Mutex

func GetChannelPollingLock(channelId int) *sync.Mutex {
	return &channelPollingLocks[uint(channelId)%uint(len(channelPollingLocks))]
}

// Kept for callers of the old API. Stripes have bounded process lifetime.
func CleanupChannelPollingLocks() {}

var sqlitePluginRefreshLocks [4096]struct {
	once sync.Once
	lock chan struct{}
}

// pluginRefreshLockSpace is the first key of the PostgreSQL advisory locks of
// credential refreshes; the channel id is the second.
const pluginRefreshLockSpace = 0x6e617069

// WithPluginCredentialRefreshLock runs refresh while no other node or
// goroutine refreshes a credential of the channel, so a refresh token goes out
// once even when several nodes need a fresh credential at the same time. MySQL
// holds a named lock and PostgreSQL a transaction advisory lock, each on a
// connection of its own, and SQLite, which serves one node, a process lock.
// None of them locks the channel row: no writer of the channel waits for the
// network call refresh makes. ctx bounds the wait for the lock only.
func WithPluginCredentialRefreshLock(ctx context.Context, channelID int, refresh func() error) error {
	switch {
	case common.UsingMainDatabase(common.DatabaseTypeMySQL):
		name := fmt.Sprintf("new-api:plugin-refresh:%d", channelID)
		wait := 0
		if deadline, ok := ctx.Deadline(); ok {
			wait = max(int(time.Until(deadline)/time.Second), 0)
		}
		return DB.WithContext(ctx).Connection(func(conn *gorm.DB) error {
			var acquired sql.NullInt64
			if err := conn.Raw("SELECT GET_LOCK(?, ?)", name, wait).Row().Scan(&acquired); err != nil {
				return err
			}
			if acquired.Int64 != 1 {
				return ErrPluginRefreshLockTimeout
			}
			// The lock belongs to this connection until released, whatever
			// happened to ctx meanwhile.
			defer conn.WithContext(context.Background()).Exec("DO RELEASE_LOCK(?)", name)
			return refresh()
		})
	case common.UsingMainDatabase(common.DatabaseTypePostgreSQL):
		// The commit releases the lock; it must not fail because ctx ended
		// while refresh ran.
		return DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.WithContext(ctx).Exec("SELECT pg_advisory_xact_lock(?, ?)", pluginRefreshLockSpace, channelID).Error; err != nil {
				return err
			}
			return refresh()
		})
	default:
		slot := &sqlitePluginRefreshLocks[uint(channelID)%uint(len(sqlitePluginRefreshLocks))]
		slot.once.Do(func() { slot.lock = make(chan struct{}, 1) })
		lock := slot.lock
		select {
		case lock <- struct{}{}:
		case <-ctx.Done():
			return ErrPluginRefreshLockTimeout
		}
		defer func() { <-lock }()
		return refresh()
	}
}

// ErrPluginRefreshLockTimeout reports a credential refresh that waited for
// another refresh of the channel longer than it may.
var ErrPluginRefreshLockTimeout = errors.New("timed out waiting for another credential refresh of the channel")

func handlerMultiKeyUpdate(channel *Channel, usingKey string, status int, reason string) {
	keys := channel.GetKeys()
	if len(keys) == 0 {
		channel.Status = status
	} else {
		keyIndex := -1
		for i, key := range keys {
			if key == usingKey {
				keyIndex = i
				break
			}
		}
		if keyIndex < 0 {
			if usingKey != "" {
				common.SysLog(common.LogText("failed to update multi-key status: channel_id=%d, using key not found", channel.Id))
				return
			}
			channel.Status = status
			info := channel.GetOtherInfo()
			info["status_reason"] = reason
			info["status_time"] = common.GetTimestamp()
			channel.SetOtherInfo(info)
			return
		}
		if channel.ChannelInfo.MultiKeyStatusList == nil {
			channel.ChannelInfo.MultiKeyStatusList = make(map[int]int)
		}
		if status == common.ChannelStatusEnabled {
			delete(channel.ChannelInfo.MultiKeyStatusList, keyIndex)
		} else {
			channel.ChannelInfo.MultiKeyStatusList[keyIndex] = status
			if channel.ChannelInfo.MultiKeyDisabledReason == nil {
				channel.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
			}
			if channel.ChannelInfo.MultiKeyDisabledTime == nil {
				channel.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
			}
			channel.ChannelInfo.MultiKeyDisabledReason[keyIndex] = reason
			channel.ChannelInfo.MultiKeyDisabledTime[keyIndex] = common.GetTimestamp()
		}
		if !hasEnabledMultiKey(keys, channel.ChannelInfo.MultiKeyStatusList) {
			channel.Status = common.ChannelStatusAutoDisabled
			info := channel.GetOtherInfo()
			info["status_reason"] = ChannelStatusReasonAllKeysDisabled
			info["status_time"] = common.GetTimestamp()
			channel.SetOtherInfo(info)
		} else if status == common.ChannelStatusEnabled {
			channel.Status = common.ChannelStatusEnabled
		}
	}
}

func hasEnabledMultiKey(keys []string, statusList map[int]int) bool {
	for i := range keys {
		if statusList == nil {
			return true
		}
		status, ok := statusList[i]
		if !ok || status == common.ChannelStatusEnabled {
			return true
		}
	}
	return false
}

// UpdateChannelStatus records a request failure, a health check, or a platform
// action. A cached negative decision may suppress a duplicate failure. Every
// state transition is checked again against the stored credential and status.
func UpdateChannelStatus(channelId int, usingKey string, status int, reason string) bool {
	if usingKey != "" && status == common.ChannelStatusAutoDisabled {
		writer := false
		result, _, _ := repeatedChannelFailures.Do(strconv.Itoa(channelId)+":"+usingKey, func() (any, error) {
			writer = true
			return updateAndPublishChannelStatus(channelId, usingKey, status, reason), nil
		})
		return writer && result.(bool)
	}
	return updateAndPublishChannelStatus(channelId, usingKey, status, reason)
}

var repeatedChannelFailures singleflight.Group

func updateAndPublishChannelStatus(channelId int, usingKey string, status int, reason string) bool {
	changed, bump := persistChannelStatus(channelId, usingKey, status, reason)
	if changed {
		refreshChannelStatusCache(channelId)
		if bump {
			BumpSyncTopic(SyncTopicChannels)
		}
	}
	return changed
}

func persistChannelStatus(channelId int, usingKey string, status int, reason string) (bool, bool) {
	lock := GetChannelPollingLock(channelId)
	lock.Lock()
	defer lock.Unlock()

	if common.MemoryCacheEnabled && usingKey != "" && status == common.ChannelStatusAutoDisabled {
		if cached, err := CacheGetChannel(channelId); err == nil && cached.OwnerUserID != 0 &&
			cached.automaticFailureAlreadyApplied(usingKey) {
			return false, false
		}
	}

	bump := usingKey == "" && status != common.ChannelStatusAutoDisabled
	var updateLegacyAbility bool
	var enabled bool
	written, err := UpdateChannelOtherInfo(channelId, func(channel *Channel) (map[string]any, error) {
		updateLegacyAbility = false
		oldStatus := channel.Status
		manual := usingKey == "" && reason != "" && status != common.ChannelStatusAutoDisabled
		owned := channel.OwnerUserID != 0
		blocked := owned && manual && status == common.ChannelStatusManuallyDisabled
		changeBlock := owned && manual && channel.PlatformBlocked != blocked
		if oldStatus == common.ChannelStatusManuallyDisabled && (status == common.ChannelStatusAutoDisabled || (owned && !manual)) {
			return nil, nil
		}
		if owned && channel.PlatformBlocked && !manual {
			return nil, nil
		}
		if owned && usingKey != "" {
			if !slices.Contains(channel.GetKeys(), usingKey) || (status == common.ChannelStatusAutoDisabled && channel.automaticFailureAlreadyApplied(usingKey)) {
				return nil, nil
			}
		}
		overridesKeyExhaustion := manual && status == common.ChannelStatusManuallyDisabled &&
			channel.GetOtherInfo()["status_reason"] == ChannelStatusReasonAllKeysDisabled
		info := channel.GetOtherInfo()
		clearRecovery := (manual || oldStatus != status) && ClearSKU429Recovery(info)
		if oldStatus == status && !changeBlock && !overridesKeyExhaustion && !clearRecovery {
			return nil, nil
		}
		if status == common.ChannelStatusAutoDisabled && !common.IsMasterNode && channelPluginHasHook(channel, "scheduled") {
			bump = true
		}
		if channel.ChannelInfo.IsMultiKey {
			if clearRecovery {
				channel.SetOtherInfo(info)
			}
			handlerMultiKeyUpdate(channel, usingKey, status, reason)
		} else {
			info["status_reason"] = reason
			info["status_time"] = common.GetTimestamp()
			channel.SetOtherInfo(info)
			channel.Status = status
		}
		updates := map[string]any{"status": channel.Status}
		if changeBlock {
			channel.PlatformBlocked = blocked
			updates["platform_blocked"] = blocked
		}
		if channel.ChannelInfo.IsMultiKey {
			updates["channel_info"] = channel.ChannelInfo
		}
		if owned {
			bump = false
		} // Already published in the channel transaction.
		updateLegacyAbility = !owned && oldStatus != channel.Status
		enabled = channel.Status == common.ChannelStatusEnabled
		return updates, nil
	})
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			common.SysLog(common.LogText("failed to update channel status: channel_id=%d, status=%d, error=%v", channelId, status, err))
		}
		return false, false
	}
	if written && updateLegacyAbility {
		if err := UpdateAbilityStatus(channelId, enabled); err != nil {
			common.SysLog(common.LogText("failed to update ability status: channel_id=%d, error=%v", channelId, err))
		}
	}
	return written, bump
}

func (channel *Channel) automaticFailureAlreadyApplied(key string) bool {
	if !channel.ChannelInfo.IsMultiKey {
		return channel.Key == key && channel.Status != common.ChannelStatusEnabled
	}
	i := slices.Index(channel.GetKeys(), key)
	return i >= 0 && channel.ChannelInfo.MultiKeyStatusList[i] != 0 &&
		channel.ChannelInfo.MultiKeyStatusList[i] != common.ChannelStatusEnabled
}

// ChannelChangeHook runs after an update under the row lock; an error rolls back the batch.
type ChannelChangeHook func(*gorm.DB, *Channel, *Channel) error

func runChannelChangeHooks(tx *gorm.DB, before, after *Channel, hooks []ChannelChangeHook) error {
	for _, hook := range hooks {
		if err := hook(tx, before, after); err != nil {
			return err
		}
	}
	return nil
}

// SetPlatformChannelStatuses batches publication and reload for the entire
// selection. Missing and unchanged channel IDs are excluded from the result.
func SetPlatformChannelStatuses(ids []int, status int, reason string, hooks ...ChannelChangeHook) ([]int, error) {
	return ChannelOwnerScope{}.SetPlatformChannelStatuses(ids, status, reason, hooks...)
}
func (scope ChannelOwnerScope) SetPlatformChannelStatuses(ids []int, status int, reason string, hooks ...ChannelChangeHook) ([]int, error) {
	changed := make([]int, 0, len(ids))
	if len(ids) == 0 {
		return changed, nil
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		var channels []Channel
		if err := scope.Apply(lockForUpdate(tx)).Where("id IN ?", ids).Order("id").Find(&channels).Error; err != nil {
			return err
		}
		if scope.OwnerID != nil && len(channels) != len(ids) {
			return gorm.ErrRecordNotFound
		}
		for i := range channels {
			before := channels[i]
			written, err := setPlatformChannelStatus(tx, &channels[i], status, reason)
			if err != nil {
				return err
			}
			if written {
				if err := runChannelChangeHooks(tx, &before, &channels[i], hooks); err != nil {
					return err
				}
				changed = append(changed, channels[i].Id)
			}
		}
		if len(changed) > 0 {
			return BumpChannelSyncInTx(tx)
		}
		return nil
	})
	if err == nil && len(changed) > 0 {
		InitChannelCache()
	}
	return changed, err
}

const (
	SKU429RecoveryLeaseKey = "sku_429_recovery_lease"
	SKU429RecoveryPhaseKey = "sku_429_recovery_phase"
)

func ClearSKU429Recovery(info map[string]any) bool {
	_, hadLease := info[SKU429RecoveryLeaseKey]
	_, hadPhase := info[SKU429RecoveryPhaseKey]
	delete(info, SKU429RecoveryLeaseKey)
	delete(info, SKU429RecoveryPhaseKey)
	return CancelChannelAutomation(info) || hadLease || hadPhase
}

func setPlatformChannelStatus(tx *gorm.DB, channel *Channel, status int, reason string) (bool, error) {
	if status == common.ChannelStatusEnabled && strings.TrimSpace(channel.Key) == "" && !channelPluginHasHook(channel, "login") {
		return false, common.NewMessage("Channel #{{id}} cannot be enabled without an API key.", map[string]any{"id": channel.Id})
	}
	blocked := channel.OwnerUserID != 0 && status == common.ChannelStatusManuallyDisabled
	info := channel.GetOtherInfo()
	// A human can reassert the current paused status to cancel recovery.
	cancelledRecovery := ClearSKU429Recovery(info)
	if channel.Status == status && channel.PlatformBlocked == blocked && info["status_reason"] != ChannelStatusReasonAllKeysDisabled && !cancelledRecovery {
		return false, nil
	}
	channel.Status, channel.PlatformBlocked = status, blocked
	info["status_time"], info["status_reason"] = common.GetTimestamp(), reason
	channel.SetOtherInfo(info)
	if err := tx.Model(channel).Select("status", "other_info", "platform_blocked").Updates(channel).Error; err != nil {
		return false, err
	}
	err := tx.Model(&Ability{}).Where("channel_id = ?", channel.Id).Update("enabled", channel.routingEnabled()).Error
	return err == nil, err
}

// channelPluginHasHook reports a task plugin channel whose plugin exports
// hook. It reads the setting without GetSetting, which clears an invalid
// stored setting.
func channelPluginHasHook(ch *Channel, hook string) bool {
	var setting dto.ChannelSettings
	if ch.Type != constant.ChannelTypeTaskPlugin || ch.Setting == nil || common.UnmarshalJsonStr(*ch.Setting, &setting) != nil {
		return false
	}
	plugin, ok := jsplugin.DefaultRegistry.Get(setting.TaskPluginKey)
	return ok && plugin.HasProviderHook(hook)
}

func (scope ChannelOwnerScope) changeTaggedChannels(tag string, hooks []ChannelChangeHook, change func(*gorm.DB, *Channel) error) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var channels []Channel
		if err := scope.Apply(lockForUpdate(tx).Where("tag = ?", tag)).Order("id").Find(&channels).Error; err != nil {
			return err
		}
		for i := range channels {
			before := channels[i]
			if err := change(tx, &channels[i]); err != nil {
				return err
			}
			if err := runChannelChangeHooks(tx, &before, &channels[i], hooks); err != nil {
				return err
			}
		}
		if len(channels) > 0 {
			return BumpChannelSyncInTx(tx)
		}
		return nil
	})
}

func EnableChannelByTag(tag string, hooks ...ChannelChangeHook) error {
	return ChannelOwnerScope{}.EnableChannelByTag(tag, hooks...)
}

func (scope ChannelOwnerScope) EnableChannelByTag(tag string, hooks ...ChannelChangeHook) error {
	return scope.changeTaggedChannels(tag, hooks, func(tx *gorm.DB, channel *Channel) error {
		_, err := setPlatformChannelStatus(tx, channel, common.ChannelStatusEnabled, "manual tag operation")
		return err
	})
}

func DisableChannelByTag(tag string, hooks ...ChannelChangeHook) error {
	return ChannelOwnerScope{}.DisableChannelByTag(tag, hooks...)
}

func (scope ChannelOwnerScope) DisableChannelByTag(tag string, hooks ...ChannelChangeHook) error {
	return scope.changeTaggedChannels(tag, hooks, func(tx *gorm.DB, channel *Channel) error {
		_, err := setPlatformChannelStatus(tx, channel, common.ChannelStatusManuallyDisabled, "manual tag operation")
		return err
	})
}

func EditChannelByTag(tag string, newTag *string, modelMapping *string, models *string, group *string, priority *int64, weight *uint, paramOverride *string, headerOverride *string, hooks ...ChannelChangeHook) error {
	return ChannelOwnerScope{}.EditChannelByTag(tag, newTag, modelMapping, models, group, priority, weight, paramOverride, headerOverride, hooks...)
}

func (scope ChannelOwnerScope) EditChannelByTag(tag string, newTag *string, modelMapping *string, models *string, group *string, priority *int64, weight *uint, paramOverride *string, headerOverride *string, hooks ...ChannelChangeHook) error {
	return scope.changeTaggedChannels(tag, hooks, func(tx *gorm.DB, channel *Channel) error {
		if newTag != nil {
			channel.Tag = newTag
		}
		if modelMapping != nil {
			channel.ModelMapping = modelMapping
		}
		if models != nil && *models != "" {
			channel.Models = *models
			if channel.OwnerUserID != 0 {
				normalized, err := NormalizeOwnedChannelModels(*models)
				if err != nil {
					return err
				}
				channel.Models = normalized
			}
		}
		if group != nil && *group != "" {
			channel.Group = *group
		}
		if priority != nil {
			channel.Priority = priority
		}
		if weight != nil {
			channel.Weight = weight
		}
		if paramOverride != nil {
			channel.ParamOverride = paramOverride
		}
		if headerOverride != nil {
			channel.HeaderOverride = headerOverride
		}
		if err := tx.Model(channel).Select("tag", "model_mapping", "models", "group", "priority", "weight", "param_override", "header_override").Updates(channel).Error; err != nil {
			return err
		}
		return channel.UpdateAbilities(tx)
	})
}

func UpdateChannelUsedQuota(id int, quota int) {
	if common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeChannelUsedQuota, id, quota)
		return
	}
	updateChannelUsedQuota(id, quota)
}

func updateChannelUsedQuota(id int, quota int) {
	err := DB.Model(&Channel{}).Where("id = ?", id).Update("used_quota", gorm.Expr("used_quota + ?", quota)).Error
	if err != nil {
		common.SysLog(common.LogText("failed to update channel used quota: channel_id=%d, delta_quota=%d, error=%v", id, quota, err))
	}
}

func DeleteChannelByStatus(status int64) (int64, error) {
	result := DB.Where("status = ?", status).Delete(&Channel{})
	return result.RowsAffected, result.Error
}

func DeleteDisabledChannel() (int64, error) {
	channels, err := DeleteDisabledChannelRecords()
	return int64(len(channels)), err
}

// DeleteDisabledChannelRecords returns only committed removals so external
// credential revocation and WebSocket closure use the same row selection.
func DeleteDisabledChannelRecords() ([]*Channel, error) {
	var channels []*Channel
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := lockForUpdate(tx).Where("owner_user_id = 0 AND status IN ?", []int{common.ChannelStatusAutoDisabled, common.ChannelStatusManuallyDisabled}).
			Order("id").Find(&channels).Error; err != nil {
			return err
		}
		// A temporary automation pause is not consent to remove the channel.
		channels = slices.DeleteFunc(channels, protectChannelWeight)
		for chunk := range slices.Chunk(channels, 200) {
			ids := make([]int, len(chunk))
			for i, channel := range chunk {
				ids[i] = channel.Id
			}
			if err := tx.Where("channel_id IN ?", ids).Delete(&Ability{}).Error; err != nil {
				return err
			}
			if err := tx.Where("id IN ?", ids).Delete(&Channel{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(channels) > 0 {
		BumpSyncTopic(SyncTopicChannels)
	}
	return channels, nil
}

func GetPaginatedTags(offset int, limit int) ([]*string, error) {
	return GetPaginatedChannelTags(DB.Model(&Channel{}), offset, limit)
}

func GetPaginatedChannelTags(query *gorm.DB, offset int, limit int) ([]*string, error) {
	var tags []*string
	err := query.
		Select("DISTINCT tag").
		Where("tag is not null AND tag != ''").
		Order(clause.OrderByColumn{Column: clause.Column{Name: "tag"}}).
		Offset(offset).
		Limit(limit).
		Find(&tags).Error
	return tags, err
}

func SearchTags(keyword string, group string, model string, idSort bool) ([]*string, error) {
	return ChannelOwnerScope{}.SearchTags(keyword, group, model, idSort)
}

func (scope ChannelOwnerScope) SearchTags(keyword string, group string, model string, idSort bool) ([]*string, error) {
	var tags []*string
	order := "priority desc"
	if idSort {
		order = "id desc"
	}
	baseQuery := scope.channelSearch(keyword, group, model)
	subQuery := baseQuery.
		Select("tag").
		Where("tag != ''").
		Order(order)

	err := DB.Table("(?) as sub", subQuery).
		Select("DISTINCT tag").
		Find(&tags).Error

	if err != nil {
		return nil, err
	}

	return tags, nil
}

func (channel *Channel) ValidateSettings() error {
	channelParams := &dto.ChannelSettings{}
	if channel.Setting != nil && *channel.Setting != "" {
		err := common.Unmarshal([]byte(*channel.Setting), channelParams)
		if err != nil {
			return err
		}
	}
	if _, err := common.ParseProxyURLStrict(channelParams.Proxy); err != nil {
		return fmt.Errorf("invalid channel proxy: %w", err)
	}
	if err := channelParams.ValidateHTTPTransport(); err != nil {
		return err
	}
	channelOtherSettings := &dto.ChannelOtherSettings{}
	if channel.OtherSettings != "" {
		err := common.UnmarshalJsonStr(channel.OtherSettings, channelOtherSettings)
		if err != nil {
			return err
		}
	}
	if err := channelOtherSettings.ValidateToolLossPolicy(); err != nil {
		return err
	}
	if preset := common.GetAdvancedCustomPreset(channel.Type); preset != nil {
		channelOtherSettings.AdvancedCustom = preset
	}
	if constant.IsAdvancedCustomChannel(channel.Type) {
		if channelOtherSettings.AdvancedCustom == nil {
			return fmt.Errorf("advanced_custom is required")
		}
	}
	if channelOtherSettings.AdvancedCustom != nil {
		if err := channelOtherSettings.AdvancedCustom.Validate(); err != nil {
			return err
		}
	}
	if constant.IsAdvancedCustomChannel(channel.Type) && channelOtherSettings.UpstreamModelUpdateCheckEnabled {
		if _, ok := channelOtherSettings.AdvancedCustom.ModelListRoute(); !ok {
			return fmt.Errorf("advanced custom channels require a %s route when upstream model update checks are enabled", dto.AdvancedCustomModelListPath)
		}
	}
	return nil
}

func (channel *Channel) GetSetting() dto.ChannelSettings {
	setting := dto.ChannelSettings{}
	if channel.OwnerUserID != 0 {
		baseURL := channel.GetBaseURL()
		setting.OwnedBaseURL = &baseURL
	}
	if channel.Setting != nil && *channel.Setting != "" {
		err := common.Unmarshal([]byte(*channel.Setting), &setting)
		if err != nil {
			common.SysLog(common.LogText("failed to unmarshal setting: channel_id=%d, error=%v", channel.Id, err))
			setting = dto.ChannelSettings{OwnedBaseURL: setting.OwnedBaseURL}
		}
	}
	return setting
}

func (channel *Channel) SetSetting(setting dto.ChannelSettings) {
	settingBytes, err := common.Marshal(setting)
	if err != nil {
		common.SysLog(common.LogText("failed to marshal setting: channel_id=%d, error=%v", channel.Id, err))
		return
	}
	channel.Setting = common.GetPointer[string](string(settingBytes))
}

func (channel *Channel) GetOtherSettings() dto.ChannelOtherSettings {
	setting := dto.ChannelOtherSettings{}
	if channel.OtherSettings != "" {
		err := common.UnmarshalJsonStr(channel.OtherSettings, &setting)
		if err != nil {
			common.SysLog(common.LogText("failed to unmarshal setting: channel_id=%d, error=%v", channel.Id, err))
			setting = dto.ChannelOtherSettings{}
		}
	}
	if preset := common.GetAdvancedCustomPreset(channel.Type); preset != nil {
		setting.AdvancedCustom = preset
	}
	return setting
}

func (channel *Channel) SetOtherSettings(setting dto.ChannelOtherSettings) {
	settingBytes, err := common.Marshal(setting)
	if err != nil {
		common.SysLog(common.LogText("failed to marshal setting: channel_id=%d, error=%v", channel.Id, err))
		return
	}
	channel.OtherSettings = string(settingBytes)
}

func (channel *Channel) GetParamOverride() map[string]any {
	paramOverride := make(map[string]any)
	if channel.ParamOverride != nil && *channel.ParamOverride != "" {
		err := common.Unmarshal([]byte(*channel.ParamOverride), &paramOverride)
		if err != nil {
			common.SysLog(common.LogText("failed to unmarshal param override: channel_id=%d, error=%v", channel.Id, err))
		}
	}
	return paramOverride
}

func (channel *Channel) GetHeaderOverride() map[string]any {
	headerOverride := make(map[string]any)
	if channel.HeaderOverride != nil && *channel.HeaderOverride != "" {
		err := common.Unmarshal([]byte(*channel.HeaderOverride), &headerOverride)
		if err != nil {
			common.SysLog(common.LogText("failed to unmarshal header override: channel_id=%d, error=%v", channel.Id, err))
		}
	}
	return headerOverride
}

func GetChannelsByIds(ids []int) ([]*Channel, error) {
	var channels []*Channel
	err := DB.Where("id in (?)", ids).Find(&channels).Error
	return channels, err
}

func BatchSetChannelTag(ids []int, tag *string, hooks ...ChannelChangeHook) error {
	return ChannelOwnerScope{}.BatchSetChannelTag(ids, tag, hooks...)
}

func (scope ChannelOwnerScope) BatchSetChannelTag(ids []int, tag *string, hooks ...ChannelChangeHook) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var channels []Channel
		if err := scope.Apply(lockForUpdate(tx)).Where("id IN ?", ids).Order("id").Find(&channels).Error; err != nil {
			return err
		}
		if scope.OwnerID != nil && len(channels) != len(ids) {
			return gorm.ErrRecordNotFound
		}
		if len(channels) == 0 {
			return nil
		}
		if err := scope.Apply(tx.Model(&Channel{})).Where("id IN ?", ids).Update("tag", tag).Error; err != nil {
			return err
		}
		if err := tx.Model(&Ability{}).Where("channel_id IN ?", ids).Update("tag", tag).Error; err != nil {
			return err
		}
		for i := range channels {
			before := channels[i]
			channels[i].Tag = tag
			if err := runChannelChangeHooks(tx, &before, &channels[i], hooks); err != nil {
				return err
			}
		}
		return BumpChannelSyncInTx(tx)
	})
}

// CountAllChannels returns total channels in DB
func CountAllChannels() (int64, error) {
	var total int64
	err := DB.Model(&Channel{}).Count(&total).Error
	return total, err
}

// CountAllTags returns number of non-empty distinct tags
func CountAllTags() (int64, error) {
	return CountChannelTags(DB.Model(&Channel{}))
}

func CountChannelTags(query *gorm.DB) (int64, error) {
	var total int64
	err := query.Where("tag is not null AND tag != ''").Distinct("tag").Count(&total).Error
	return total, err
}

// Get channels of specified type with pagination
func GetChannelsByType(startIdx int, num int, idSort bool, channelType int) ([]*Channel, error) {
	var channels []*Channel
	order := "priority desc"
	if idSort {
		order = "id desc"
	}
	err := DB.Where("type = ?", channelType).Order(order).Limit(num).Offset(startIdx).Omit("key").Find(&channels).Error
	return channels, err
}

// Count channels of specific type
func CountChannelsByType(channelType int) (int64, error) {
	var count int64
	err := DB.Model(&Channel{}).Where("type = ?", channelType).Count(&count).Error
	return count, err
}

// Return map[type]count for all channels
func CountChannelsGroupByType() (map[int64]int64, error) {
	type result struct {
		Type  int64 `gorm:"column:type"`
		Count int64 `gorm:"column:count"`
	}
	var results []result
	err := DB.Model(&Channel{}).Select("type, count(*) as count").Group("type").Find(&results).Error
	if err != nil {
		return nil, err
	}
	counts := make(map[int64]int64)
	for _, r := range results {
		counts[r.Type] = r.Count
	}
	return counts, nil
}
