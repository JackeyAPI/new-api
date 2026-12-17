package model

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"gorm.io/gorm/clause"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// QuotaData 柱状图数据
type QuotaData struct {
	// Old rows remain NULL. Grouped reads sum historical and live rows, so a
	// rolling upgrade needs no rewrite of the existing hourly history.
	Bucket              *string `json:"-" gorm:"size:64;uniqueIndex:idx_dashboard_bucket"`
	Id                  int     `json:"id"`
	UserID              int     `json:"user_id" gorm:"index"`
	Username            string  `json:"username" gorm:"index:idx_qdt_model_user_name,priority:2;size:64;default:''"`
	ModelName           string  `json:"model_name" gorm:"index:idx_qdt_model_user_name,priority:1;size:64;default:''"`
	CreatedAt           int64   `json:"created_at" gorm:"bigint;index:idx_qdt_created_at,priority:2"`
	UseGroup            string  `json:"use_group" gorm:"index;size:64;default:''"`
	TokenID             int     `json:"token_id" gorm:"index;default:0"`
	ChannelID           int     `json:"channel_id" gorm:"index;default:0"`
	NodeName            string  `json:"node_name" gorm:"index;size:64;default:''"`
	TokenUsed           int     `json:"token_used" gorm:"default:0"`
	Count               int     `json:"count" gorm:"default:0"`
	Quota               int     `json:"quota" gorm:"default:0"`
	CacheReadTokens     int64   `json:"cache_read_tokens" gorm:"default:0"`
	CacheCreationTokens int64   `json:"cache_creation_tokens" gorm:"default:0"`
}

type QuotaDataLogParams struct {
	UserID              int
	Username            string
	ModelName           string
	Quota               int
	CreatedAt           int64
	TokenUsed           int
	CacheReadTokens     int64
	CacheCreationTokens int64
	UseGroup            string
	TokenID             int
	ChannelID           int
	NodeName            string
}

func UpdateQuotaData() {
	for {
		if common.DataExportEnabled {
			common.SysLog(common.LogText("updating dashboard data..."))
			SaveQuotaDataCache()
		}
		time.Sleep(time.Duration(common.DataExportInterval) * time.Minute)
	}
}

var CacheQuotaData = make(map[string]*QuotaData)
var CacheQuotaDataLock = sync.Mutex{}

func dashboardKey(quotaData *QuotaData) string {
	return fmt.Sprintf("%d\x00%s\x00%s\x00%d\x00%s\x00%d\x00%d\x00%s",
		quotaData.UserID,
		quotaData.Username,
		quotaData.ModelName,
		quotaData.CreatedAt,
		quotaData.UseGroup,
		quotaData.TokenID,
		quotaData.ChannelID,
		quotaData.NodeName,
	)
}
func logQuotaDataCache(quotaData *QuotaData) {
	key := dashboardKey(quotaData)
	count := quotaData.Count
	quota := quotaData.Quota
	tokenUsed := quotaData.TokenUsed
	cachedQuotaData, ok := CacheQuotaData[key]
	if ok {
		cachedQuotaData.Count += count
		cachedQuotaData.Quota += quota
		cachedQuotaData.TokenUsed += tokenUsed
		cachedQuotaData.CacheReadTokens += quotaData.CacheReadTokens
		cachedQuotaData.CacheCreationTokens += quotaData.CacheCreationTokens
		quotaData = cachedQuotaData
	}
	CacheQuotaData[key] = quotaData
}

func LogQuotaData(params QuotaDataLogParams) {
	// 只精确到小时
	createdAt := params.CreatedAt - (params.CreatedAt % 3600)
	quotaData := &QuotaData{
		UserID:              params.UserID,
		Username:            params.Username,
		ModelName:           params.ModelName,
		CreatedAt:           createdAt,
		UseGroup:            params.UseGroup,
		TokenID:             params.TokenID,
		ChannelID:           params.ChannelID,
		NodeName:            params.NodeName,
		Count:               1,
		Quota:               params.Quota,
		TokenUsed:           params.TokenUsed,
		CacheReadTokens:     max(0, params.CacheReadTokens),
		CacheCreationTokens: max(0, params.CacheCreationTokens),
	}

	CacheQuotaDataLock.Lock()
	defer CacheQuotaDataLock.Unlock()
	logQuotaDataCache(quotaData)
}

func SaveQuotaDataCache() {
	if err := FlushQuotaDataContext(context.Background()); err != nil {
		common.SysError(common.LogText("increaseQuotaData error: %s", err))
	}
}

type dashboardBatch struct {
	ID   string
	At   int64
	Rows []QuotaData
}

// The gate serializes flushes, never request-side increments. If all recovery
// stores fail, keep the same ID rather than merging an ambiguous commit back.
var dashboardGate = make(chan struct{}, 1)
var unsavedDashboard *dashboardBatch

