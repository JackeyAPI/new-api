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
	CacheReadTokens     *int64  `json:"cache_read_tokens"`
	CacheCreationTokens *int64  `json:"cache_creation_tokens"`
	UpstreamRequestID   *string `json:"upstream_request_id" gorm:"column:upstream_request_id"`
}

// Only public cache counters are projected from the extensible log metadata.
func ownedCacheTokenColumn(key string) string {
	switch common.LogDatabaseType() {
	case common.DatabaseTypePostgreSQL:
		return "(NULLIF(other, '')::jsonb ->> '" + key + "')"
	case common.DatabaseTypeMySQL:
		return "CASE WHEN JSON_VALID(other) THEN NULLIF(JSON_UNQUOTE(JSON_EXTRACT(other, '$." + key + "')), 'null') END"
	case common.DatabaseTypeClickHouse:
		return "if(JSONHas(other, '" + key + "') AND JSONType(other, '" + key + "') IN ('Int64','UInt64'), JSONExtractInt(other, '" + key + "'), NULL)"
	default:
		return "CASE WHEN json_valid(other) THEN json_extract(other, '$." + key + "') END"
	}
}

func OwnedChannelConsumption(ctx context.Context, channelID int, start, end int64, modelName string, offset, limit int) ([]ChannelConsumptionRow, int, bool, error) {
	const capRows = 10000
	rows := make([]ChannelConsumptionRow, 0)
	db := LOG_DB.WithContext(ctx)
	query := db.Model(&Log{}).Where("channel_id = ? AND type = ? AND created_at >= ? AND created_at <= ?", channelID, LogTypeConsume, start, end)
	if modelName != "" {
		query = query.Where("model_name = ?", modelName)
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
	base := "created_at, model_name, prompt_tokens, completion_tokens, NULLIF(upstream_request_id, '') AS upstream_request_id"
	projection := base + ", " + ownedCacheTokenColumn("cache_tokens") + " AS cache_read_tokens, COALESCE(" + ownedCacheTokenColumn("cache_write_tokens") + ", " + ownedCacheTokenColumn("cache_creation_tokens") + ") AS cache_creation_tokens"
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
		var counters struct {
			Read     json.RawMessage `json:"cache_tokens"`
			Write    json.RawMessage `json:"cache_write_tokens"`
			Creation json.RawMessage `json:"cache_creation_tokens"`
		}
		if row.Metadata == nil || common.UnmarshalJsonStr(*row.Metadata, &counters) != nil {
			continue
		}
		parse := func(raw json.RawMessage) *int64 {
			n, err := strconv.ParseInt(string(raw), 10, 64)
			if err != nil || n < 0 {
				return nil
			}
			return &n
		}
		rows[i].CacheReadTokens = parse(counters.Read)
		rows[i].CacheCreationTokens = parse(counters.Write)
		if rows[i].CacheCreationTokens == nil {
			rows[i].CacheCreationTokens = parse(counters.Creation)
		}
	}
	return rows, nil
}
