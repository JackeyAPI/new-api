package router

import (
	"net/http"
	"path"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
)

type permissionRoute struct {
	method     string
	path       string
	permission authz.Permission
	handler    gin.HandlerFunc
}

// handlePermissionRoute registers a Casbin-guarded route and declares the same
// permission as the access token scope that route requires.
func handlePermissionRoute(group *gin.RouterGroup, method, relativePath string, permission authz.Permission, handlers ...gin.HandlerFunc) {
	middleware.DeclareAccessTokenPermissionRoute(method, joinPaths(group.BasePath(), relativePath), permission)
	group.Handle(method, relativePath, append([]gin.HandlerFunc{middleware.RequirePermission(permission)}, handlers...)...)
}

// joinPaths matches gin's route path joining, which keeps a trailing slash
// from the relative path, so declared keys equal c.FullPath().
func joinPaths(absolutePath, relativePath string) string {
	if relativePath == "" {
		return absolutePath
	}
	finalPath := path.Join(absolutePath, relativePath)
	if relativePath[len(relativePath)-1] == '/' && finalPath[len(finalPath)-1] != '/' {
		return finalPath + "/"
	}
	return finalPath
}

func registerChannelRoutes(apiRouter *gin.RouterGroup) {
	// Register separately so the admin and root guards do not run (and audit)
	// the same request twice. No delegated channel permission grants this API.
	apiRouter.GET("/channel/owners", middleware.RootAuth(), middleware.DisableCache(), controller.GetRootChannelOwners)
	grants := apiRouter.Group("/channel/supplier-grants", middleware.RootAuth(), middleware.DisableCache())
	grants.GET("/:id", controller.GetSupplierGrant)
	grants.PUT("/:id", middleware.CriticalRateLimit(), controller.PutSupplierGrant)

	weights := apiRouter.Group("/channel/weights", middleware.RootAuth(), middleware.DisableCache())
	apiRouter.POST("/channel/sku-5648/automation-clear/:id", middleware.RootAuth(), middleware.DisableCache(), controller.ClearChannelAutomation)
	weights.GET("", controller.GetChannelWeights)
	weights.POST("/preview", controller.ChangeChannelWeights(true))
	weights.POST("/apply", controller.ChangeChannelWeights(false))

	channelRoute := apiRouter.Group("/channel")
	channelRoute.Use(middleware.AdminAuth())

	channelRoute.POST("/:id/key",
		middleware.RootAuth(),
		middleware.CriticalRateLimit(),
		middleware.DisableCache(),
		middleware.SecureVerificationRequired(),
		controller.GetChannelKey,
	)

	handlePermissionRoute(channelRoute, http.MethodGet, "/:id/statement", authz.ChannelRead,
		middleware.OwnedChannelStatementRateLimit(), middleware.DisableCache(), controller.GetPlatformChannelStatement)

	for _, route := range channelPermissionRoutes {
		handlePermissionRoute(channelRoute, route.method, route.path, route.permission, route.handler)
	}
}

