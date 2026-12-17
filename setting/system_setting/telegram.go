package system_setting

import (
	"strings"

	"github.com/QuantumNous/new-api/setting/config"
)

type TelegramSettings struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

var telegramSettings TelegramSettings

var loadTelegramSettings = config.RegisterSnapshot("telegram", &telegramSettings, nil)

func GetTelegramSettings() *TelegramSettings {
	return loadTelegramSettings()
}

func (s *TelegramSettings) IsConfigured() bool {
	return strings.TrimSpace(s.ClientID) != "" && strings.TrimSpace(s.ClientSecret) != ""
}
