package model

import (
	"context"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SupplierLogQuery is always scoped to a snapshot of the caller's channels
// from the primary database. The log database may be on a different server.
type SupplierLogQuery struct {
	query *gorm.DB
}

// SupplierLogRow deliberately does not embed Log. Neither log text, customer
// identity, quota, nor raw metadata may be returned by the log or export APIs.
type SupplierLogRow struct {
	ChannelConsumptionRow
	ID      int `json:"id"`
	Channel int `json:"channel"`
	Type    int `json:"type"`
}

func NewSupplierLogQuery(ctx context.Context, owner int, f LogFilter) (*SupplierLogQuery, error) {
	if owner <= 0 || f.Username != "" || f.TokenName != "" {
		return nil, gorm.ErrRecordNotFound
	}
	db := DB.WithContext(ctx)
	if f.Group != "" {
		grant, err := ReadSupplierGrant(db, owner)
		if err != nil {
			return nil, err
		}
		if !grant.Enabled || !slices.Contains(grant.Groups, f.Group) {
			return nil, gorm.ErrRecordNotFound
		}
	}
	channels := db.Model(&Channel{}).Where("owner_user_id = ?", owner)
	if f.Channel != 0 {
		channels = channels.Where("id = ?", f.Channel)
	}
	var ids []int
	if err := channels.Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	if len(ids) == 0 && f.Channel != 0 {
		return nil, gorm.ErrRecordNotFound
	}
	q := filterLogChannels(LOG_DB.WithContext(ctx).Model(&Log{}), ids).
		Where("type IN ?", []int{LogTypeConsume, LogTypeError}).Where(ownedCallFilter)
	// Keep ID and grant filters exact even on case-insensitive installations.
	if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		if f.RequestId != "" {
			q = q.Where("BINARY request_id = BINARY ?", f.RequestId)
		}
		if f.UpstreamRequestId != "" {
			q = q.Where("BINARY upstream_request_id = BINARY ?", f.UpstreamRequestId)
		}
	}
	if f.Group != "" {
		predicate := "? = ?"
		if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
			q = q.Where("? = ?", clause.Column{Name: "group"}, f.Group)
			predicate = "BINARY ? = BINARY ?"
		}
		q = q.Where(predicate, clause.Column{Name: "group"}, f.Group)
		f.Group = ""
	}
	q, err := f.apply(q)
	if err != nil {
		return nil, err
	}
	return &SupplierLogQuery{query: q.Session(&gorm.Session{})}, nil
}

func (q *SupplierLogQuery) Count() (int64, error) {
	var n int64
	err := q.query.Count(&n).Error
	return n, err
}

// Stream uses the same field allowlist for a page and the full NDJSON export.
// Bound legacy metadata before decoding just the four public counters. The
// sequential id mirrors a user log and reveals no platform-wide row numbers.
func (q *SupplierLogQuery) Stream(offset, limit int, yield func(SupplierLogRow) error) error {
	order := "created_at DESC, id DESC"
	length := "OCTET_LENGTH(other)"
	switch common.LogDatabaseType() {
	case common.DatabaseTypeClickHouse:
		order = clickHouseLogOrder("")
		length = "length(other)"
	case common.DatabaseTypeSQLite:
		length = "length(CAST(other AS BLOB))"
	}
	fields := "channel_id, type, created_at, model_name, prompt_tokens, completion_tokens, is_stream, use_time, " +
		"NULLIF(request_id, '') AS request_id, NULLIF(upstream_request_id, '') AS upstream_request_id, " +
		"CASE WHEN " + length + " <= 65536 THEN other END AS metadata"
	tx := q.query.Select(fields).Order(order)
	if limit > 0 {
		tx = tx.Offset(offset).Limit(limit)
	}
	rows, err := tx.Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var row struct {
			ChannelConsumptionRow
			ChannelID int
			Type      int
			Metadata  *string
		}
		if err := LOG_DB.ScanRows(rows, &row); err != nil {
			return err
		}
		applyLegacyConsumptionCounters(&row.ChannelConsumptionRow, row.Metadata)
		offset++
		if err := yield(SupplierLogRow{row.ChannelConsumptionRow, offset, row.ChannelID, row.Type}); err != nil {
			return err
		}
	}
	return rows.Err()
}

type SupplierLogStats struct {
	Total            int64 `json:"total"`
	Errors           int64 `json:"errors"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	RPM              int64 `json:"rpm" gorm:"column:rpm"`
	TPM              int64 `json:"tpm" gorm:"column:tpm"`
}

// Totals cover the selected interval. Rates follow the panel's 60-second
// consumption convention and are also restricted to the selected interval.
func (q *SupplierLogQuery) Stats() (SupplierLogStats, error) {
	var st SupplierLogStats
	cutoff := common.GetTimestamp() - 60
	err := q.query.Select("COUNT(*) AS total, COUNT(CASE WHEN type = ? THEN 1 END) AS errors, "+
		"COALESCE(SUM(CASE WHEN type = ? THEN prompt_tokens END), 0) AS prompt_tokens, "+
		"COALESCE(SUM(CASE WHEN type = ? THEN completion_tokens END), 0) AS completion_tokens, "+
		"COUNT(CASE WHEN type = ? AND created_at >= ? THEN 1 END) AS rpm, "+
		"COALESCE(SUM(CASE WHEN type = ? AND created_at >= ? THEN prompt_tokens END), 0) + "+
		"COALESCE(SUM(CASE WHEN type = ? AND created_at >= ? THEN completion_tokens END), 0) AS tpm",
		LogTypeError, LogTypeConsume, LogTypeConsume, LogTypeConsume, cutoff, LogTypeConsume, cutoff, LogTypeConsume, cutoff).
		Scan(&st).Error
	return st, err
}
