package controller

import (
	"errors"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// Browser proofs remain operation-bound. Only the scoped PAT authenticated by
// RootAuth may take the token path; the transaction must recheck the live grant.
func rootChannelMutationIdentity(c *gin.Context, operation string, payload any) (model.AuthSessionIdentity, bool) {
	if c.GetBool("use_access_token") {
		identity, ok := middleware.GetStepUpIdentity(c)
		tokenID, bound := model.ParseAccessTokenSessionID(identity.SessionID)
		if !ok || !bound || identity.UserID != c.GetInt("id") || tokenID != c.GetInt("access_token_id") ||
			c.GetInt("role") != common.RoleRootUser || c.GetBool("access_token_legacy") ||
			!service.AccessTokenScopeGranted(c.GetStringSlice("access_token_scopes"), "channel:sensitive_write") {
			writeChannelWeightError(c, model.ErrChannelWeightForbidden)
			return model.AuthSessionIdentity{}, false
		}
		return identity, true
	}
	auth := requireAdminUserProof(c, operation, payload)
	if auth == nil {
		return model.AuthSessionIdentity{}, false
	}
	return auth.AuthSessionIdentity, true
}

func GetChannelWeights(c *gin.Context) {
	snapshot, err := model.GetChannelWeights(c)
	if err != nil {
		writeChannelWeightError(c, err)
		return
	}
	common.ApiSuccess(c, snapshot)
}

// ChangeChannelWeights binds preview mode to the route, never to user input.
func ChangeChannelWeights(preview bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetBool("access_token_legacy") {
			writeChannelWeightError(c, model.ErrChannelWeightForbidden)
			return
		}
		var request model.ChannelWeightRequest
		if c.ContentType() != gin.MIMEJSON ||
			common.DecodeJsonBody(http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20), &request) != nil {
			writeChannelWeightError(c, model.ErrChannelWeightInvalid)
			return
		}
		result, err := model.ChangeChannelWeights(c, request, preview)
		if err != nil {
			writeChannelWeightError(c, err)
			return
		}
		// Previews are read-only. Applied changes have a transactional audit
		// record; do not also emit the generic admin operation.
		common.SetContextKey(c, constant.ContextKeyAuditLogged, true)
		if !preview && len(result.Changes) > 0 {
			model.InitChannelCache()
		}
		common.ApiSuccess(c, result)
	}
}

func writeChannelWeightError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, model.ErrChannelWeightForbidden):
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
	case errors.Is(err, model.ErrChannelWeightConflict):
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Channel weights changed. Refresh and try again."))
	case errors.Is(err, model.ErrChannelWeightRange):
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Channel weight is outside the allowed range."))
	case errors.Is(err, model.ErrChannelWeightInvalid):
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
	case c.Request.Method == http.MethodGet:
		common.ApiErrorStatus(c, http.StatusInternalServerError, common.NewMessage("Failed to load channel"))
	default:
		common.ApiErrorStatus(c, http.StatusInternalServerError, common.NewMessage("Failed to update channel"))
	}
}
