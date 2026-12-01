package model

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

type ChannelConsumptionRow struct {
	CreatedAt           int64   `json:"created_at"`
	ModelName           string  `json:"model_name"`
	PromptTokens        int     `json:"prompt_tokens"`
	CompletionTokens    int     `json:"completion_tokens"`
	IsStream            bool    `json:"is_stream"`
	UseTime             int     `json:"use_time"`
	FirstResponseTime   *int64  `json:"frt" gorm:"column:frt"`
	ReasoningTokens     *int64  `json:"reasoning_tokens"`
	CacheReadTokens     *int64  `json:"cache_read_tokens"`
	CacheCreationTokens *int64  `json:"cache_creation_tokens"`
	RequestID           *string `json:"request_id" gorm:"column:request_id"`
	UpstreamRequestID   *string `json:"upstream_request_id" gorm:"column:upstream_request_id"`
}

// Project only nonnegative integer counters. A missing, malformed or out-of-range
// upstream value must never silently become zero in a supplier statement.
func ownedLogCounterColumn(key string) string {
	switch common.LogDatabaseType() {
	case common.DatabaseTypePostgreSQL:
		raw := "(NULLIF(other, '')::jsonb ->> '" + key + "')"
		return "CASE WHEN jsonb_typeof(NULLIF(other, '')::jsonb -> '" + key + "') = 'number' AND " + raw + " ~ '^[0-9]{1,19}$' THEN CASE WHEN (" + raw + ")::numeric <= 9223372036854775807 THEN (" + raw + ")::bigint END END"
	case common.DatabaseTypeMySQL:
		raw := "JSON_UNQUOTE(JSON_EXTRACT(other, '$." + key + "'))"
		return "CASE WHEN JSON_VALID(other) THEN CASE WHEN JSON_TYPE(JSON_EXTRACT(other, '$." + key + "')) IN ('INTEGER', 'UNSIGNED INTEGER') AND " + raw + " REGEXP '^[0-9]{1,19}$' AND CAST(" + raw + " AS DECIMAL(20,0)) <= 9223372036854775807 THEN CAST(" + raw + " AS SIGNED) END END"
	case common.DatabaseTypeClickHouse:
		return "if(JSONHas(other, '" + key + "') AND JSONType(other, '" + key + "') IN ('Int64','UInt64') AND JSONExtractInt(other, '" + key + "') >= 0, JSONExtractInt(other, '" + key + "'), NULL)"
	default:
		raw := "json_extract(other, '$." + key + "')"
		return "CASE WHEN json_valid(other) THEN CASE WHEN typeof(" + raw + ") = 'integer' AND " + raw + " >= 0 THEN " + raw + " END END"
	}
}

func supplierConsumptionQuery(db *gorm.DB, channelID int, start, end int64) *gorm.DB {
	return db.Model(&Log{}).Where("channel_id = ? AND type = ? AND created_at >= ? AND created_at <= ?", channelID, LogTypeConsume, start, end).
		Where(ownedCallFilter)
}

func OwnedChannelConsumption(ctx context.Context, channelID int, start, end int64, modelName string, offset, limit int) ([]ChannelConsumptionRow, int, bool, error) {
	return FindOwnedChannelConsumption(ctx, channelID, start, end, modelName, "", offset, limit)
}

