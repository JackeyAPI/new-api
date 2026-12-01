package controller

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
)

// The DSN points to a local disposable ClickHouse. Each case allocates a new
// database via the existing isolated-store fixture; the primary is SQLite.
func TestOwnedChannelClickHouseLogStore(t *testing.T) {
	dsn := os.Getenv("AUDIT_CLICKHOUSE_DSN")
	if dsn == "" {
		t.Skip("AUDIT_CLICKHOUSE_DSN is not configured")
	}
	t.Setenv("TEST_MANAGE_USER_DIALECT", "sqlite")
	db, router := ownedConfigFixture(t)
	master := common.IsMasterNode
	common.IsMasterNode = true
	t.Cleanup(func() { common.IsMasterNode = master })
	for _, upgrade := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", upgrade), func(t *testing.T) {
			store, isolated := newAuditTestDatabase(t, "clickhouse", dsn)
			t.Setenv("LOG_SQL_DSN", isolated)
			t.Setenv("LOG_SQL_CLICKHOUSE_TTL_DAYS", "0")
			var version string
			require.NoError(t, store.Raw("SELECT version()").Scan(&version).Error)
			t.Logf("ClickHouse %s", version)
			if upgrade {
				old := strings.ReplaceAll(releasedClickHouseLogSchema, "channel_id Int32 DEFAULT 0,", "")
				old = strings.ReplaceAll(old, "upstream_request_id String DEFAULT '',", "")
				require.NoError(t, store.Exec(old).Error)
				require.NoError(t, store.Exec("INSERT INTO logs (created_at, type, model_name, request_id) VALUES (1720000000,2,'unattributed','old')").Error)
				require.NoError(t, store.Exec(`CREATE TABLE audit_logs (id Int64 DEFAULT 0,event_id String,user_id Int64,username String,actor_role Int32,created_at Int64,category String,action String,token_ref String,auth_method String,ip String,user_agent String,method String,route String,status Int32,success UInt8,request_id String,content String,other JSON) ENGINE=MergeTree ORDER BY (created_at,event_id)`).Error)
				require.NoError(t, store.Exec("INSERT INTO audit_logs (event_id,created_at) VALUES ('old-audit',1720000000)").Error)
			}
			for range 2 {
				require.NoError(t, model.InitLogDB())
				current := model.LOG_DB
				t.Cleanup(func() {
					if sql, err := current.DB(); err == nil {
						_ = sql.Close()
					}
				})
			}
			var schema string
			require.NoError(t, store.Raw("SHOW CREATE TABLE logs").Scan(&schema).Error)
			require.Contains(t, schema, "idx_owned_channel_consumption")
			if upgrade {
				var historical int64
				require.NoError(t, store.Raw("SELECT count() FROM logs WHERE request_id='old' AND channel_id=0 AND upstream_request_id=''").Scan(&historical).Error)
				require.EqualValues(t, 1, historical)
				require.NoError(t, store.Raw("SELECT count() FROM audit_logs WHERE event_id='old-audit' AND channel_id=0").Scan(&historical).Error)
				require.EqualValues(t, 1, historical)
			}
			name := fmt.Sprintf("clickhouse-%t", upgrade)
			res := ownedConfigRequest(router, "POST", "/", 21, fmt.Sprintf(`{"name":%q,"base_url":"https://1.1.1.1","keys":"clickhouse-fixture-key","models":"one"}`, name))
			require.Contains(t, res.Body.String(), `"success":true`)
			var channel model.Channel
			require.NoError(t, db.Where("name = ?", name).Take(&channel).Error)
			ledger, count, err := model.GetAuditLogs(model.AuditLogFilter{ChannelID: channel.Id}, 0, 100, common.RoleRootUser)
			require.NoError(t, err)
			require.EqualValues(t, 1, count)
			require.Equal(t, "channel.create", ledger[0].Action)
			var receipt string
			require.NoError(t, store.Raw("SELECT event_id FROM audit_logs WHERE channel_id=? AND action='channel.audit_receipt'", channel.Id).Scan(&receipt).Error)
			require.Equal(t, ledger[0].EventId+"-receipt", receipt)
			self, count, err := model.GetChannelAdminAuditLogs(t.Context(), model.AuditLogFilter{UserId: 21, SelfView: true, RequestId: ledger[0].RequestId}, 0, 20)
			require.NoError(t, err)
			require.EqualValues(t, 1, count)
			require.Len(t, self, 1)
			require.Equal(t, ledger[0].EventId, self[0].EventId)
			require.Nil(t, self[0].Other.RootInfo)
			for i, metadata := range []string{"", `{"cache_tokens":0,"cache_write_tokens":0}`, `{"cache_tokens":19,"cache_creation_tokens":4,"frt":125,"reasoning_tokens":7}`} {
				upstream := ""
				if i > 0 {
					upstream = "supplier-request"
				}
				require.NoError(t, store.Exec("INSERT INTO logs (channel_id,type,created_at,model_name,request_id,upstream_request_id,other,is_stream,use_time) VALUES (?,?,?,?,?,?,?,?,?)", channel.Id, model.LogTypeConsume, 1720000000+i, "one", fmt.Sprintf("row-%d", i), upstream, metadata, 1, 3).Error)
			}
			times, lastErr := model.LatestOwnedChannelCalls(t.Context(), []int{channel.Id})
			require.NoError(t, lastErr)
			require.EqualValues(t, 1720000002, times[channel.Id])
			counts, countErr := model.OwnedChangeErrorCounts(t.Context(), channel.Id, 1720000001)
			require.NoError(t, countErr)
			require.Equal(t, model.OwnedWindowCounts{BeforeOK: 1, AfterOK: 2}, counts)
			rows, total, capped, err := model.OwnedChannelConsumption(context.Background(), channel.Id, 1719999999, 1720000010, "one", 0, 10)
			require.NoError(t, err)
			require.Equal(t, 3, total)
			require.False(t, capped)
			require.Len(t, rows, 3)
			require.NotNil(t, rows[0].CacheReadTokens)
			require.EqualValues(t, 19, *rows[0].CacheReadTokens)
			require.NotNil(t, rows[0].CacheCreationTokens)
			require.EqualValues(t, 4, *rows[0].CacheCreationTokens)
			require.NotNil(t, rows[0].UpstreamRequestID)
			require.Equal(t, "supplier-request", *rows[0].UpstreamRequestID)
			require.True(t, rows[0].IsStream)
			require.Equal(t, 3, rows[0].UseTime)
			require.Equal(t, "row-2", *rows[0].RequestID)
			require.EqualValues(t, 125, *rows[0].FirstResponseTime)
			require.EqualValues(t, 7, *rows[0].ReasoningTokens)
			require.NotNil(t, rows[1].CacheReadTokens)
			require.Zero(t, *rows[1].CacheReadTokens)
			require.NotNil(t, rows[1].CacheCreationTokens)
			require.Zero(t, *rows[1].CacheCreationTokens)
			require.Nil(t, rows[2].CacheReadTokens)
			require.Nil(t, rows[2].CacheCreationTokens)
			require.Nil(t, rows[2].UpstreamRequestID)
			t.Log("bounded consumption read returned 3 supplier rows, including known zero, unknown and nonzero counters")
			require.NoError(t, store.Exec("RENAME TABLE audit_logs TO unavailable_audit_logs").Error)
			res = ownedConfigRequest(router, "PATCH", fmt.Sprintf("/%d", channel.Id), 21, `{"name":"uncommitted"}`)
			require.Contains(t, res.Body.String(), `"success":false`)
			var stored model.Channel
			require.NoError(t, db.Take(&stored, channel.Id).Error)
			require.Equal(t, name, stored.Name)
			_, count, err = model.GetAuditLogs(model.AuditLogFilter{ChannelID: channel.Id}, 0, 100, common.RoleRootUser)
			require.NoError(t, err)
			require.EqualValues(t, 1, count)
			require.NoError(t, store.Exec("RENAME TABLE logs TO unavailable_logs").Error)
			_, _, _, err = model.OwnedChannelConsumption(context.Background(), channel.Id, 0, 1720000010, "", 0, 10)
			require.Error(t, err)
			t.Log("missing receipt table aborted configuration mutation and primary audit; missing log table failed consumption read")
		})
	}
}
