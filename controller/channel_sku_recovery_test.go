package controller

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSKU429RecoveryHonorsManualCancellation(t *testing.T) {
	rootID := setupChannelCreateTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.SystemTask{}))
	gin.SetMode(gin.TestMode)
	group := skuRecoveryGroup
	target := model.Channel{Name: "sku-recovery-test", Type: 1, Key: "fixture", Models: skuRecoveryModel,
		Group: group, Weight: common.GetPointer(uint(5)), Priority: common.GetPointer(int64(1)), Status: common.ChannelStatusEnabled}
	peer := target
	peer.Name = "sku-recovery-peer"
	require.NoError(t, target.Insert())
	require.NoError(t, peer.Insert())
	t.Cleanup(func() {
		_, err := model.BatchDeleteChannels([]int{target.Id, peer.Id})
		require.NoError(t, err)
	})
	const lease = "92c57efe01824f2eaa44f8152138249e"
	end := time.Now().Truncate(time.Second).Add(-time.Second)
	original := skuRecoveryRequest{
		Action: "isolate", Lease: lease,
		Expected: skuRecoveryExpected{Weight: common.GetPointer(5), Priority: common.GetPointer(int64(1)),
			Status: common.ChannelStatusEnabled, Groups: []string{group}, Models: []string{skuRecoveryModel}},
		Evidence: []skuRecoveryEvidence{
			{Start: end.Add(-10 * time.Minute), End: end.Add(-5 * time.Minute), Requests: 50, Limited: 12, Failed: 12},
			{Start: end.Add(-5 * time.Minute), End: end, Requests: 50, Limited: 15, Failed: 15},
		},
	}
	call := func(request any, handler gin.HandlerFunc) *httptest.ResponseRecorder {
		t.Helper()
		body, err := common.Marshal(request)
		require.NoError(t, err)
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Set("id", rootID)
		c.Set("role", common.RoleRootUser)
		c.Params = gin.Params{{Key: "id", Value: strconv.Itoa(target.Id)}}
		c.Request = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/channel/sku-5648/recovery/%d", target.Id), bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		handler(c)
		return recorder
	}
	assertChannel := func(status int, weight int, phase string) {
		t.Helper()
		stored, err := model.GetChannelById(target.Id, false)
		require.NoError(t, err)
		require.Equal(t, status, stored.Status)
		require.Equal(t, weight, stored.GetWeight())
		info := stored.GetOtherInfo()
		if phase == "" {
			require.NotContains(t, info, model.SKU429RecoveryLeaseKey)
			require.NotContains(t, info, model.SKU429RecoveryPhaseKey)
		} else {
			require.Equal(t, lease, info[model.SKU429RecoveryLeaseKey])
			require.Equal(t, phase, info[model.SKU429RecoveryPhaseKey])
		}
		var ability model.Ability
		require.NoError(t, model.DB.Where("channel_id = ? AND model = ?", target.Id, skuRecoveryModel).Take(&ability).Error)
		require.Equal(t, status == common.ChannelStatusEnabled, ability.Enabled)
		require.Equal(t, uint(weight), ability.Weight)
	}

	resp := call(original, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assertChannel(common.ChannelStatusManuallyDisabled, 5, "isolated")

	restore := original
	restore.Action, restore.Evidence = "restore", nil
	restore.Expected.Status = common.ChannelStatusManuallyDisabled
	wrong := restore
	wrong.Lease = "30535c27f47d4ec28f851b066a1149f8"
	resp = call(wrong, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusConflict, resp.Code, resp.Body.String())

	resp = call(restore, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assertChannel(common.ChannelStatusEnabled, 1, "trial")

	reisolate := original
	reisolate.Action = "reisolate"
	reisolate.Expected.Weight = common.GetPointer(1)
	reisolate.Evidence = []skuRecoveryEvidence{{
		Start: end.Add(-time.Minute), End: time.Now(), Requests: 1, Limited: 1, Failed: 1,
	}}
	resp = call(reisolate, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assertChannel(common.ChannelStatusManuallyDisabled, 1, "isolated")

	resp = call(ChannelStatusRequest{Status: common.ChannelStatusManuallyDisabled}, UpdateChannelStatus)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assertChannel(common.ChannelStatusManuallyDisabled, 1, "")

	restore.Expected.Weight = common.GetPointer(1)
	resp = call(restore, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusConflict, resp.Code, resp.Body.String())
	assertChannel(common.ChannelStatusManuallyDisabled, 1, "")

	resp = call(ChannelStatusRequest{Status: common.ChannelStatusEnabled}, UpdateChannelStatus)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	original.Expected.Weight = common.GetPointer(1)
	original.Evidence[1].InvalidKey = 1
	resp = call(original, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusConflict, resp.Code, resp.Body.String())
	assertChannel(common.ChannelStatusEnabled, 1, "")

	original.Evidence[1].InvalidKey = 0
	resp = call(original, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	resp = call(restore, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	quarantine := reisolate
	quarantine.Action = "quarantine"
	quarantine.Evidence = []skuRecoveryEvidence{{
		Start: end.Add(-time.Minute), End: time.Now(), Requests: 1, Failed: 1, DeploymentMissing: 1,
	}}
	resp = call(quarantine, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assertChannel(common.ChannelStatusManuallyDisabled, 1, "")
	resp = call(restore, ApplySKUChannelRecovery)
	require.Equal(t, http.StatusConflict, resp.Code, resp.Body.String())
}
