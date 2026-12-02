package main

import (
	"context"
	"flag"
	"log"
	"os"

	"momo/internal/launcher"
)

func main() {
	cfgPath := flag.String("config", "config.yaml", "path to config.yaml")
	flag.Parse()

	if err := launcher.Run(context.Background(), *cfgPath); err != nil {
		log.Printf("momo exited with error: %v", err)
		os.Exit(1)
	}
}
