package controller

import (
	"crypto/hmac"
	"fmt"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// An owner id is not proof of origin: a platform operator can replace a key
// or inject credentials into overrides. Bind each supplier write to both
// its exact value and the owner. Unknown history fails closed.
const (
	supplierProxyProof  = "supplier_proxy_proof"
	supplierKeyProof    = "supplier_key_proof"
	supplierHeaderProof = "supplier_header_proof"
	supplierParamProof  = "supplier_param_proof"
	supplierOrgProof    = "supplier_org_proof"
)

func supplierProof(ch *model.Channel, field, value string) string {
	return common.HmacSha256(fmt.Sprintf("owned/v1/%d/%s/%s", ch.OwnerUserID, field, value), common.CryptoSecret)
}

func supplierProvided(ch *model.Channel, field string, value *string) bool {
	if ch.OwnerUserID <= 0 || value == nil || *value == "" || common.CryptoSecret == "" {
		return false
	}
	digest, _ := ch.GetOtherInfo()[field].(string)
	return digest != "" && hmac.Equal([]byte(digest), []byte(supplierProof(ch, field, *value)))
}

func markSupplierValue(ch *model.Channel, field string, value *string) {
	info := ch.GetOtherInfo()
	if info == nil {
		info = make(map[string]any)
	}
	if value == nil || *value == "" {
		delete(info, field)
	} else {
		info[field] = supplierProof(ch, field, *value)
	}
	ch.SetOtherInfo(info)
}

func copySupplierProofs(src, dst *model.Channel) {
	if src.OwnerUserID != dst.OwnerUserID || src.OwnerUserID <= 0 {
		return
	}
	if dst.Key == src.Key && supplierProvided(src, supplierKeyProof, &src.Key) {
		markSupplierValue(dst, supplierKeyProof, &dst.Key)
	}
	if supplierProvided(src, supplierHeaderProof, src.HeaderOverride) {
		dst.HeaderOverride = src.HeaderOverride
		markSupplierValue(dst, supplierHeaderProof, dst.HeaderOverride)
	}
	if supplierProvided(src, supplierParamProof, src.ParamOverride) {
		dst.ParamOverride = src.ParamOverride
		markSupplierValue(dst, supplierParamProof, dst.ParamOverride)
	}
	if supplierProvided(src, supplierOrgProof, src.OpenAIOrganization) {
		dst.OpenAIOrganization = src.OpenAIOrganization
		markSupplierValue(dst, supplierOrgProof, dst.OpenAIOrganization)
	}
}

// Never call Channel.GetSetting on these read paths: on invalid legacy JSON
// that accessor repairs the row, including when the caller holds a row lock.
func supplierProxy(ch *model.Channel) string {
	var settings struct {
		Proxy string `json:"proxy"`
	}
	if ch.Setting != nil && *ch.Setting != "" && common.UnmarshalJsonStr(*ch.Setting, &settings) == nil {
		return settings.Proxy
	}
	return ""
}

func supplierRebindOverrides(ch *model.Channel) error {
	shadow := *ch
	if supplierProvided(ch, supplierHeaderProof, ch.HeaderOverride) {
		shadow.HeaderOverride = nil
	}
	if supplierProvided(ch, supplierParamProof, ch.ParamOverride) {
		shadow.ParamOverride = nil
	}
	if supplierProvided(ch, supplierOrgProof, ch.OpenAIOrganization) {
		shadow.OpenAIOrganization = nil
	}
	if proxy := supplierProxy(ch); proxy != "" && !supplierProvided(ch, supplierProxyProof, &proxy) {
		return common.NewMessage("Remove platform overrides before changing upstream")
	}
	return checkRebindOverrides(&shadow)
}

func checkSupplierRebind(before, after *model.Channel, keys []string) error {
	// A different credential format always follows the stricter replacement rule.
	comparable := *before
	comparable.BaseURL = after.BaseURL
	if ownedCredentialBindingChanged(&comparable, after) {
		return checkOwnedRebind(before, keys)
	}
	if len(keys) == 0 && !supplierProvided(before, supplierKeyProof, &before.Key) {
		return common.NewMessage("Changing upstream requires new credentials")
	}
	return supplierRebindOverrides(before)
}
