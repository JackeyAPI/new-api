package controller

import (
	"errors"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func supplierGrantOwner(c *gin.Context) (int, bool) {
	id, err := strconv.Atoi(c.Param("id"))
	if identity, ok := middleware.GetStepUpIdentity(c); !ok || identity.UserID != c.GetInt("id") || c.GetInt("role") != common.RoleRootUser {
		writeChannelWeightError(c, model.ErrChannelWeightForbidden)
		return 0, false
	}
	var owner model.User
	if err != nil || id <= 0 || model.DB.WithContext(c.Request.Context()).Select("id", "role").Take(&owner, id).Error != nil ||
		owner.Role != common.RoleChannelAdminUser {
		common.ApiErrorT(c, "Invalid parameters")
		return 0, false
	}
	return id, true
}

func GetSupplierGrant(c *gin.Context) {
	if !model.RootChannelAccess(model.DB, c, "channel:read", false) {
		writeChannelWeightError(c, model.ErrChannelWeightForbidden)
		return
	}
	if id, ok := supplierGrantOwner(c); ok {
		readSupplierGrant(c, id)
	}
}

func GetMySupplierGrant(c *gin.Context) {
	readSupplierGrant(c, c.GetInt("id"))
}

func readSupplierGrant(c *gin.Context, owner int) {
	grant, err := model.ReadSupplierGrant(model.DB.WithContext(c.Request.Context()), owner)
	if err != nil {
		common.ApiErrorT(c, "Failed to load channel")
		return
	}
	common.ApiSuccess(c, grant)
}

func SupplierGroups(c *gin.Context) {
	grant, err := model.ReadSupplierGrant(model.DB.WithContext(c.Request.Context()), c.GetInt("id"))
	if err != nil {
		common.ApiErrorT(c, "Failed to load channel")
		return
	}
	groups := []string{}
	if grant.Enabled {
		existing := ratio_setting.GetGroupRatioCopy()
		for _, name := range grant.Groups {
			if _, ok := existing[name]; ok {
				groups = append(groups, name)
			}
		}
	}
	if c.FullPath() == "/api/user/groups" {
		names := gin.H{}
		for _, name := range groups {
			names[name] = gin.H{"desc": name}
		}
		common.ApiSuccess(c, names)
		return
	}
	common.ApiSuccess(c, groups)
}

var supplierHostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// The configured value is an authority, not a URL, wildcard or suffix. The
// existing HTTPS client separately checks all DNS answers and pins each dial.
func supplierAuthority(raw string) string {
	if strings.ContainsAny(raw, "*/%?#@\\") || len(raw) > 260 {
		return ""
	}
	authority, err := common.OwnedChannelOrigin("https://" + raw)
	if err != nil {
		return ""
	}
	host, _, err := net.SplitHostPort(authority)
	if err != nil || len(host) > 253 {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsGlobalUnicast() || ip.IsPrivate() {
			return ""
		}
		return authority
	}
	if !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") {
		return ""
	}
	for label := range strings.SplitSeq(host, ".") {
		if !supplierHostLabel.MatchString(label) {
			return ""
		}
	}
	return authority
}

func validateSupplierGrant(g model.SupplierGrant) error {
	if g.Revision < 0 || g.Groups == nil || g.Hosts == nil || len(g.Groups) > 64 || len(g.Hosts) > 128 {
		return common.NewMessage("Invalid parameters")
	}
	if !g.Enabled && len(g.Groups) == 0 && len(g.Hosts) == 0 && g.MaxWeight == 0 {
		return nil
	}
	if g.MaxWeight < 1 || g.MaxWeight > 1000 {
		return common.NewMessage("Channel weight is outside the allowed range.")
	}
	if len(g.Groups) == 0 {
		return common.NewMessage("Invalid parameters")
	}
	ratios := ratio_setting.GetGroupRatioCopy()
	for i, name := range g.Groups {
		if _, ok := ratios[name]; !ok || name == "auto" || name == "" || strings.TrimSpace(name) != name ||
			len(name) > 64 || strings.ContainsAny(name, ",\r\n") || slices.Contains(g.Groups[:i], name) {
			return common.NewMessage("Invalid parameters")
		}
	}
	seen := map[string]bool{}
	for _, host := range g.Hosts {
		authority := supplierAuthority(host)
		if authority == "" || seen[authority] {
			return common.NewMessage("Invalid base URL")
		}
		seen[authority] = true
	}
	return nil
}

func PutSupplierGrant(c *gin.Context) {
	owner, ok := supplierGrantOwner(c)
	if !ok {
		return
	}
	var grant model.SupplierGrant
	if c.ContentType() != gin.MIMEJSON || common.DecodeJsonBody(http.MaxBytesReader(c.Writer, c.Request.Body, 65536), &grant) != nil ||
		grant.OwnerUserID != owner {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := validateSupplierGrant(grant); err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	identity, ok := rootChannelMutationIdentity(c, service.VerificationScopeSupplierGrant, grant)
	if !ok {
		return
	}
	err := model.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if !model.RootChannelAccess(tx, c, "channel:sensitive_write", true) {
			return model.ErrChannelWeightForbidden
		}
		prior, err := model.SaveSupplierGrant(tx, &grant, identity)
		if err != nil {
			return err
		}
		return model.WriteChannelAudit(tx, c, model.AuditLog{
			UserId: c.GetInt("id"), Username: c.GetString("username"), ActorRole: common.RoleRootUser,
			Category: model.AuditCategoryOperation, Action: "channel.supplier_grant", Status: 200, Success: true,
			Content: "Updated supplier routing authorization",
			Other:   model.AuditOther{RootInfo: model.AuditFields{"owner_user_id": owner, "before": prior, "after": grant}},
		})
	})
	if errors.Is(err, model.ErrChannelWeightConflict) || errors.Is(err, model.ErrChannelWeightForbidden) {
		writeChannelWeightError(c, err)
		return
	}
	if err != nil {
		writeOwnedChannelMutationError(c, err)
		return
	}
	markAuditLogged(c)
	common.ApiSuccess(c, grant)
}
