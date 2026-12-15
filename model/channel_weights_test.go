package model

import (
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestChannelWeightEdits(t *testing.T) {
	s := ChannelWeightSnapshot{Revision: "r", Items: []ChannelWeightItem{
		{ID: 1, Weight: 1, Routable: true}, {ID: 2, Weight: 3, Routable: true}, {ID: 3, Weight: 10, Routable: true},
	}}
	for _, tc := range []struct {
		op, value string
		want      []int
	}{
		{"multiply", "10", []int{10, 30, 100}},
		{"multiply", "1.5", []int{2, 5, 15}},
		{"divide", "2", []int{1, 2, 5}},
		{"divide", "0.25", []int{4, 12, 40}},
		{"increase_percent", "25", []int{1, 4, 13}},
		{"decrease_percent", "20", []int{1, 2, 8}},
		{"decrease_percent", "100", []int{1, 1, 1}},
		{"add", "4", []int{5, 7, 14}},
		{"subtract", "5", []int{1, 1, 5}},
		{"set", "6", []int{6, 6, 6}},
		{"cap", "2", []int{1, 2, 2}},
		{"floor", "5", []int{5, 5, 10}},
	} {
		req := ChannelWeightRequest{Revision: "r", Operation: tc.op, Value: tc.value, IDs: []int{3, 1, 2}}
		plan, err := planChannelWeights(s, req)
		require.NoError(t, err, tc)
		got := []int{1, 3, 10}
		for _, change := range plan.Changes {
			assert.Equal(t, got[change.ID-1], change.Previous)
			got[change.ID-1] = change.Weight
		}
		assert.Equal(t, tc.want, got, tc)
	}
	for _, tc := range []struct{ op, value string }{
		{"divide", "0"}, {"multiply", "-5"}, {"multiply", "1e2"}, {"multiply", "1.00005"},
		{"set", "0"}, {"set", "1.9"}, {"set", "1000001"}, {"set", "bad"}, {"multiply", "1000000"},
		{"decrease_percent", "100.01"}, {"divide", "0.0000"}, {"other", "2"},
	} {
		_, err := planChannelWeights(s, ChannelWeightRequest{Revision: "r", Operation: tc.op, Value: tc.value, IDs: []int{3}})
		assert.Error(t, err, tc)
	}
	for _, req := range []ChannelWeightRequest{
		{Operation: "add", Value: "2"}, {Operation: "set", IDs: []int{1, 1}, Value: "5"},
		{Operation: "multiply", IDs: []int{1, 19}, Value: "10"},
		{Operation: "custom", Custom: []ChannelWeightInput{{1, 20}, {1, 10}}},
		{Operation: "custom", Custom: []ChannelWeightInput{{1, 0}}},
		{Operation: "custom", Custom: []ChannelWeightInput{{1, 10}}, IDs: []int{2}},
		{Operation: "undo", UndoOf: "unknown"},
	} {
		req.Revision = "r"
		_, err := planChannelWeights(s, req)
		assert.Error(t, err, req)
	}
}

func weightTestSession(id int) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/api/channel/weights/apply", nil)
	c.Set("id", id)
	c.Set("username", "test-operator")
	c.Set("role", common.RoleRootUser)
	return c
}

func TestChannelWeightDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useSystemTaskMatrixDB(t, dialect)
			oldType, oldLogType, oldLogDB := common.MainDatabaseType(), common.LogDatabaseType(), LOG_DB
			common.SetDatabaseTypes(common.DatabaseType(dialect), common.DatabaseType(dialect))
			initCol()
			LOG_DB = db
			t.Cleanup(func() {
				LOG_DB = oldLogDB
				common.SetDatabaseTypes(oldType, oldLogType)
				initCol()
			})
			// WriteChannelAudit uses the literal main-table name. Create it only
			// on an empty test store and never drop a pre-existing table.
			require.False(t, db.Migrator().HasTable("audit_logs"), "use an isolated empty test database")
			require.NoError(t, db.Table("audit_logs").Migrator().CreateTable(&AuditLog{}))
			t.Cleanup(func() { require.NoError(t, db.Migrator().DropTable("audit_logs", &Ability{}, &Channel{})) })
			require.NoError(t, db.AutoMigrate(&Channel{}, &Ability{}))
			weights := []uint{1, 3, 0, 5, 4, 8, 2, 3, 0}
			rows := make([]Channel, len(weights))
			for i := range rows {
				rows[i] = Channel{Id: i + 1, Weight: &weights[i], Priority: common.GetPointer(int64(1)), Name: "fixture", Key: "private-credential",
					Models: "astra,sol", Group: "a,b", Status: common.ChannelStatusEnabled, UsedQuota: 123}
			}
			rows[3].Status = common.ChannelStatusManuallyDisabled
			rows[4].OtherInfo = `{"sku_429_recovery_phase":"trial"}`
			rows[5].PlatformBlocked = true
			rows[6].OwnerUserID = 9
			rows[7].OwnerUserID, rows[7].OwnedApprovedAt = 9, 124
			rows[8].OwnerUserID, rows[8].OwnedApprovedAt = 9, 124
			for i := range rows {
				require.NoError(t, db.Create(&rows[i]).Error)
				require.NoError(t, rows[i].AddAbilities(db))
			}
			root := weightTestSession(1)
			snapshot, err := GetChannelWeights(root)
			require.NoError(t, err)
			require.Len(t, snapshot.Items, len(rows))
			require.Empty(t, snapshot.History)
			data, err := common.Marshal(snapshot)
			require.NoError(t, err)
			assert.NotContains(t, string(data), "private-credential")
			request := ChannelWeightRequest{Revision: snapshot.Revision, Operation: "multiply", Value: "10", IDs: []int{1, 2, 3, 4, 5, 6, 7, 8, 9}}
			preview, err := ChangeChannelWeights(root, request, true)
			require.NoError(t, err)
			assert.Equal(t, []int{3, 4, 5, 6, 7, 9}, preview.Skipped)
			assert.Equal(t, []ChannelWeightChange{{1, 1, 10}, {2, 3, 30}, {8, 3, 30}}, preview.Changes)
			assert.NotEmpty(t, preview.PreviewToken)
			unmodified, err := GetChannelWeights(root)
			require.NoError(t, err)
			assert.Equal(t, snapshot, unmodified)
			_, err = ChangeChannelWeights(root, request, false)
			require.ErrorIs(t, err, ErrChannelWeightConflict)
			request.PreviewToken = preview.PreviewToken
			tampered := request
			tampered.Value = "5"
			_, err = ChangeChannelWeights(root, tampered, false)
			require.ErrorIs(t, err, ErrChannelWeightConflict)
			_, err = ChangeChannelWeights(weightTestSession(2), request, false)
			require.ErrorIs(t, err, ErrChannelWeightConflict)
			require.NoError(t, db.Model(&Channel{}).Where("id = ?", 2).Update("weight", 4).Error)
			_, err = ChangeChannelWeights(root, request, false)
			require.ErrorIs(t, err, ErrChannelWeightConflict)
			require.NoError(t, db.Model(&Channel{}).Where("id = ?", 2).Update("weight", 3).Error)
			// An unavailable audit ledger must roll back both weight copies
			// and the sync event, even though writes precede the audit.
			LOG_DB = nil
			_, err = ChangeChannelWeights(root, request, false)
			LOG_DB = db
			require.Error(t, err)
			unmodified, err = GetChannelWeights(root)
			require.NoError(t, err)
			assert.Equal(t, snapshot, unmodified)
			var total int64
			require.NoError(t, db.Model(&SystemTask{}).Count(&total).Error)
			assert.Zero(t, total)
			require.NoError(t, db.Model(&Ability{}).Where("channel_id = ? AND weight = ?", 1, 1).Count(&total).Error)
			assert.EqualValues(t, 4, total)

			// Submit the very same confirmation from two independent handlers.
			if dialect != "sqlite" {
				pool, err := db.DB()
				require.NoError(t, err)
				pool.SetMaxOpenConns(2)
			}
			var results [2]ChannelWeightResult
			var errs [2]error
			var wg sync.WaitGroup
			for i := range 2 {
				wg.Go(func() { results[i], errs[i] = ChangeChannelWeights(weightTestSession(1), request, false) })
			}
			wg.Wait()
			winner := 0
			if errs[0] != nil {
				winner = 1
			}
			require.NoError(t, errs[winner])
			require.ErrorIs(t, errs[1-winner], ErrChannelWeightConflict)
			applied := results[winner]
			require.NotEmpty(t, applied.EventID)
			assert.Equal(t, preview.Changes, applied.Changes)
			require.NoError(t, db.Model(&SystemTask{}).Count(&total).Error)
			assert.EqualValues(t, 1, total)
			var saved []Channel
			require.NoError(t, db.Order("id").Find(&saved).Error)
			require.Len(t, saved, len(rows))
			for i, w := range []int{10, 30, 0, 5, 4, 8, 2, 30, 0} {
				assert.Equal(t, w, saved[i].GetWeight())
				assert.Equal(t, rows[i].Status, saved[i].Status)
				assert.Equal(t, rows[i].Key, saved[i].Key)
				assert.Equal(t, rows[i].Group, saved[i].Group)
				assert.Equal(t, rows[i].UsedQuota, saved[i].UsedQuota)
				assert.Equal(t, rows[i].GetPriority(), saved[i].GetPriority())
				require.NoError(t, db.Model(&Ability{}).Where("channel_id = ? AND weight = ?", i+1, w).Count(&total).Error)
				assert.EqualValues(t, 4, total)
			}
			updated, err := GetChannelWeights(root)
			require.NoError(t, err)
			require.Len(t, updated.History, 1)
			assert.Equal(t, applied.Revision, updated.Revision)
			assert.Equal(t, applied.Changes, updated.History[0].Changes)
			assert.Equal(t, "test-operator", updated.History[0].Username)
			undo := ChannelWeightRequest{Revision: updated.Revision, Operation: "undo", UndoOf: applied.EventID}
			require.NoError(t, db.Model(&Channel{}).Where("id = ?", 1).Update("weight", 7).Error)
			drifted, err := GetChannelWeights(root)
			require.NoError(t, err)
			undo.Revision = drifted.Revision
			_, err = ChangeChannelWeights(root, undo, true)
			assert.ErrorIs(t, err, ErrChannelWeightConflict, "undo must preserve later manual edits")
			require.NoError(t, db.Model(&Channel{}).Where("id = ?", 1).Update("weight", 10).Error)
			undo.Revision = updated.Revision
			inverse, err := ChangeChannelWeights(root, undo, true)
			require.NoError(t, err)
			undo.PreviewToken = inverse.PreviewToken
			reverted, err := ChangeChannelWeights(root, undo, false)
			require.NoError(t, err)
			after, err := GetChannelWeights(root)
			require.NoError(t, err)
			assert.Equal(t, snapshot.Items, after.Items)
			assert.Equal(t, reverted.Revision, after.Revision)
			require.Len(t, after.History, 2)
			assert.Equal(t, applied.EventID, after.History[0].UndoOf)
			_, err = ChangeChannelWeights(root, request, false)
			require.ErrorIs(t, err, ErrChannelWeightConflict, "undo must not reactivate an old confirmation")

			custom := ChannelWeightRequest{Revision: after.Revision, Operation: "custom", IncludeZero: true, IncludeDisabled: true,
				Custom: []ChannelWeightInput{{1, 8}, {3, 5}, {4, 7}, {5, 7}, {6, 7}, {7, 7}, {9, 7}}}
			manual, err := ChangeChannelWeights(root, custom, true)
			require.NoError(t, err)
			assert.Equal(t, []int{5, 6, 7, 9}, manual.Skipped)
			assert.Equal(t, []ChannelWeightChange{{1, 1, 8}, {3, 0, 5}, {4, 5, 7}}, manual.Changes)
			custom.PreviewToken = manual.PreviewToken
			// A missing routing record must not leave the other routes or
			// the channel row partially edited.
			require.NoError(t, db.Where("channel_id = ? AND model = ?", 1, "sol").Delete(&Ability{}).Error)
			_, err = ChangeChannelWeights(root, custom, false)
			require.ErrorIs(t, err, ErrChannelWeightConflict)
			require.NoError(t, rows[0].AddAbilities(db))
			// Exercise a real independent audit store. First omit its table to
			// force receipt insertion to fail after the main audit was written.
			separate, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			require.NoError(t, err)
			pool, err := separate.DB()
			require.NoError(t, err)
			pool.SetMaxOpenConns(1)
			t.Cleanup(func() { require.NoError(t, pool.Close()) })
			LOG_DB = separate
			common.SetLogDatabaseType(common.DatabaseTypeSQLite)
			_, err = ChangeChannelWeights(root, custom, false)
			require.Error(t, err)
			unchanged, err := GetChannelWeights(root)
			require.NoError(t, err)
			require.Equal(t, after, unchanged)
			require.NoError(t, separate.AutoMigrate(&AuditLog{}))
			edited, err := ChangeChannelWeights(root, custom, false)
			require.NoError(t, err)
			var receipt AuditLog
			require.NoError(t, separate.Take(&receipt).Error)
			assert.Equal(t, "channel.audit_receipt", receipt.Action)
			assert.Equal(t, edited.EventID+"-receipt", receipt.EventId)
			require.NoError(t, db.Model(&Ability{}).Where("channel_id = ? AND weight = ? AND enabled = ?", 4, 7, false).Count(&total).Error)
			assert.EqualValues(t, 4, total, "changing a disabled channel must not enable it")

			// Recovery entering a trial must block undo. An unrelated channel
			// joining the pool should not block a fresh undo preview.
			require.NoError(t, db.Model(&Channel{}).Where("id = ?", 1).Update("other_info", rows[4].OtherInfo).Error)
			protected, err := GetChannelWeights(root)
			require.NoError(t, err)
			require.Len(t, protected.History, 3)
			undo = ChannelWeightRequest{Revision: protected.Revision, Operation: "undo", UndoOf: edited.EventID}
			_, err = ChangeChannelWeights(root, undo, true)
			require.ErrorIs(t, err, ErrChannelWeightConflict)
			require.NoError(t, db.Model(&Channel{}).Where("id = ?", 1).Update("other_info", "").Error)
			require.NoError(t, db.Create(&Channel{Id: 10, Name: "unrelated", Weight: common.GetPointer(uint(13))}).Error)
			latest, err := GetChannelWeights(root)
			require.NoError(t, err)
			undo.Revision = latest.Revision
			inverse, err = ChangeChannelWeights(root, undo, true)
			require.NoError(t, err)
			undo.PreviewToken = inverse.PreviewToken
			_, err = ChangeChannelWeights(root, undo, false)
			require.NoError(t, err)
			restored, err := GetChannelWeights(root)
			require.NoError(t, err)
			require.Len(t, restored.Items, len(rows)+1)
			assert.Equal(t, snapshot.Items, restored.Items[:len(rows)])
			assert.Equal(t, 13, restored.Items[len(rows)].Weight)
			for _, id := range []int{3, 4} {
				require.NoError(t, db.Model(&Ability{}).Where("channel_id = ? AND weight = ? AND enabled = ?", id, weights[id-1], id == 3).Count(&total).Error)
				assert.EqualValues(t, 4, total)
			}
			testWeightChunkBoundary(t, db, root)
		})
	}
}

