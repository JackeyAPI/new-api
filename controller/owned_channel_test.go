package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestOwnedChannelUpgrade(t *testing.T) {
	dsn := os.Getenv("TEST_OWNED_CHANNEL_UPGRADE_DSN")
	if dsn == "" {
		t.Skip("no disposable database initialized by the previous version")
	}
	var dialector gorm.Dialector
	switch os.Getenv("TEST_OWNED_CHANNEL_UPGRADE_DIALECT") {
	case "sqlite":
		dialector = sqlite.Open(dsn)
	case "mysql":
		dialector = mysql.Open(dsn)
	case "postgres":
		dialector = postgres.Open(dsn)
	default:
		t.Fatal("unknown upgrade test database")
	}
	db, err := gorm.Open(dialector, &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.True(t, db.Migrator().HasIndex(&model.Channel{}, "idx_channels_name"))
	require.False(t, db.Migrator().HasColumn(&model.Channel{}, "OwnerUserID"))
	var oldChannel model.Channel
	require.NoError(t, db.Where("name = ?", "pre-owner-migration").Take(&oldChannel).Error)
	require.NotEmpty(t, oldChannel.Key)
	require.NoError(t, db.AutoMigrate(&model.Channel{}))
	require.NoError(t, db.AutoMigrate(&model.Channel{}))
	assert.True(t, db.Migrator().HasIndex(&model.Channel{}, "idx_channels_name"))
	assert.True(t, db.Migrator().HasIndex(&model.Channel{}, "idx_channels_owner_user_id"))
	var channel model.Channel
	require.NoError(t, db.First(&channel, oldChannel.Id).Error)
	assert.Equal(t, oldChannel, channel)
}

func TestOwnedChannelIsolationAndKeyRotation(t *testing.T) {
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.SystemTask{}, &model.AuditLog{}))
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}))
	const ownerID, otherOwnerID = 71, 72
	for _, id := range []int{ownerID, otherOwnerID} {
		require.NoError(t, db.Create(&model.User{Id: id, AffCode: strconv.Itoa(id), Username: "owner" + strconv.Itoa(id), Role: common.RoleChannelAdminUser, Status: common.UserStatusEnabled}).Error)
		seedSupplierSession(t, db, id)
	}
	other := model.Channel{
		Name: "other channel", OwnerUserID: otherOwnerID, Type: constant.ChannelTypeOpenAI,
		Key: "other-private-key", Status: common.ChannelStatusManuallyDisabled,
	}
	require.NoError(t, db.Create(&other).Error)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		userID, _ := strconv.Atoi(c.GetHeader("Test-User-ID"))
		c.Set("id", userID)
		setSupplierSession(c, userID)
		c.Set("role", common.RoleChannelAdminUser)
		c.Next()
	})
	router.POST("/", CreateOwnedChannel)
	router.GET("/", GetOwnedChannels)
	router.GET("/:id/keys", GetOwnedChannelKeys)
	router.PATCH("/:id/keys", UpdateOwnedChannelKeys)
	router.GET("/:id/consumption", GetOwnedChannelConsumption)
	router.POST("/:id/pause", PauseOwnedChannel)
	perform := func(method, path string, userID int, body string) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(context.WithValue(t.Context(), OwnedProbeTransportKey{}, probeTestTransport(probeTestSuccess)), method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Test-User-ID", strconv.Itoa(userID))
		router.ServeHTTP(recorder, req)
		return recorder
	}

	created := perform(http.MethodPost, "/", ownerID, `{"name":"owned", "keys":"owner-secret-first", "owner_user_id":72, "status":1, "base_url":"https://1.1.1.1"}`)
	assert.Equal(t, http.StatusOK, created.Code)
	var createResponse struct {
		Success bool
		Data    struct{ Id int }
	}
	require.NoError(t, common.Unmarshal(created.Body.Bytes(), &createResponse))
	require.True(t, createResponse.Success, created.Body.String())
	id := createResponse.Data.Id
	var stored model.Channel
	require.NoError(t, db.First(&stored, id).Error)
	assert.Equal(t, ownerID, stored.OwnerUserID)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, stored.Status)
	assert.Empty(t, stored.Models)
	require.NotNil(t, stored.BaseURL)
	assert.Equal(t, "https://1.1.1.1", *stored.BaseURL)
	assert.Empty(t, stored.Group)
	assert.NotContains(t, created.Body.String(), "owner-secret-first")

	list := perform(http.MethodGet, "/", ownerID, "")
	assert.Contains(t, list.Body.String(), `"name":"owned"`)
	assert.NotContains(t, list.Body.String(), "other channel")
	assert.NotContains(t, list.Body.String(), "owner-secret-first")

	path := "/" + strconv.Itoa(id)
	for _, route := range []struct{ method, suffix string }{
		{http.MethodGet, "/keys"}, {http.MethodPatch, "/keys"}, {http.MethodGet, "/consumption"}, {http.MethodPost, "/pause"},
	} {
		response := perform(route.method, path+route.suffix, otherOwnerID, `{"action":"replace","keys":"forged-secret"}`)
		assert.Equal(t, http.StatusNotFound, response.Code, route.method+" "+route.suffix)
	}

	at := common.GetTimestamp()
	require.NoError(t, model.LOG_DB.Create(&[]model.Log{
		{CreatedAt: at, ChannelId: id, UserId: 101, Type: model.LogTypeConsume, ModelName: "owned-usage", Quota: 75, Username: "private-customer"},
		{CreatedAt: at, ChannelId: id, UserId: 102, Type: model.LogTypeConsume, ModelName: "another-caller", Quota: 15, Ip: "192.0.2.1"},
		{CreatedAt: at, ChannelId: other.Id, UserId: ownerID, Type: model.LogTypeConsume, ModelName: "foreign-usage", Quota: 10},
		{CreatedAt: at, ChannelId: id, UserId: ownerID, Type: model.LogTypeError, ModelName: "internal-error"},
	}).Error)
	logs := perform(http.MethodGet, path+"/consumption?channel="+strconv.Itoa(other.Id)+"&type=5", ownerID, "")
	require.Equal(t, http.StatusOK, logs.Code)
	assert.Contains(t, logs.Body.String(), "owned-usage")
	assert.Contains(t, logs.Body.String(), "another-caller")
	assert.NotContains(t, logs.Body.String(), "foreign-usage")
	assert.NotContains(t, logs.Body.String(), "internal-error")
	assert.NotContains(t, logs.Body.String(), "private-customer")
	assert.NotContains(t, logs.Body.String(), "192.0.2.1")

	patchKeys := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		response := perform(http.MethodPatch, path+"/keys", ownerID, body)
		require.Contains(t, response.Body.String(), `"success":true`, response.Body.String())
		return response
	}
	require.NoError(t, db.Model(&stored).Update("models", "configured").Error)
	patchKeys(`{"action":"append","keys":"owner-secret-second","expected_base_url":"https://1.1.1.1","expected_type":1}`)
	patchKeys(`{"action":"append","keys":"owner-secret-second","expected_base_url":"https://1.1.1.1","expected_type":1}`)
	keys := perform(http.MethodGet, path+"/keys", ownerID, "")
	var keyResponse struct {
		Success bool
		Data    struct{ Keys []ownedChannelKey }
	}
	require.NoError(t, common.Unmarshal(keys.Body.Bytes(), &keyResponse))
	require.True(t, keyResponse.Success, keys.Body.String())
	require.Len(t, keyResponse.Data.Keys, 2)
	assert.NotContains(t, keys.Body.String(), "owner-secret")
	firstKeyID := keyResponse.Data.Keys[0].Id
	secondKeyID := keyResponse.Data.Keys[1].Id
	patchKeys(`{"action":"delete","key_id":"` + firstKeyID + `"}`)
	patchKeys(`{"action":"disable","key_id":"` + secondKeyID + `"}`)
	patchKeys(`{"action":"enable","key_id":"` + secondKeyID + `"}`)
	require.NoError(t, db.First(&stored, id).Error)
	assert.Equal(t, "owner-secret-second", stored.Key)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, stored.Status, "rotating keys must not enable an unconfigured channel")

	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", id).Update("models", "configured").Error)
	require.True(t, model.UpdateChannelStatus(id, "", common.ChannelStatusEnabled, "manual operation"))
	pause := perform(http.MethodPost, path+"/pause", ownerID, "")
	assert.Contains(t, pause.Body.String(), `"success":true`)
	require.NoError(t, db.First(&stored, id).Error)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, stored.Status)
}

