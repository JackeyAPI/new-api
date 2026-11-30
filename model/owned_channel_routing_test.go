package model

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestOwnedRoutesRequireGroupAndModel(t *testing.T) {
	useScheduledChannelDatabase(t)
	channel := Channel{OwnerUserID: 19, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(1)), Name: "unassigned", Key: "sample", Group: "default", Models: "", Status: common.ChannelStatusEnabled}
	require.NoError(t, DB.Create(&channel).Error)
	require.NoError(t, channel.AddAbilities(nil))
	var count int64
	require.NoError(t, DB.Model(&Ability{}).Where("channel_id = ?", channel.Id).Count(&count).Error)
	require.Zero(t, count)
	channel.Group, channel.Models = " , ,", "a,, b"
	require.NoError(t, DB.Model(&channel).Select("group", "models").Updates(&channel).Error)
	require.NoError(t, channel.UpdateAbilities(nil))
	// A stale legacy ability cannot grant a route the channel no longer has.
	require.NoError(t, DB.Create(&Ability{ChannelId: channel.Id, Group: "default", Model: "a", Enabled: true}).Error)
	for _, memory := range []bool{false, true} {
		common.MemoryCacheEnabled = memory
		InitChannelCache()
		for _, group := range []string{"", "default"} {
			require.False(t, IsChannelEnabledForGroupModel(group, "a", channel.Id))
			ch, err := GetRandomSatisfiedChannel(group, "a", 0, nil)
			require.NoError(t, err)
			require.Nil(t, ch)
		}
	}
	channel.Group = "group-x, , "
	require.NoError(t, DB.Model(&channel).Update("group", channel.Group).Error)
	require.NoError(t, channel.UpdateAbilities(nil))
	var rows []Ability
	require.NoError(t, DB.Where("channel_id = ?", channel.Id).Order("model").Find(&rows).Error)
	require.Len(t, rows, 2)
	assert.Equal(t, "group-x", rows[0].Group)
	assert.Equal(t, "a", rows[0].Model)
	assert.Equal(t, "b", rows[1].Model)
	for _, memory := range []bool{false, true} {
		common.MemoryCacheEnabled = memory
		InitChannelCache()
		require.True(t, IsChannelEnabledForGroupModel("group-x", "a", channel.Id))
	}
	// A stale enabled ability and a platform-assigned group alone cannot
	// bypass the explicit positive-weight requirement.
	require.NoError(t, DB.Model(&channel).Update("weight", 0).Error)
	for _, memory := range []bool{false, true} {
		common.MemoryCacheEnabled = memory
		InitChannelCache()
		require.False(t, IsChannelEnabledForGroupModel("group-x", "a", channel.Id))
		selected, err := GetRandomSatisfiedChannel("group-x", "a", 0, nil)
		require.NoError(t, err)
		require.Nil(t, selected)
	}

}

func TestPlatformBlockAndBulkCleanupOfOwnedChannels(t *testing.T) {
	useScheduledChannelDatabase(t)
	tag := "operator"
	group := Channel{OwnerUserID: 51, Name: "partner", Key: "active", Group: "customer", Models: "routed", Status: common.ChannelStatusEnabled, Tag: &tag}
	platform := Channel{Name: "platform", Key: "platform", Group: "customer", Models: "routed", Status: common.ChannelStatusEnabled, Tag: &tag}
	require.NoError(t, group.Insert())
	require.NoError(t, platform.Insert())
	InitChannelCache()

	before := channelsRevision(t)
	written, err := SetPlatformChannelStatuses([]int{platform.Id, group.Id, group.Id}, common.ChannelStatusManuallyDisabled, "maintenance")
	require.NoError(t, err)
	require.ElementsMatch(t, []int{platform.Id, group.Id}, written)
	require.Equal(t, before+1, channelsRevision(t))
	require.NoError(t, DB.First(&group, group.Id).Error)
	require.True(t, group.PlatformBlocked)
	require.False(t, UpdateChannelStatus(group.Id, "active", common.ChannelStatusEnabled, ""))
	deleted, err := DeleteDisabledChannel()
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)
	require.NoError(t, DB.First(&group, group.Id).Error)
	require.ErrorIs(t, DB.First(&platform, platform.Id).Error, gorm.ErrRecordNotFound)
	require.NoError(t, EnableChannelByTag(tag))
	require.NoError(t, DB.First(&group, group.Id).Error)
	require.False(t, group.PlatformBlocked)
	require.Equal(t, common.ChannelStatusEnabled, group.Status)
	require.False(t, UpdateChannelStatus(group.Id, "old-credential", common.ChannelStatusAutoDisabled, "rejected"))
	require.NoError(t, DB.First(&group, group.Id).Error)
	require.Equal(t, common.ChannelStatusEnabled, group.Status)
}

