package router

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
)

const supplierHost = common.SupplierAPIHost

// WithSupplierAPI dispatches before Gin routing. Neither an unknown route nor
// a failed supplier authorization can fall through to the dashboard or relay.
// In particular, do not derive privileges from Host or X-Forwarded-Host.
func WithSupplierAPI(main http.Handler) (http.Handler, error) {
	supplier := gin.New()
	if err := middleware.ConfigureTrustedProxies(supplier); err != nil {
		return nil, err
	}
	supplier.RedirectTrailingSlash = false
	supplier.Use(middleware.PanicRecover(), middleware.RequestId(), middleware.Version(), middleware.I18n(),
		middleware.RouteTag("supplier"), middleware.DisableCache(), middleware.BodyStorageCleanup(),
		middleware.GlobalAPIRateLimit(), gzip.Gzip(gzip.DefaultCompression))
	supplier.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "message": http.StatusText(http.StatusNotFound)})
	})
	// Some importers verify the server and identity before posting. A supplier
	// can see only explicitly granted group names. Never expose pricing.
	supplier.GET("/api/status", func(c *gin.Context) {
		common.ApiSuccess(c, gin.H{"version": common.Version, "system_name": common.SystemName})
	})
	discovery := supplier.Group("/api", middleware.SupplierAuth(model.SupplierReadScope))
	discovery.GET("/user/self", func(c *gin.Context) {
		common.ApiSuccess(c, gin.H{"id": c.GetInt("id"), "username": c.GetString("username"), "role": c.GetInt("role"), "status": common.UserStatusEnabled})
	})
	discovery.GET("/user/groups", controller.SupplierGroups)
	for _, path := range []string{"/group", "/group/"} {
		discovery.GET(path, controller.SupplierGroups)
	}
	logs := discovery.Group("/log", middleware.OwnedChannelConsumptionRateLimit())
	for _, suffix := range []string{"", "/", "/search", "/self", "/self/search"} {
		logs.GET(suffix, controller.SupplierLogs)
	}
	for _, scope := range []string{"", "/self"} {
		logs.GET(scope+"/stat", controller.SupplierLogsStat)
		logs.GET(scope+"/export", controller.ExportSupplierLogs)
	}
	read := discovery.Group("/channel")
	write := supplier.Group("/api/channel", middleware.SupplierAuth(model.SupplierWriteScope), middleware.OwnedChannelWriteBodyLimit())
	// Do not redirect POST/PUT or risk losing Authorization on a redirect.
	for _, suffix := range []string{"", "/"} {
		read.GET(suffix, controller.SupplierChannels)
		write.POST(suffix, controller.SupplierAddChannel)
		write.PUT(suffix, controller.SupplierUpdateChannel)
	}
	read.GET("/search", controller.SupplierChannels)
	read.GET("/default_base_urls", controller.GetOwnedChannelDefaultBaseURLs)
	read.GET("/models", controller.ChannelListModels)
	read.GET("/models_enabled", controller.SupplierModels)
	read.GET("/tag/models", controller.SupplierTagModels)
	read.GET("/:id", controller.SupplierChannel)
	read.GET("/test/task/:task_id", controller.SupplierGetChannelTestTask)
	read.GET("/update_balance/task/:task_id", controller.SupplierGetChannelBalanceTask)
	write.GET("/test", controller.SupplierTestAllChannels)
	write.GET("/test/:id", controller.SupplierTestChannel)
	write.GET("/update_balance", controller.SupplierUpdateAllChannelsBalance)
	write.GET("/update_balance/:id", controller.SupplierUpdateChannelBalance)
	write.POST("/copy/:id", controller.SupplierCopyChannel)
	write.PUT("/tag", controller.SupplierEditTagChannels)
	write.POST("/tag/enabled", controller.SupplierEnableTagChannels)
	write.POST("/tag/disabled", controller.SupplierDisableTagChannels)
	write.POST("/batch/tag", controller.SupplierBatchSetChannelTag)
	write.POST("/multi_key/manage", controller.SupplierMultiKey)
	write.POST("/:id/route", controller.SetSupplierRoute)
	write.POST("/:id/status", controller.SupplierChannelStatus)
	write.POST("/status/batch", controller.SupplierChannelStatus)
	write.DELETE("/:id", controller.SupplierDeleteChannel)
	write.POST("/batch", controller.SupplierDeleteChannel)
	write.GET("/fetch_models/:id", controller.SupplierFetchModels)
	write.POST("/fetch_models", controller.SupplierFetchModels)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := strings.Cut(r.Host, ":")
		if strings.EqualFold(strings.TrimRight(host, "."), supplierHost) {
			supplier.ServeHTTP(w, r)
			return
		}
		main.ServeHTTP(w, r)
	}), nil
}
