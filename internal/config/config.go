package config

import (
	"log/slog"
	"sync"

	"github.com/caarlos0/env/v11"
)

type Config struct {
	LogLevel slog.Level `env:"LOG_LEVEL" envDefault:"info"`
	MQTT     MQTTConfig
}

type MQTTConfig struct {
	ServerURL string `env:"MQTT_SERVER_URL,notEmpty"`
	ClientID  string `env:"MQTT_CLIENT_ID,notEmpty"`
	Topic     string `env:"MQTT_TOPIC,notEmpty"`
}

var (
	cfg  Config
	once sync.Once
)

func GetConfig() *Config {
	// 一度だけ実行されることを保証
	once.Do(func() {
		if err := env.Parse(&cfg); err != nil {
			panic(err)
		}
	})
	return &cfg
}