func TestTaggedChannelAndAbilityUpdatesRollbackTogether(t *testing.T) {
	useScheduledChannelDatabase(t)
	tag := "initial"
	owned := Channel{OwnerUserID: 67, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(1)), Key: "first", Models: "old-model", Group: "default", Status: common.ChannelStatusEnabled, Tag: &tag}
	require.NoError(t, owned.Insert())
	const callback = "test:fail-tag-abilities"
	require.NoError(t, DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Model.(*Ability); ok {
			_ = tx.AddError(errors.New("ability unavailable"))
		}
	}))
	t.Cleanup(func() { DB.Callback().Update().Remove(callback) })
	require.Error(t, DisableChannelByTag(tag))
	var stored Channel
	require.NoError(t, DB.First(&stored, owned.Id).Error)
	require.False(t, stored.PlatformBlocked)
	require.Equal(t, common.ChannelStatusEnabled, stored.Status)
	newTag, newModel := "new-tag", "new-model"
	const create = "test:fail-new-abilities"
	require.NoError(t, DB.Callback().Create().Before("gorm:create").Register(create, func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "Ability" {
			_ = tx.AddError(errors.New("ability unavailable"))
		}
	}))
	t.Cleanup(func() { DB.Callback().Create().Remove(create) })
	require.Error(t, EditChannelByTag(tag, &newTag, nil, &newModel, nil, nil, nil, nil, nil))
	require.NoError(t, DB.First(&stored, owned.Id).Error)
	require.Equal(t, tag, stored.GetTag())
	require.Equal(t, "old-model", stored.Models)
	var ability Ability
	require.NoError(t, DB.Where("channel_id = ?", owned.Id).Take(&ability).Error)
	require.True(t, ability.Enabled)
	require.Equal(t, "old-model", ability.Model)
}

func TestRepeatedOwnedChannelFailuresCoalesce(t *testing.T) {
	useScheduledChannelDatabase(t)
	channel := Channel{OwnerUserID: 71, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(1)), Key: "active", Group: "group", Models: "model", Status: common.ChannelStatusEnabled}
	require.NoError(t, channel.Insert())
	InitChannelCache()
	var mu sync.Mutex
	var lockedReads int
	const callback = "test:count-owned-reads"
	require.NoError(t, DB.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "Channel" {
			mu.Lock()
			lockedReads++
			mu.Unlock()
		}
	}))
	t.Cleanup(func() { DB.Callback().Query().Remove(callback) })
	var wg sync.WaitGroup
	start := make(chan struct{})
	changed := make(chan bool, 32)
	for i := range 32 {
		wg.Go(func() {
			<-start
			changed <- UpdateChannelStatus(channel.Id, "active", common.ChannelStatusAutoDisabled, fmt.Sprintf("failure-%d", i))
		})
	}
	close(start)
	wg.Wait()
	close(changed)
	n := 0
	for result := range changed {
		if result {
			n++
		}
	}
	require.Equal(t, 1, n)
	mu.Lock()
	reads := lockedReads
	mu.Unlock()
	require.LessOrEqual(t, reads, 3, "one initial read, one locked read and one local cache-row reload")
	cached, err := CacheGetChannel(channel.Id)
	require.NoError(t, err)
	require.Equal(t, common.ChannelStatusAutoDisabled, cached.Status)
}

