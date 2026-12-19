package controller

import (
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func ownerCall(t *testing.T, role int, h gin.HandlerFunc, query, payload string) *httptest.ResponseRecorder {
	t.Helper()
	method := "GET"
	if payload != "" {
		method = "POST"
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("id", 9000)
	c.Set("username", "operator")
	c.Set("role", role)
	c.Request = httptest.NewRequestWithContext(t.Context(), method, "/api/channel/?"+query, strings.NewReader(payload))
	c.Request.Header.Set("Content-Type", "application/json")
	h(c)
	if w.Code == 200 && role == common.RoleRootUser {
		require.Equal(t, c.Query("owner_user_id"), w.Result().Header.Get("X-Channel-Owner-Id"))
	}
	return w
}

func ownerFixtures(t *testing.T) (*gorm.DB, []model.Channel) {
	t.Helper()
	db := supplierWriteDB(t)
	var rows []model.Channel
	for i, owner := range []int{1720, 1721, 0, 1720} {
		ch := model.Channel{
			OwnerUserID: owner, Name: fmt.Sprintf("fixture-%d", i), Key: "not-for-list", Type: 1,
			Status: common.ChannelStatusEnabled, Weight: new(uint(10)), Priority: new(int64(1)),
			Tag: new("T6"), BaseURL: new("https://1.1.1.1"), Models: "alpha", Group: "default", OwnedApprovedAt: 1,
		}
		if i == 1 {
			ch.Models = "alpha,foreign"
			ch.BaseURL = new("https://127.0.0.1")
		}
		if i == 3 {
			ch.Type, ch.Group, ch.Tag = 3, "alt", new("T5")
			ch.PlatformBlocked, ch.Status = true, common.ChannelStatusManuallyDisabled
		}
		require.NoError(t, db.Create(&ch).Error)
		require.NoError(t, ch.AddAbilities(db))
		rows = append(rows, ch)
	}
	return db, rows
}

func TestRootChannelOwnerListing(t *testing.T) {
	db, _ := ownerFixtures(t)
	require.NoError(t, db.Model(&model.User{}).Where("id = ?", 1721).Update("status", common.UserStatusDisabled).Error)
	w := ownerCall(t, common.RoleRootUser, GetRootChannelOwners, "", "")
	require.JSONEq(t, `{"success":true,"message":"","data":[{"id":1720,"username":"provider1720"},{"id":1721,"username":"provider1721"}]}`, w.Body.String())

	for _, tc := range []struct {
		h      gin.HandlerFunc
		query  string
		total  int
		names  []string
		counts map[int]int
	}{
		{GetAllChannels, "owner_user_id=1720", 2, []string{"fixture-0", "fixture-3"}, map[int]int{1: 1, 3: 1}},
		{GetAllChannels, "owner_user_id=0", 1, []string{"fixture-2"}, map[int]int{1: 1}},
		{GetAllChannels, "owner_user_id=1720&group=default&status=enabled", 1, []string{"fixture-0"}, map[int]int{1: 1}},
		{GetAllChannels, "owner_user_id=1720&type=3", 1, []string{"fixture-3"}, map[int]int{1: 1, 3: 1}},
		{GetAllChannels, "owner_user_id=1720&tag_mode=true", 2, []string{"fixture-0", "fixture-3"}, map[int]int{1: 1, 3: 1}},
		{GetAllChannels, "owner_user_id=1720&id_sort=true&page_size=1&p=2", 2, []string{"fixture-0"}, map[int]int{1: 1, 3: 1}},
		{SearchChannels, "owner_user_id=1720&keyword=fixture&model=alpha&type=1", 1, []string{"fixture-0"}, map[int]int{1: 1, 3: 1}},
		{SearchChannels, "owner_user_id=1720&keyword=fixture-0&tag_mode=true", 1, []string{"fixture-0"}, map[int]int{1: 1}},
		{SearchChannels, "owner_user_id=1720&keyword=fixture-1&tag_mode=true", 0, []string{}, map[int]int{}},
		{SearchChannels, "owner_user_id=1720&model=foreign", 0, []string{}, map[int]int{}},
		{GetAllChannels, "owner_user_id=9999", 0, []string{}, map[int]int{}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			w := ownerCall(t, common.RoleRootUser, tc.h, tc.query, "")
			var res struct {
				Success bool
				Data    struct {
					Items      []rootChannelRow
					Total      int
					TypeCounts map[int]int `json:"type_counts"`
				}
			}
			require.NoError(t, common.Unmarshal(w.Body.Bytes(), &res))
			require.True(t, res.Success, w.Body.String())
			require.NotContains(t, w.Body.String(), "not-for-list")
			require.Equal(t, tc.total, res.Data.Total)
			require.Equal(t, tc.counts, res.Data.TypeCounts)
			var names []string
			for _, r := range res.Data.Items {
				names = append(names, r.Name)
				if r.Name == "fixture-2" {
					require.Zero(t, r.OwnerUserID)
					require.Empty(t, r.OwnerUsername)
				} else {
					require.Equal(t, 1720, r.OwnerUserID)
					require.Equal(t, "provider1720", r.OwnerUsername)
				}
				require.Equal(t, r.Name == "fixture-3", r.PlatformBlocked)
			}
			require.ElementsMatch(t, tc.names, names)
		})
	}
	for _, role := range []int{common.RoleRootUser, common.RoleAdminUser} {
		w = ownerCall(t, role, GetAllChannels, "", "")
		require.Empty(t, w.Result().Header.Get("X-Channel-Owner-Id"))
		require.Contains(t, w.Body.String(), `"total":4`)
		require.Equal(t, role == common.RoleRootUser, strings.Contains(w.Body.String(), "owner_username"))
	}
}

func TestRootChannelOwnerTagMutations(t *testing.T) {
	db, rows := ownerFixtures(t)
	call := func(h gin.HandlerFunc, query, body string, ok bool) string {
		t.Helper()
		w := ownerCall(t, common.RoleRootUser, h, query, body)
		require.Contains(t, w.Body.String(), fmt.Sprintf(`"success":%t`, ok))
		return w.Body.String()
	}
	check := func(i int, tag string, enabled, blocked bool) {
		t.Helper()
		var row model.Channel
		require.NoError(t, db.First(&row, rows[i].Id).Error)
		require.Equal(t, tag, row.GetTag())
		require.Equal(t, enabled, row.Status == common.ChannelStatusEnabled)
		require.Equal(t, blocked, row.PlatformBlocked)
		var ability model.Ability
		require.NoError(t, db.Where("channel_id = ?", row.Id).First(&ability).Error)
		require.Equal(t, enabled, ability.Enabled)
		require.Equal(t, tag, *ability.Tag)
	}
	const a = "owner_user_id=1720"
	const t6 = `{"scoped_tag":"T6"}`
	require.NotContains(t, call(GetTagModels, a+"&tag=T6", "", true), "foreign")
	require.Contains(t, call(GetTagModels, "tag=T6", "", true), "foreign")
	call(DisableTagChannels, a, t6, true)
	check(0, "T6", false, true)
	check(1, "T6", true, false)
	check(2, "T6", true, false)
	// The unrelated owner's URL is invalid. Even the preflight must not inspect it.
	call(EnableTagChannels, a, t6, true)
	check(0, "T6", true, false)
	call(EditTagChannels, a, `{"scoped_tag":"T6","new_tag":"moved"}`, true)
	check(0, "moved", true, false)
	check(1, "T6", true, false)
	call(DisableTagChannels, "owner_user_id=0", t6, true)
	check(2, "T6", false, false)
	check(1, "T6", true, false)
	call(BatchSetChannelTag, a, fmt.Sprintf(`{"ids":[%d,%d],"tag":"new"}`, rows[0].Id, rows[1].Id), false)
	check(0, "moved", true, false)
	check(1, "T6", true, false)
	call(BatchSetChannelTag, a, fmt.Sprintf(`{"ids":[%d],"tag":"T6"}`, rows[0].Id), true)
	check(0, "T6", true, false)
	for _, bad := range []string{t6, `{"tag":"T6","owner_user_id":1720}`, `{"tag":"T6","scoped_tag":"T6"}`} {
		call(DisableTagChannels, "", bad, false)
	}
	check(0, "T6", true, false)
	check(1, "T6", true, false)
	// No owner selector keeps legacy admin behavior.
	w := ownerCall(t, common.RoleAdminUser, DisableTagChannels, "", `{"tag":"T6"}`)
	require.Contains(t, w.Body.String(), `"success":true`)
	check(0, "T6", false, true)
	check(1, "T6", false, true)
}

func TestRootChannelOwnerInvalidSelectors(t *testing.T) {
	for i, h := range []gin.HandlerFunc{GetAllChannels, SearchChannels, GetTagModels, EnableTagChannels, DisableTagChannels, EditTagChannels, BatchSetChannelTag} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			for _, query := range []string{"owner_user_id=", "owner_user_id=-1", "owner_user_id=1.1", "owner_user_id=0&owner_user_id=1", "owner_user_id[]=1", "owner_user_id[0]=1&owner_user_id=0", "owner_user_id=%ZZ"} {
				w := ownerCall(t, common.RoleRootUser, h, query, `{"tag":"T6"}`)
				require.Equal(t, 400, w.Code, query)
			}
			w := ownerCall(t, common.RoleAdminUser, h, "owner_user_id=1720", `{"tag":"T6"}`)
			require.Equal(t, 403, w.Code)
		})
	}
}

