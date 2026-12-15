package middleware

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOwnedChannelRoleTransitionRejectsPreheatedRedisRelayToken(t *testing.T) {
	setupDashboardAuthMiddlewareTest(t)
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	_, redisClient := useRateLimitMiniRedis(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Token{}, &model.Channel{}, &model.SupplierGrant{}))
	user := createMiddlewarePATUser(t, "redis-supplier", "fixture-pat")
	original := model.Token{UserId: user.Id, Key: "redisoldtoken", UnlimitedQuota: true, ExpiredTime: -1}
	require.NoError(t, original.Insert())
	engine := gin.New()
	success := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	engine.GET("/relay", TokenAuth(), success)
	engine.GET("/readonly", TokenAuthReadOnly(), success)
	check := func(token string, status int) {
		t.Helper()
		for _, path := range []string{"/relay", "/readonly"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer sk-"+token)
			engine.ServeHTTP(rec, req)
			require.Equal(t, status, rec.Code, "%s %s", path, rec.Body.String())
			t.Logf("%s HTTP %d", path, rec.Code)
		}
	}
	check(original.Key, http.StatusNoContent)
	hashKey := "token:" + common.GenerateHMAC(original.Key)
	signedOldHash, err := redisClient.HGetAll(t.Context(), hashKey).Result()
	require.NoError(t, err)
	require.NotEmpty(t, signedOldHash["CacheMAC"])

	user.Role = common.RoleChannelAdminUser
	require.NoError(t, user.Update(false))
	check(original.Key, http.StatusUnauthorized)
	during := model.Token{UserId: user.Id, Key: "deniedduringchange", UnlimitedQuota: true, ExpiredTime: -1}
	require.Error(t, during.Insert())

	user.Role = common.RoleCommonUser
	require.NoError(t, user.Update(false))
	// Restore exactly what a delayed reader may publish to a fresh Redis hash.
	// A valid MAC and current Redis TTL cannot restore this key's authority.
	require.NoError(t, redisClient.Del(t.Context(), hashKey).Err())
	for field, value := range signedOldHash {
		require.NoError(t, redisClient.HSet(t.Context(), hashKey, field, value).Err())
	}
	check(original.Key, http.StatusUnauthorized)
	// A corrupt/stale cutoff with a matching current auth version also fails MAC.
	userHash := "user:" + strconv.Itoa(user.Id)
	require.NoError(t, redisClient.HSet(t.Context(), userHash, "RevokedRelayTokenID", 0).Err())
	check(original.Key, http.StatusUnauthorized)
	fresh := model.Token{UserId: user.Id, Key: "redisfreshkey", UnlimitedQuota: true, ExpiredTime: -1}
	require.NoError(t, fresh.Insert())
	check(fresh.Key, http.StatusNoContent)
}
