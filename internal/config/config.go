package config

import (
	"fmt"
	"log"
	"os"
	"sync"

	"github.com/caarlos0/env/v11"
	"github.com/joho/godotenv"
)

type Config struct {
	MQTT MQTTConfig
}

type MQTTConfig struct {
	Endpoint string `env:"MQTT_ENDPOINT,notEmpty"`
	ClientID string `env:"MQTT_CLIENT_ID,notEmpty"`
	Topic    string `env:"MQTT_TOPIC,notEmpty"`
}

var (
	cfg  Config
	once sync.Once
)

func GetConfig() *Config {
	// 一度だけ実行されることを保証
	once.Do(func() {
		if os.Getenv("GO_ENV") != "prod" && os.Getenv("GO_ENV") != "dev" {
			// envファイルの読み込み
			envPath := fmt.Sprintf("./env/%s.env", os.Getenv("GO_ENV"))
			err := godotenv.Load(envPath)
			if err != nil {
				log.Fatalf("Error loading .env file: %s (path: %s)", err, envPath)
			}
		}

		if err := env.Parse(&cfg); err != nil {
			panic(err)
		}
	})
	return &cfg
}
