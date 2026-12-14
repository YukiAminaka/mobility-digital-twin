package main

import (
	"context"
	"log"

	"github.com/YukiAminaka/mobility-digital-twin/internal/config"
	"github.com/YukiAminaka/mobility-digital-twin/internal/server"
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conf := config.GetConfig()
	if err := server.Run(ctx, conf); err != nil {
		log.Fatal(err)
	}
}