func FindOwnedChannelConsumption(ctx context.Context, channelID int, start, end int64, modelName, upstreamID string, offset, limit int) ([]ChannelConsumptionRow, int, bool, error) {
	const capRows = 10000
	rows := make([]ChannelConsumptionRow, 0)
	db := LOG_DB.WithContext(ctx)
	query := supplierConsumptionQuery(db, channelID, start, end)
	if modelName != "" {
		query = query.Where("model_name = ?", modelName)
	}
	if upstreamID != "" {
		query = query.Where("upstream_request_id = ?", upstreamID)
		// MySQL's indexed comparison may use a case-insensitive collation.
		if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
			query = query.Where("BINARY upstream_request_id = BINARY ?", upstreamID)
		}
	}
	var count int64
	if err := db.Table("(?) AS matching_logs", query.Session(&gorm.Session{}).Select("1").Limit(capRows+1)).Count(&count).Error; err != nil {
		return nil, 0, false, err
	}
	total := int(min(count, capRows))
	if offset < 0 || offset >= total || limit <= 0 {
		return rows, total, count > capRows, nil
	}
	order := "created_at DESC, id DESC"
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		order = clickHouseLogOrder("")
	}
	base := "created_at, model_name, prompt_tokens, completion_tokens, is_stream, use_time, NULLIF(request_id, '') AS request_id, NULLIF(upstream_request_id, '') AS upstream_request_id"
	projection := base + ", " + ownedLogCounterColumn("cache_tokens") + " AS cache_read_tokens, COALESCE(" + ownedLogCounterColumn("cache_write_tokens") + ", " + ownedLogCounterColumn("cache_creation_tokens") + ") AS cache_creation_tokens, " +
		ownedLogCounterColumn("frt") + " AS frt, " + ownedLogCounterColumn("reasoning_tokens") + " AS reasoning_tokens"
	page := query.Order(order).Limit(min(limit, total-offset)).Offset(offset)
	err := page.Session(&gorm.Session{}).Select(projection).Scan(&rows).Error
	if err != nil && ctx.Err() == nil && !common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		// Old installations stored arbitrary text in "other". PostgreSQL 9.6
		// has no non-throwing JSON cast. Recover only this bounded page when a
		// legacy document or counter cannot be decoded by the database driver.
		var pgErr *pgconn.PgError
		if (errors.As(err, &pgErr) && pgErr.Code == "22P02") || strings.Contains(err.Error(), "Scan error on column") {
			rows, err = ownedLegacyConsumptionPage(page, base)
		}
	}
	return rows, total, count > capRows, err
}

func ownedLegacyConsumptionPage(page *gorm.DB, base string) ([]ChannelConsumptionRow, error) {
	var legacy []struct {
		ChannelConsumptionRow
		Metadata *string
	}
	// Keep the fallback bounded in bytes as well as rows, including multibyte text.
	length := "OCTET_LENGTH(other)"
	if common.UsingLogDatabase(common.DatabaseTypeSQLite) {
		length = "length(CAST(other AS BLOB))"
	}
	if err := page.Select(base + ", CASE WHEN " + length + " <= 65536 THEN other END AS metadata").Scan(&legacy).Error; err != nil {
		return nil, err
	}
	rows := make([]ChannelConsumptionRow, len(legacy))
	for i, row := range legacy {
		rows[i] = row.ChannelConsumptionRow
		applyLegacyConsumptionCounters(&rows[i], row.Metadata)
	}
	return rows, nil
}

func applyLegacyConsumptionCounters(row *ChannelConsumptionRow, metadata *string) {
	var counters struct {
		Read     json.RawMessage `json:"cache_tokens"`
		Write    json.RawMessage `json:"cache_write_tokens"`
		Creation json.RawMessage `json:"cache_creation_tokens"`
		FRT      json.RawMessage `json:"frt"`
		Thinking json.RawMessage `json:"reasoning_tokens"`
	}
	if metadata == nil || common.UnmarshalJsonStr(*metadata, &counters) != nil {
		return
	}
	parse := func(raw json.RawMessage) *int64 {
		n, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || n < 0 {
			return nil
		}
		return &n
	}
	write := parse(counters.Write)
	if write == nil {
		write = parse(counters.Creation)
	}
	row.CacheReadTokens, row.CacheCreationTokens = parse(counters.Read), write
	row.FirstResponseTime, row.ReasoningTokens = parse(counters.FRT), parse(counters.Thinking)
}

func legacyCacheCounters(metadata *string) (*int64, *int64) {
	var row ChannelConsumptionRow
	applyLegacyConsumptionCounters(&row, metadata)
	return row.CacheReadTokens, row.CacheCreationTokens
}