func TestRootScopedBatchGuards(t *testing.T) {
	db, rows := ownerFixtures(t)
	const scope = "owner_user_id=1720"
	call := func(h gin.HandlerFunc, query, data string, success bool) {
		t.Helper()
		w := ownerCall(t, common.RoleRootUser, h, query, data)
		require.Contains(t, w.Body.String(), fmt.Sprintf(`"success":%t`, success))
	}
	for _, id := range []int{rows[1].Id, 9876543} {
		body := fmt.Sprintf(`{"ids":[%d,%d],"status":2}`, rows[0].Id, id)
		call(BatchUpdateChannelStatus, scope, body, false)
		call(DeleteChannelBatch, scope, body, false)
	}
	one := fmt.Sprintf(`{"scoped_ids":[%d,%d],"status":2}`, rows[0].Id, rows[0].Id)
	call(BatchUpdateChannelStatus, "", one, false)
	call(BatchUpdateChannelStatus, scope, one, true)
	call(DeleteDisabledChannel, scope, "", false)
	call(BatchSetChannelTag, scope, fmt.Sprintf(`{"ids":[%d,%d],"tag":"A"}`, rows[0].Id, rows[0].Id), true)
	var row model.Channel
	require.NoError(t, db.First(&row, rows[0].Id).Error)
	require.Equal(t, "A", row.GetTag())
	require.True(t, row.PlatformBlocked)
	call(DeleteChannelBatch, scope, one, true)
	var count int64
	require.NoError(t, db.Model(&model.Channel{}).Count(&count).Error)
	require.Equal(t, int64(3), count)
	w := ownerCall(t, common.RoleAdminUser, SearchChannels, "keyword=not-for-list", "")
	require.Contains(t, w.Body.String(), `"total":1`)
	require.Contains(t, w.Body.String(), "fixture-2")
	require.NotContains(t, w.Body.String(), "not-for-list")
}

