package main

import (
	"context"
	"log"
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
		log.Fatal(err)
	}
}