func testWeightChunkBoundary(t *testing.T, db *gorm.DB, root *gin.Context) {
	t.Helper()
	// The last channel is in a second SQL batch. Omit its route first to
	// verify a second-batch failure rolls back all 500 earlier changes.
	const n = 501
	channels, abilities := make([]Channel, n), make([]Ability, n)
	req := ChannelWeightRequest{Operation: "multiply", Value: "10"}
	for i := range n {
		id := 1000 + i
		channels[i] = Channel{Id: id, Weight: common.GetPointer(uint(3)), Status: common.ChannelStatusEnabled,
			Name: "chunk", Group: "batch", Models: "mock"}
		abilities[i] = Ability{Group: "batch", Model: "mock", ChannelId: id, Weight: 3, Enabled: true}
		req.IDs = append(req.IDs, id)
	}
	require.NoError(t, db.CreateInBatches(channels, 15).Error)
	require.NoError(t, db.CreateInBatches(abilities[:n-1], 100).Error)
	before, err := GetChannelWeights(root)
	require.NoError(t, err)
	req.Revision = before.Revision
	preview, err := ChangeChannelWeights(root, req, true)
	require.NoError(t, err)
	require.Len(t, preview.Changes, n)
	req.PreviewToken = preview.PreviewToken
	_, err = ChangeChannelWeights(root, req, false)
	require.ErrorIs(t, err, ErrChannelWeightConflict)
	var count int64
	require.NoError(t, db.Model(&Channel{}).Where("id >= ? AND weight = ?", 1000, 3).Count(&count).Error)
	require.EqualValues(t, n, count)
	require.NoError(t, db.Model(&Ability{}).Where("channel_id >= ? AND weight = ?", 1000, 3).Count(&count).Error)
	require.EqualValues(t, n-1, count)
	require.NoError(t, db.Create(&abilities[n-1]).Error)
	done, err := ChangeChannelWeights(root, req, false)
	require.NoError(t, err)
	after, err := GetChannelWeights(root)
	require.NoError(t, err)
	require.Len(t, after.History, len(before.History)+1)
	require.Equal(t, done.EventID, after.History[0].EventID)
	require.Equal(t, preview.Changes, after.History[0].Changes)
	require.NoError(t, db.Model(&Channel{}).Where("id >= ? AND weight = ?", 1000, 30).Count(&count).Error)
	require.EqualValues(t, n, count)
	require.NoError(t, db.Model(&Ability{}).Where("channel_id >= ? AND weight = ?", 1000, 30).Count(&count).Error)
	require.EqualValues(t, n, count)
}