func TestAdminExactPlatformKeySearch(t *testing.T) {
	db, rows := ownerFixtures(t)
	require.NoError(t, db.Model(&rows[2]).Update("key", "Abc_secret%25").Error)
	for _, tc := range []struct {
		query, body string
		total       int
	}{
		{"keyword=Abc_secret%2525", "", 1},
		{"", `{"keyword":"Abc_secret%25"}`, 1},
		{"", `{"keyword":"abc_secret%25"}`, 0},
		{"keyword=Abc_secret", "", 0},
		{"keyword=not-for-list", "", 0},
		{"group=alt", `{"keyword":"Abc_secret%25"}`, 0},
		{"", `{"keyword":"fixture-0"}`, 1},
	} {
		w := ownerCall(t, common.RoleAdminUser, SearchChannels, tc.query, tc.body)
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), fmt.Sprintf(`"total":%d`, tc.total))
		require.NotContains(t, w.Body.String(), "Abc_secret")
	}
	for _, body := range []string{`{}`, `{"keyword":" "}`, `{"keyword":3}`} {
		require.Equal(t, 400, ownerCall(t, common.RoleAdminUser, SearchChannels, "", body).Code)
	}
	require.Equal(t, 400, ownerCall(t, common.RoleAdminUser, SearchChannels, "keyword=one", `{"keyword":"two"}`).Code)
	require.Equal(t, 403, ownerCall(t, common.RoleAdminUser, SearchChannels, "owner_user_id=1720", `{"keyword":"fixture"}`).Code)
}
func TestRootTagEditDoesNotReleaseIsolation(t *testing.T) {
	db, rows := ownerFixtures(t)
	require.NoError(t, db.Model(&rows[0]).Update("other_info", `{"automation_state":"trial"}`).Error)
	w := ownerCall(t, common.RoleRootUser, EditTagChannels, "owner_user_id=1720", `{"scoped_tag":"T6","weight":50}`)
	require.Contains(t, w.Body.String(), `"success":false`)
	var stored model.Channel
	require.NoError(t, db.First(&stored, rows[0].Id).Error)
	require.Equal(t, 10, stored.GetWeight())
	require.True(t, model.HasActiveChannelAutomation(stored.GetOtherInfo()))
}
