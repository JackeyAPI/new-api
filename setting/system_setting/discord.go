package system_setting

import "github.com/QuantumNous/new-api/setting/config"

type DiscordSettings struct {
	Enabled      bool   `json:"enabled"`
	ClientId     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

// 默认配置
var defaultDiscordSettings = DiscordSettings{}

var loadDefaultDiscordSettings = config.RegisterSnapshot("discord", &defaultDiscordSettings, nil)

func GetDiscordSettings() *DiscordSettings {
	return loadDefaultDiscordSettings()
}
