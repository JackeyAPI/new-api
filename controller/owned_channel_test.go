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