func FlushQuotaDataContext(ctx context.Context) error {
	select {
	case dashboardGate <- struct{}{}:
		defer func() { <-dashboardGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if unsavedDashboard != nil {
		if err := persistDashboard(ctx, unsavedDashboard); err != nil {
			return err
		}
		unsavedDashboard = nil
	}
	CacheQuotaDataLock.Lock()
	rows := CacheQuotaData
	CacheQuotaData = make(map[string]*QuotaData)
	CacheQuotaDataLock.Unlock()
	if len(rows) == 0 {
		return nil
	}
	b := &dashboardBatch{ID: common.GetUUID(), At: common.GetTimestamp(), Rows: make([]QuotaData, 0, len(rows))}
	for key, entry := range rows {
		sum := sha256.Sum256([]byte(key))
		bucket := hex.EncodeToString(sum[:])
		entry.Bucket = &bucket
		b.Rows = append(b.Rows, *entry)
	}
	slices.SortFunc(b.Rows, func(a, b QuotaData) int { return strings.Compare(*a.Bucket, *b.Bucket) })
	if err := persistDashboard(ctx, b); err != nil {
		unsavedDashboard = b
		return err
	}
	return nil
}
func persistDashboard(ctx context.Context, b *dashboardBatch) error {
	if err := applyDashboard(ctx, b); err != nil {
		if e := queueRecovery(ctx, "dashboard", b.ID, b); e != nil {
			recoveryAlert("unsaved", "dashboard-"+b.ID)
			return errors.Join(err, e)
		}
		recoveryAlert("pending", "dashboard-"+b.ID)
	}
	return nil
}
func applyDashboard(ctx context.Context, b *dashboardBatch) error {
	return withBatchReceipt(DB.WithContext(ctx), b.ID, b.At, func(tx *gorm.DB) error {
		updates := clause.Set{}
		for _, name := range []string{"count", "quota", "token_used", "cache_read_tokens", "cache_creation_tokens"} {
			col := clause.Column{Name: name}
			delta := gorm.Expr("? + ?", clause.Column{Table: clause.CurrentTable, Name: name}, clause.Column{Table: "excluded", Name: name})
			if tx.Dialector.Name() == "mysql" {
				delta = gorm.Expr("? + VALUES(?)", col, col)
			}
			updates = append(updates, clause.Assignment{Column: col, Value: delta})
		}
		// Omit PK even on retries. RETURNING / LastInsertId from a rolled-back
		// statement must never dictate the ID used in a later attempt.
		rows := slices.Clone(b.Rows)
		return tx.Omit("Id").Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "bucket"}}, DoUpdates: updates}).CreateInBatches(rows, 50).Error
	})
}

func replayDashboard(ctx context.Context, id string, raw []byte) error {
	var b dashboardBatch
	if err := common.Unmarshal(raw, &b); err != nil {
		return err
	}
	if len(id) != 32 || id != b.ID || len(b.Rows) == 0 {
		return errors.New("invalid dashboard batch")
	}
	for i := range b.Rows {
		// Bucket is deliberately not part of the public JSON representation.
		key := dashboardKey(&b.Rows[i])
		sum := sha256.Sum256([]byte(key))
		bucket := hex.EncodeToString(sum[:])
		b.Rows[i].Bucket = &bucket
	}
	return applyDashboard(ctx, &b)
}

func GetQuotaDataByUsername(username string, startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	var quotaDatas []*QuotaData
	// 从quota_data表中查询数据
	err = DB.Table("quota_data").
		Select("user_id, username, model_name, created_at, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(cache_read_tokens) as cache_read_tokens, sum(cache_creation_tokens) as cache_creation_tokens").
		Where("username = ? and created_at >= ? and created_at <= ?", username, startTime, endTime).
		Group("user_id, username, model_name, created_at").
		Find(&quotaDatas).Error
	return quotaDatas, err
}

func GetQuotaDataByUserId(userId int, startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	var quotaDatas []*QuotaData
	// 从quota_data表中查询数据
	err = DB.Table("quota_data").
		Select("user_id, username, model_name, created_at, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(cache_read_tokens) as cache_read_tokens, sum(cache_creation_tokens) as cache_creation_tokens").
		Where("user_id = ? and created_at >= ? and created_at <= ?", userId, startTime, endTime).
		Group("user_id, username, model_name, created_at").
		Find(&quotaDatas).Error
	return quotaDatas, err
}

func GetQuotaDataGroupByUser(startTime int64, endTime int64) (quotaData []*QuotaData, err error) {
	var quotaDatas []*QuotaData
	err = DB.Table("quota_data").
		Select("username, created_at, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(cache_read_tokens) as cache_read_tokens, sum(cache_creation_tokens) as cache_creation_tokens").
		Where("created_at >= ? and created_at <= ?", startTime, endTime).
		Group("username, created_at").
		Find(&quotaDatas).Error
	return quotaDatas, err
}

func GetAllQuotaDates(startTime int64, endTime int64, username string) (quotaData []*QuotaData, err error) {
	if username != "" {
		return GetQuotaDataByUsername(username, startTime, endTime)
	}
	var quotaDatas []*QuotaData
	// 从quota_data表中查询数据
	// only select model_name, sum(count) as count, sum(quota) as quota, model_name, created_at from quota_data group by model_name, created_at;
	//err = DB.Table("quota_data").Where("created_at >= ? and created_at <= ?", startTime, endTime).Find(&quotaDatas).Error
	err = DB.Table("quota_data").Select("model_name, sum(count) as count, sum(quota) as quota, sum(token_used) as token_used, sum(cache_read_tokens) as cache_read_tokens, sum(cache_creation_tokens) as cache_creation_tokens, created_at").Where("created_at >= ? and created_at <= ?", startTime, endTime).Group("model_name, created_at").Find(&quotaDatas).Error
	return quotaDatas, err
}
