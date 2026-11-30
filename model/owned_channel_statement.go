package model

import (
	"context"
	"errors"
	"os"
	"sort"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

var statementReader *gorm.DB
var statementSlot = make(chan struct{}, 1)
var ErrStatementBusy = errors.New("supplier statement reader is busy")
var ErrStatementBatch = errors.New("invalid statement read size")

const maxStatementBatch = 100000
const minStatementBatch = 100

// The optional replica is used exclusively for SELECT on logs. It never takes
// part in migrations, audit writes or the authorization lookup.
func initStatementReader() error {
	if os.Getenv("LOG_SQL_READ_DSN") == "" {
		return nil
	}
	db, dialect, err := chooseDB("LOG_SQL_READ_DSN", true)
	if err != nil {
		return err
	}
	if dialect != common.LogDatabaseType() {
		_ = closeDB(db)
		return errors.New("LOG_SQL_READ_DSN must use the log database dialect")
	}
	pool, err := db.DB()
	if err != nil {
		return err
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	statementReader = db
	return nil
}

type ChannelStatementLine struct {
	Day                 string `json:"day"`
	ModelName           string `json:"model_name"`
	Records             int64  `json:"records,string"`
	PromptTokens        int64  `json:"prompt_tokens,string"`
	CompletionTokens    int64  `json:"completion_tokens,string"`
	CacheReadTokens     *int64 `json:"cache_read_tokens,string"`
	CacheCreationTokens *int64 `json:"cache_creation_tokens,string"`
}

type ChannelStatementPage struct {
	Items     []ChannelStatementLine `json:"items"`
	Next      int64                  `json:"next"`
	BatchSize int                    `json:"batch_size,omitempty"`
	Until     int64                  `json:"until"`
}

// The caller fixes the UTC month and exclusive cutoff. Each page covers
// [cursor,next), including whole seconds at a chunk boundary. Duplicate
// timestamps cannot split a usage record across pages.
func ChannelUsageStatementPage(ctx context.Context, channelID int, cursor, until int64, batchSize int) (ChannelStatementPage, error) {
	page := ChannelStatementPage{Items: make([]ChannelStatementLine, 0), Until: until}
	if batchSize == 0 {
		batchSize = maxStatementBatch
	}
	if batchSize < minStatementBatch || batchSize > maxStatementBatch {
		return page, ErrStatementBatch
	}
	select {
	case statementSlot <- struct{}{}:
		defer func() { <-statementSlot }()
	default:
		return page, ErrStatementBusy
	}
	db := statementReader
	if db == nil {
		db = LOG_DB
	}
	began := time.Now()
	for cursor < until {
		day := time.Unix(cursor, 0).UTC().Truncate(24 * time.Hour)
		end := min(day.AddDate(0, 0, 1).Unix(), until)
		partCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		source := db.WithContext(partCtx)
		// Bound the expensive JSON aggregation by locating a timestamp in
		// the existing channel/type/time index. Smaller or empty days finish
		// in one pass; dense days can continue across HTTP requests.
		var boundary []int64
		err := source.Model(&Log{}).Select("created_at").
			Where("channel_id = ? AND type = ? AND created_at >= ? AND created_at < ?", channelID, LogTypeConsume, cursor, end).
			Order("created_at").Offset(batchSize).Limit(1).Scan(&boundary).Error
		var rows []ChannelStatementLine
		if err == nil {
			if len(boundary) > 0 {
				end = boundary[0] + 1
			}
			rows, err = channelStatementDay(source, channelID, cursor, end-1)
		}
		timedOut := errors.Is(partCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
		cancel()
		if err != nil {
			var pgErr *pgconn.PgError
			dbCanceled := errors.As(err, &pgErr) && pgErr.Code == "57014"
			if ctx.Err() == nil && (timedOut || dbCanceled) && batchSize > minStatementBatch {
				// Preserve the completed prefix of this page. Resume the same
				// unread second with a smaller index/aggregation work budget.
				page.Next, page.BatchSize = cursor, max(minStatementBatch, batchSize/10)
				return page, nil
			}
			return ChannelStatementPage{}, err
		}
		for i := range rows {
			rows[i].Day = day.Format(time.DateOnly)
		}
		page.Items = append(page.Items, rows...)
		cursor = end
		if cursor < until && (len(boundary) > 0 || time.Since(began) >= 3*time.Second) {
			page.Next, page.BatchSize = cursor, batchSize
			break
		}
	}
	return page, nil
}

func channelStatementDay(db *gorm.DB, channelID int, start, end int64) ([]ChannelStatementLine, error) {
	logs := supplierConsumptionQuery(db, channelID, start, end)
	modelColumn := "model_name"
	if common.UsingLogDatabase(common.DatabaseTypeMySQL) {
		modelColumn = "BINARY model_name"
	}
	read := ownedCacheTokenColumn("cache_tokens")
	write := "COALESCE(" + ownedCacheTokenColumn("cache_write_tokens") + ", " + ownedCacheTokenColumn("cache_creation_tokens") + ")"
	usage := logs.Session(&gorm.Session{}).Select(modelColumn + " AS model_name, prompt_tokens, completion_tokens, " + read + " AS cache_read, " + write + " AS cache_created")
	// SUM alone silently skips NULL. A cache total is complete only if
	// every included consumption record reported that counter.
	aggregate := "model_name, COUNT(*) AS records, SUM(prompt_tokens) AS prompt_tokens, SUM(completion_tokens) AS completion_tokens, CASE WHEN COUNT(cache_read)=COUNT(*) THEN SUM(cache_read) END AS cache_read_tokens, CASE WHEN COUNT(cache_created)=COUNT(*) THEN SUM(cache_created) END AS cache_creation_tokens"
	var lines []ChannelStatementLine
	err := db.Table("(?) AS usage_rows", usage).Select(aggregate).Group("model_name").Order("model_name").Scan(&lines).Error
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22P02" && db.Statement.Context.Err() == nil {
		// Older PostgreSQL has no non-throwing JSON cast. Keep even a day of
		// malformed legacy logs reconcilable without loading its records at once.
		return legacyChannelStatementDay(logs)
	}
	return lines, err
}

func legacyChannelStatementDay(logs *gorm.DB) ([]ChannelStatementLine, error) {
	rows, err := logs.Select("COALESCE(model_name, ''), COALESCE(prompt_tokens, 0), COALESCE(completion_tokens, 0), CASE WHEN OCTET_LENGTH(other) <= 65536 THEN other END").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grouped := map[string]*ChannelStatementLine{}
	for rows.Next() {
		var name string
		var input, output int64
		var metadata *string
		if err := rows.Scan(&name, &input, &output, &metadata); err != nil {
			return nil, err
		}
		line := grouped[name]
		if line == nil {
			line = &ChannelStatementLine{ModelName: name, CacheReadTokens: new(int64), CacheCreationTokens: new(int64)}
			grouped[name] = line
		}
		line.Records++
		line.PromptTokens += input
		line.CompletionTokens += output
		read, write := legacyCacheCounters(metadata)
		if read == nil {
			line.CacheReadTokens = nil
		} else if line.CacheReadTokens != nil {
			*line.CacheReadTokens += *read
		}
		if write == nil {
			line.CacheCreationTokens = nil
		} else if line.CacheCreationTokens != nil {
			*line.CacheCreationTokens += *write
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	lines := make([]ChannelStatementLine, 0, len(grouped))
	for _, line := range grouped {
		lines = append(lines, *line)
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].ModelName < lines[j].ModelName })
	return lines, nil
}
