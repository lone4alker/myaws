// Command s3d serves the S3 API: go run ./cmd/s3d -addr 127.0.0.1:9001
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"

	"myaws/internal/s3"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9001", "listen address")
	dir := flag.String("data", "data/s3", "data directory")
	scrub := flag.Bool("scrub", false, "check each blob once, print a report, and stop; exit 1 if a blob is damaged or missing")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *scrub {
		bad, err := s3.Scrub(context.Background(), *dir, os.Stdout, log)
		if err != nil {
			log.Error("s3d: scrub", "err", err)
		}
		if err != nil || bad {
			os.Exit(1)
		}
		return
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		log.Error("s3d: making the data directory", "err", err)
		os.Exit(1)
	}
	srv := &http.Server{
		Addr:              *addr,
		Handler:           s3.New(*dir, log),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Error("s3d stopped", "err", srv.ListenAndServe())
	os.Exit(1)
}