// On engines with row locks an owner may already be changing credentials and
// status when an operator begins a tag edit. The tag edit must rebuild the
// abilities from the newer committed status.
func TestTagEditWaitsForConcurrentOwnerChange(t *testing.T) {
	useScheduledChannelDatabase(t)
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		t.Skip("requires PostgreSQL or MySQL row locks")
	}
	common.MemoryCacheEnabled = false
	tag, nextModel := "supplier-tag", "new-model"
	channel := Channel{OwnerUserID: 47, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(1)), Key: "old", Models: "old-model", Group: "assigned", Status: common.ChannelStatusEnabled, Tag: &tag}
	require.NoError(t, channel.Insert())
	rowLocked := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	resume := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(resume)
	ownerResult := make(chan error, 1)
	go func() {
		_, err := UpdateChannelLocked(channel.Id, func(stored *Channel) error {
			close(rowLocked)
			<-release
			stored.Key = "new"
			stored.Status = common.ChannelStatusManuallyDisabled
			return nil
		})
		ownerResult <- err
	}()
	select {
	case <-rowLocked:
	case <-time.After(10 * time.Second):
		t.Fatal("owner did not acquire row lock")
	}
	const callback = "test:tag-for-update"
	tagReading := make(chan struct{})
	var queryOnce sync.Once
	require.NoError(t, DB.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Clauses["FOR"]; ok {
			queryOnce.Do(func() { close(tagReading) })
		}
	}))
	t.Cleanup(func() { DB.Callback().Query().Remove(callback) })
	tagResult := make(chan error, 1)
	go func() { tagResult <- EditChannelByTag(tag, nil, nil, &nextModel, nil, nil, nil, nil, nil) }()
	select {
	case <-tagReading:
	case <-time.After(10 * time.Second):
		t.Fatal("tag edit did not try to lock rows")
	}
	select {
	case err := <-tagResult:
		t.Fatalf("tag edit completed with owner holding lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	resume()
	require.NoError(t, <-ownerResult)
	require.NoError(t, <-tagResult)
	var stored Channel
	require.NoError(t, DB.First(&stored, channel.Id).Error)
	assert.Equal(t, nextModel, stored.Models)
	assert.Equal(t, "new", stored.Key)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, stored.Status)
	var abilities []Ability
	require.NoError(t, DB.Where("channel_id = ?", channel.Id).Find(&abilities).Error)
	require.Len(t, abilities, 1)
	assert.Equal(t, nextModel, abilities[0].Model)
	assert.False(t, abilities[0].Enabled)
}

func TestOwnedModelLimitAcrossTagAndAbilityWriters(t *testing.T) {
	useScheduledChannelDatabase(t)
	normalized, err := NormalizeOwnedChannelModels(" a, ,b,a, ")
	require.NoError(t, err)
	assert.Equal(t, "a,b", normalized)
	names := make([]string, 101)
	for i := range names {
		names[i] = fmt.Sprintf("model-%03d", i)
	}
	full := strings.Join(names[:100], ",")
	limit, err := NormalizeOwnedChannelModels(full)
	require.NoError(t, err)
	assert.Equal(t, full, limit)
	tooMany := strings.Join(names, ",")
	tag := "role-models-limit"
	channel := Channel{OwnerUserID: 73, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(1)), Name: "limited", Models: "model", Group: "assigned", Key: "key", Tag: &tag}
	require.NoError(t, channel.Insert())
	require.Error(t, EditChannelByTag(tag, nil, nil, &tooMany, nil, nil, nil, nil, nil))
	var stored Channel
	require.NoError(t, DB.Take(&stored, channel.Id).Error)
	assert.Equal(t, "model", stored.Models)
	channel.Models = tooMany
	require.Error(t, channel.UpdateAbilities(nil))
	var abilities []Ability
	require.NoError(t, DB.Where("channel_id = ?", channel.Id).Find(&abilities).Error)
	require.Len(t, abilities, 1)
	assert.Equal(t, "model", abilities[0].Model)
}