func TestOwnedChannelLists(t *testing.T) {
	db := supplierWriteDB(t)
	grant := supplierGrantFixture()
	grant.Groups = []string{"default", "vip", "svip"}
	require.NoError(t, db.Create(&grant).Error)
	const label = "Live%_!"
	add := func(owner, kind int, name, tag, groups, address string, weight uint, priority int64, balance float64) int {
		t.Helper()
		row := model.Channel{
			OwnerUserID: owner, Name: name, Tag: &tag, Type: kind, Key: "private-material", Group: groups, BaseURL: &address,
			Models: "gpt-model", Weight: &weight, Priority: &priority, Balance: balance, ResponseTime: int(balance) * 10, TestTime: int64(balance) * 100,
		}
		require.NoError(t, db.Create(&row).Error)
		return row.Id
	}
	const host = "https://1.1.1.1"
	a := add(1720, 1, "Beta", label, "default,vip", host, 6, 0, 4)
	b := add(1720, 3, "Alpha", label, "vip,default", host, 9, 1, 2)
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", b).Update("status", common.ChannelStatusAutoDisabled).Error)
	prefix := add(1720, 1, "Prefix", label, "svip", host, 5, 0, 3)
	hiddenGroup := add(1720, 1, "Hidden group", label, "vip,private", host, 100, 100, 6)
	hiddenHost := add(1720, 1, "Hidden host", label, "vip", "https://8.8.8.8", 99, 99, 7)
	add(1720, 1, "Case", "live%_!", "vip", host, 3, 0, 8)
	add(1720, 1, "Wildcard", "LiveAb!", "vip", host, 2, 0, 9)
	add(1720, 1, "Private URL", "other", "vip", host+"?key=hidden-value", 2, 0, 10)
	add(1721, 1, "Other", label, "vip", host, 30, 1, 1)
	add(0, 1, "Platform", label, "vip", host, 40, 1, 1)

	type result struct {
		Success bool
		Data    struct {
			Items []struct {
				Id, Weight, Priority int
				Group                string
				Balance              float64
				ResponseTime         int   `json:"response_time"`
				TestTime             int64 `json:"test_time"`
			}
			Total      int
			TypeCounts map[int]int `json:"type_counts"`
		}
	}
	const exact = "tag=Live%25_%21&group=vip"
	for _, route := range []struct {
		name    string
		handler gin.HandlerFunc
	}{{"owned", GetOwnedChannels}, {"supplier", SupplierChannels}} {
		t.Run(route.name, func(t *testing.T) {
			request := func(params string, success bool) result {
				t.Helper()
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Set("id", 1720)
				c.Set("role", common.RoleChannelAdminUser)
				c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?"+params, nil)
				route.handler(c)
				var reply result
				require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &reply))
				require.Equal(t, success, reply.Success, params)
				assert.NotContains(t, rec.Body.String(), "hidden-value")
				assert.NotContains(t, rec.Body.String(), "private-material")
				return reply
			}
			got := request(exact, true).Data
			require.Len(t, got.Items, 2)
			assert.Equal(t, 2, got.Total)
			assert.Equal(t, b, got.Items[0].Id)
			assert.Equal(t, a, got.Items[1].Id)
			assert.Equal(t, float64(4), got.Items[1].Balance)
			assert.Equal(t, 40, got.Items[1].ResponseTime)
			assert.EqualValues(t, 400, got.Items[1].TestTime)
			filtered := request(exact+"&model=gpt&type=1", true).Data
			require.Len(t, filtered.Items, 1)
			assert.Equal(t, a, filtered.Items[0].Id)
			assert.Equal(t, 1, filtered.Total)
			assert.Equal(t, map[int]int{1: 1, 3: 1}, filtered.TypeCounts)
			assert.Equal(t, map[int]int{3: 1}, request(exact+"&status=disabled", true).Data.TypeCounts)
			assert.Empty(t, request("group=private", true).Data.Items)
			assert.Empty(t, request("group=%25", true).Data.Items)
			assert.Empty(t, request("tag=Live", true).Data.Items)
			byBalance := request("tag=Live%25_%21&sort_by=balance&sort_order=asc&size=1&p=2", true).Data
			require.Len(t, byBalance.Items, 1)
			assert.Equal(t, 5, byBalance.Total)
			assert.Equal(t, prefix, byBalance.Items[0].Id)
			unknownSort := request("tag=Live%25_%21&sort_by=other&page_size=1", true).Data.Items
			require.Len(t, unknownSort, 1)
			assert.Equal(t, hiddenHost, unknownSort[0].Id)
			for _, item := range []struct {
				field         string
				first, second int
			}{
				{"weight", a, b}, {"priority", a, b}, {"id", a, b},
				{"name", b, a}, {"balance", b, a}, {"response_time", b, a}, {"test_time", b, a},
			} {
				ordered := exact + "&ps=1&sort_by=" + item.field
				for _, page := range []struct {
					params string
					want   int
				}{
					{"&sort_order=asc&p=1", item.first}, {"&sort_order=asc&p=2", item.second},
					{"&sort_order=desc&p=1", item.second}, {"&sort_order=desc&p=2", item.first},
				} {
					q := ordered + page.params
					got := request(q, true).Data
					require.Len(t, got.Items, 1, q)
					assert.Equal(t, 2, got.Total)
					assert.Equal(t, page.want, got.Items[0].Id, q)
				}
			}
			for _, field := range []string{"weight", "priority"} {
				rows := request("tag=Live%25_%21&sort_by="+field, true).Data.Items
				require.Len(t, rows, 5)
				assert.Equal(t, b, rows[0].Id)
				for _, row := range rows {
					if row.Id == hiddenGroup || row.Id == hiddenHost {
						assert.Empty(t, row.Group)
						assert.Zero(t, row.Weight)
						assert.Zero(t, row.Priority)
					}
				}
			}
			for _, q := range []string{
				"tag=", "tag=%20", "tag=x&tag=y", "tag=%zz", "tag=%ff", "tag[]=other",
				"group=%20", "group=vip,default", "group=vip&group=svip", "group=vip%00", "group[0]=vip",
				"type=oops", "status=bogus",
			} {
				request(q, false)
			}
			if route.name == "supplier" {
				assert.Empty(t, request("keyword=hidden-value", true).Data.Items)
				assert.Equal(t, 1, request(exact+"&keyword=1.1.1.1&status=0&type=-1", true).Data.Total)
				for _, params := range []string{"group=&status=&type=", "group=all&status=all&type=-1", "group=null&id_sort=true"} {
					assert.Equal(t, 5, request("tag=Live%25_%21&"+params, true).Data.Total, params)
				}
			} else {
				request("group=", false)
			}
			require.NoError(t, db.Model(&grant).Update("enabled", false).Error)
			assert.Empty(t, request(exact, true).Data.Items)
			for _, field := range []string{"weight", "priority"} {
				revoked := request("tag=Live%25_%21&sort_by="+field, true).Data.Items
				require.Len(t, revoked, 5)
				assert.Equal(t, hiddenHost, revoked[0].Id)
				assert.Equal(t, hiddenGroup, revoked[1].Id)
			}
			require.NoError(t, db.Model(&grant).Update("enabled", true).Error)
		})
	}
}
