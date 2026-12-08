// gofi-web is the private, loopback-only browser companion for the GoFi CLI.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/d-fi/GoFi/internal/companion"
)

func main() {
	config := flag.String("config", "", "Path to a private companion configuration file")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := companion.Run(ctx, *config); err != nil {
		log.Fatal(err)
	}
}