func registerOwnedChannelRoutes(apiRouter *gin.RouterGroup) {
	ownedChannels := apiRouter.Group("/owned-channel", middleware.UserAuth(), middleware.DisableCache())
	ownedChannels.Use(func(c *gin.Context) {
		if c.GetInt("role") != common.RoleChannelAdminUser {
			common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
			c.Abort()
			return
		}
		c.Next()
	})
	ownedChannels.Use(middleware.OwnedChannelWriteBodyLimit())
	ownedChannels.POST("/status/batch", controller.SupplierChannelStatus)
	ownedChannels.POST("/batch", controller.SupplierDeleteChannel)
	ownedChannels.POST("/batch/tag", controller.SupplierBatchSetChannelTag)
	ownedChannels.GET("/tag/members", controller.OwnedTagMembers)
	ownedChannels.POST("/tag/enabled", controller.OwnedEnableTagChannels)
	ownedChannels.POST("/tag/disabled", controller.OwnedDisableTagChannels)
	ownedChannels.POST("/copy/:id", controller.SupplierCopyChannel)
	ownedChannels.POST("/test", controller.SupplierTestAllChannels)
	ownedChannels.GET("/test/task/:task_id", controller.SupplierGetChannelTestTask)
	ownedChannels.POST("/update_balance", controller.SupplierUpdateAllChannelsBalance)
	ownedChannels.GET("/update_balance/task/:task_id", controller.SupplierGetChannelBalanceTask)
	ownedChannels.POST("/update_balance/:id", controller.SupplierUpdateChannelBalance)
	ownedChannels.GET("/log", middleware.OwnedChannelConsumptionRateLimit(), controller.SupplierLogs)
	ownedChannels.GET("/log/stat", middleware.OwnedChannelConsumptionRateLimit(), controller.SupplierLogsStat)
	ownedChannels.GET("/log/export", middleware.OwnedChannelConsumptionRateLimit(), controller.ExportSupplierLogs)
	ownedChannels.GET("/grant", controller.GetMySupplierGrant)
	ownedChannels.POST("/:id/route-preview", controller.PreviewSupplierRoute)
	ownedChannels.POST("/:id/route", controller.SetSupplierRoute)
	ownedChannels.GET("/", controller.GetOwnedChannels)
	ownedChannels.GET("/default_base_urls", controller.GetOwnedChannelDefaultBaseURLs)
	ownedChannels.POST("/", controller.CreateOwnedChannel)
	ownedChannels.POST("/fetch_models", controller.FetchOwnedChannelModels)
	ownedChannels.DELETE("/:id", controller.SupplierDeleteChannel)
	ownedChannels.PATCH("/:id", controller.UpdateOwnedChannel)
	ownedChannels.POST("/:id/status", controller.SetOwnedChannelStatus)
	ownedChannels.GET("/:id/statement", middleware.OwnedChannelStatementRateLimit(), controller.GetOwnedChannelStatement)
	ownedChannels.GET("/:id/consumption", middleware.OwnedChannelConsumptionRateLimit(), controller.GetOwnedChannelConsumption)
	ownedChannels.POST("/:id/test", controller.TestOwnedChannelConnectivity)
	ownedChannels.GET("/:id/keys", controller.GetOwnedChannelKeys)
	ownedChannels.PATCH("/:id/keys", controller.UpdateOwnedChannelKeys)
	ownedChannels.POST("/:id/pause", controller.PauseOwnedChannel)
}

var channelPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/sku-5648/automation/counts", permission: authz.ChannelRead, handler: controller.GetChannelAutomationCounts},
	{method: http.MethodGet, path: "/sku-5648/automation", permission: authz.ChannelRead, handler: controller.GetChannelAutomation},
	{method: http.MethodPost, path: "/sku-5648/automation/:id", permission: authz.ChannelWrite, handler: controller.ApplyChannelAutomation},
	{method: http.MethodGet, path: "/priority/order", permission: authz.ChannelRead, handler: controller.GetChannelPriorityOrder},
	{method: http.MethodPost, path: "/priority/reorder", permission: authz.ChannelWrite, handler: controller.ReorderChannelPriority},
	{method: http.MethodGet, path: "/", permission: authz.ChannelRead, handler: controller.GetAllChannels},
	{method: http.MethodGet, path: "/search", permission: authz.ChannelRead, handler: controller.SearchChannels},
	{method: http.MethodPost, path: "/search", permission: authz.ChannelRead, handler: controller.SearchChannels},
	{method: http.MethodGet, path: "/models", permission: authz.ChannelRead, handler: controller.ChannelListModels},
	{method: http.MethodGet, path: "/default_base_urls", permission: authz.ChannelRead, handler: controller.GetChannelDefaultBaseURLs},
	{method: http.MethodGet, path: "/models_enabled", permission: authz.ChannelRead, handler: controller.EnabledListModels},
	{method: http.MethodGet, path: "/ops", permission: authz.ChannelRead, handler: controller.GetChannelOps},
	{method: http.MethodGet, path: "/sku-5648/routing-adjustment", permission: authz.ChannelWrite, handler: controller.GetSKURoutingAdjustment},
	{method: http.MethodPost, path: "/sku-5648/routing-adjustment/:id", permission: authz.ChannelWrite, handler: controller.AdjustSKURoutingChannel},
	{method: http.MethodGet, path: "/sku-5648/recovery", permission: authz.ChannelWrite, handler: controller.GetSKUChannelRecovery},
	{method: http.MethodPost, path: "/sku-5648/recovery/:id", permission: authz.ChannelWrite, handler: controller.ApplySKUChannelRecovery},
	{method: http.MethodGet, path: "/:id", permission: authz.ChannelRead, handler: controller.GetChannel},
	{method: http.MethodGet, path: "/test", permission: authz.ChannelOperate, handler: controller.TestAllChannels},
	{method: http.MethodGet, path: "/test/:id", permission: authz.ChannelOperate, handler: controller.TestChannel},
	{method: http.MethodGet, path: "/update_balance", permission: authz.ChannelOperate, handler: controller.UpdateAllChannelsBalance},
	{method: http.MethodGet, path: "/update_balance/:id", permission: authz.ChannelOperate, handler: controller.UpdateChannelBalance},
	{method: http.MethodGet, path: "/update_balance/task/:task_id", permission: authz.ChannelOperate, handler: controller.GetChannelBalanceTask},
	{method: http.MethodPost, path: "/", permission: authz.ChannelSensitiveWrite, handler: controller.AddChannel},
	{method: http.MethodPut, path: "/", permission: authz.ChannelWrite, handler: controller.UpdateChannel},
	{method: http.MethodPost, path: "/status/batch", permission: authz.ChannelOperate, handler: controller.BatchUpdateChannelStatus},
	{method: http.MethodPost, path: "/:id/status", permission: authz.ChannelOperate, handler: controller.UpdateChannelStatus},
	{method: http.MethodDelete, path: "/disabled", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteDisabledChannel},
	{method: http.MethodPost, path: "/tag/disabled", permission: authz.ChannelOperate, handler: controller.DisableTagChannels},
	{method: http.MethodPost, path: "/tag/enabled", permission: authz.ChannelOperate, handler: controller.EnableTagChannels},
	{method: http.MethodPut, path: "/tag", permission: authz.ChannelWrite, handler: controller.EditTagChannels},
	{method: http.MethodDelete, path: "/:id", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteChannel},
	{method: http.MethodPost, path: "/batch", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteChannelBatch},
	{method: http.MethodPost, path: "/fix", permission: authz.ChannelOperate, handler: controller.FixChannelsAbilities},
	{method: http.MethodGet, path: "/fetch_models/:id", permission: authz.ChannelOperate, handler: controller.FetchUpstreamModels},
	{method: http.MethodGet, path: "/:id/vllm/status", permission: authz.ChannelRead, handler: controller.GetVLLMChannelStatus},
	{method: http.MethodGet, path: "/:id/sglang/status", permission: authz.ChannelRead, handler: controller.GetSGLangChannelStatus},
	{method: http.MethodPost, path: "/fetch_models", permission: authz.ChannelSensitiveWrite, handler: controller.FetchModels},
	{method: http.MethodPost, path: "/:id/codex/refresh", permission: authz.ChannelSensitiveWrite, handler: controller.RefreshCodexChannelCredential},
	{method: http.MethodPost, path: "/:id/plugin_login", permission: authz.ChannelSensitiveWrite, handler: controller.StartPluginLogin},
	{method: http.MethodPost, path: "/:id/plugin_login/continue", permission: authz.ChannelSensitiveWrite, handler: controller.ContinuePluginLogin},
	{method: http.MethodPost, path: "/plugin_login/callback", permission: authz.ChannelSensitiveWrite, handler: controller.CompletePluginLoginCallback},
	{method: http.MethodGet, path: "/:id/plugin_credentials", permission: authz.ChannelRead, handler: controller.GetPluginCredentials},
	{method: http.MethodGet, path: "/:id/codex/usage", permission: authz.ChannelRead, handler: controller.GetCodexChannelUsage},
	{method: http.MethodGet, path: "/:id/codex/usage/reset-credits", permission: authz.ChannelRead, handler: controller.GetCodexChannelRateLimitResetCredits},
	{method: http.MethodPost, path: "/:id/codex/usage/reset", permission: authz.ChannelOperate, handler: controller.ResetCodexChannelUsage},
	{method: http.MethodPost, path: "/ollama/pull", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaPullModel},
	{method: http.MethodPost, path: "/ollama/pull/stream", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaPullModelStream},
	{method: http.MethodDelete, path: "/ollama/delete", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaDeleteModel},
	{method: http.MethodGet, path: "/ollama/version/:id", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaVersion},
	{method: http.MethodPost, path: "/batch/tag", permission: authz.ChannelWrite, handler: controller.BatchSetChannelTag},
	{method: http.MethodGet, path: "/tag/models", permission: authz.ChannelRead, handler: controller.GetTagModels},
	{method: http.MethodPost, path: "/copy/:id", permission: authz.ChannelSensitiveWrite, handler: controller.CopyChannel},
	{method: http.MethodPost, path: "/multi_key/manage", permission: authz.ChannelOperate, handler: controller.ManageMultiKeys},
	{method: http.MethodPost, path: "/upstream_updates/apply", permission: authz.ChannelWrite, handler: controller.ApplyChannelUpstreamModelUpdates},
	{method: http.MethodPost, path: "/upstream_updates/apply_all", permission: authz.ChannelWrite, handler: controller.ApplyAllChannelUpstreamModelUpdates},
	{method: http.MethodPost, path: "/upstream_updates/detect", permission: authz.ChannelOperate, handler: controller.DetectChannelUpstreamModelUpdates},
	{method: http.MethodPost, path: "/upstream_updates/detect_all", permission: authz.ChannelOperate, handler: controller.DetectAllChannelUpstreamModelUpdates},
}
