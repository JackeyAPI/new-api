package system_setting

import "github.com/QuantumNous/new-api/setting/config"

type LegalSettings struct {
	UserAgreement string `json:"user_agreement"`
	PrivacyPolicy string `json:"privacy_policy"`
}

var defaultLegalSettings = LegalSettings{
	UserAgreement: "",
	PrivacyPolicy: "",
}

var loadDefaultLegalSettings = config.RegisterSnapshot("legal", &defaultLegalSettings, nil)

func GetLegalSettings() *LegalSettings {
	return loadDefaultLegalSettings()
}