func TestOwnedPlatformAuditFailureRollsBackBatch(t *testing.T) {
	useScheduledChannelDatabase(t)
	tag := "before"
	var ids []int
	for _, name := range []string{"one", "two"} {
		channel := Channel{OwnerUserID: 80, OwnedApprovedAt: 1, Weight: common.GetPointer(uint(1)), Key: "fixture", Name: name, Group: "assigned", Models: "model", Status: common.ChannelStatusEnabled, Tag: &tag}
		require.NoError(t, channel.Insert())
		ids = append(ids, channel.Id)
	}
	denied := errors.New("audit unavailable")
	hook := func(tx *gorm.DB, before, after *Channel) error {
		require.NotEqual(t, before, after)
		if after.Id == ids[1] {
			return denied
		}
		return nil
	}
	nextTag := "after"
	for _, update := range []func() error{
		func() error {
			_, err := SetPlatformChannelStatuses(ids, common.ChannelStatusManuallyDisabled, "platform freeze", hook)
			return err
		},
		func() error { return DisableChannelByTag(tag, hook) },
		func() error { return EditChannelByTag(tag, &nextTag, nil, nil, nil, nil, nil, nil, nil, hook) },
		func() error { return BatchSetChannelTag(ids, &nextTag, hook) },
	} {
		require.ErrorIs(t, update(), denied)
		for _, id := range ids {
			channel, err := GetChannelById(id, false)
			require.NoError(t, err)
			require.False(t, channel.PlatformBlocked)
			require.Equal(t, common.ChannelStatusEnabled, channel.Status)
			require.Equal(t, tag, channel.GetTag())
			var ability Ability
			require.NoError(t, DB.Where("channel_id = ?", id).Take(&ability).Error)
			require.True(t, ability.Enabled)
			require.NotNil(t, ability.Tag)
			require.Equal(t, tag, *ability.Tag)
		}
	}
}

func TestOwnedChannelAdmissionUpgrade(t *testing.T) {
	useScheduledChannelDatabase(t)
	// The preceding release's channels schema differs only by this column.
	require.NoError(t, DB.Migrator().DropColumn(&Channel{}, "OwnedApprovedAt"))
	assigned := Channel{OwnerUserID: 10, Weight: common.GetPointer(uint(1)), Key: "existing", Group: "old-group", Models: "old-model", Status: common.ChannelStatusEnabled}
	draft := Channel{OwnerUserID: 11, Weight: common.GetPointer(uint(0)), Key: "draft", Group: "old-group", Models: "old-model"}
	platform := Channel{Weight: common.GetPointer(uint(1)), Key: "platform", Group: "old-group", Models: "old-model"}
	for _, ch := range []*Channel{&assigned, &draft, &platform} {
		require.NoError(t, DB.Omit("owned_approved_at").Create(ch).Error)
	}
	var original int64
	for range 2 {
		require.NoError(t, DB.AutoMigrate(&Channel{}))
		require.NoError(t, migrateOwnedChannelAdmissions(DB))
		ch, err := GetChannelById(assigned.Id, true)
		require.NoError(t, err)
		require.NotZero(t, ch.OwnedApprovedAt)
		if original != 0 {
			require.Equal(t, original, ch.OwnedApprovedAt)
		}
		original = ch.OwnedApprovedAt
		assert.True(t, ch.OwnedRouteMatches("old-group", "old-model"))
		assert.Equal(t, "existing", ch.Key)
		for _, id := range []int{draft.Id, platform.Id} {
			ch, err := GetChannelById(id, true)
			require.NoError(t, err)
			assert.Zero(t, ch.OwnedApprovedAt)
		}
	}
}

func TestBulkMetadataRemovalCannotChangeApprovedSupplier(t *testing.T) {
	useScheduledChannelDatabase(t)
	common.MemoryCacheEnabled = false
	db := DB
	require.NoError(t, db.AutoMigrate(&Option{}, &Model{}))
	t.Cleanup(func() { require.NoError(t, db.Migrator().DropTable(&Model{}, &Option{})) })
	meta := Model{ModelName: "approved-model", NameRule: NameRuleExact}
	require.NoError(t, db.Create(&meta).Error)
	platform := Channel{Name: "platform", Models: "approved-model,other", Key: "platform", Group: "market", Status: common.ChannelStatusEnabled}
	owned := Channel{OwnerUserID: 21, OwnedApprovedAt: 123, Name: "frozen", Models: "approved-model,second", Group: "market", Weight: common.GetPointer(uint(1)), Key: "supplier", Status: common.ChannelStatusEnabled}
	for _, ch := range []*Channel{&platform, &owned} {
		require.NoError(t, ch.Insert())
	}
	_, err := DeleteModelMetadata([]int{meta.Id}, true, false)
	require.ErrorContains(t, err, "individual channel editor")
	for _, ch := range []*Channel{&platform, &owned} {
		stored, err := GetChannelById(ch.Id, true)
		require.NoError(t, err)
		assert.Equal(t, ch.Models, stored.Models)
		assert.True(t, IsChannelEnabledForGroupModel("market", "approved-model", ch.Id))
	}
	require.NoError(t, db.Take(&meta, meta.Id).Error)
}
