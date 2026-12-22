package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/YukiAminaka/mobility-digital-twin/internal/config"
	"github.com/YukiAminaka/mobility-digital-twin/internal/server"
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conf := config.GetConfig()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: conf.LogLevel,
	}))
	slog.SetDefault(logger)

	if err := server.Run(ctx, conf); err != nil {
		// log.Fatal は slog.SetDefault 後は INFO として出るので、LOG_LEVEL が warn 以上だと終了原因が残らない
		slog.Error("server exited", "error", err)
		os.Exit(1)
	}
}
