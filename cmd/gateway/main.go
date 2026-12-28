// Command gateway is the entry point to myaws. It listens on the port of each
// service below. For each request it starts cmd/<name>d, forwards the request,
// and stops the service after the response: go run ./cmd/gateway
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"myaws/internal/gateway"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gateway:", err)
		os.Exit(1)
	}
}

func run() error {
	// Keep these on loopback, because the gateway has no auth.
	services := map[string]string{
		"s3": "127.0.0.1:9001",
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	log.Info("gateway starting")
	dir, err := os.MkdirTemp("", "myaws-")
	if err != nil {
		return fmt.Errorf("making the build directory: %w", err)
	}
	defer os.RemoveAll(dir)

	serveErr := make(chan error, len(services))
	var servers []*http.Server
	for name, addr := range services {
		if err := gateway.Build(ctx, dir, name); err != nil {
			return err
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listening on %s for %s: %w", addr, name, err)
		}
		srv := &http.Server{Handler: gateway.New(name, gateway.Exec(dir), log), ReadHeaderTimeout: 10 * time.Second}
		servers = append(servers, srv)
		go func() { serveErr <- srv.Serve(ln) }()
		log.Info("gateway listening", "service", name, "addr", ln.Addr())
	}

	select {
	case err = <-serveErr:
	case <-ctx.Done():
	}
	stop() // a second Ctrl+C now quits at once
	log.Info("gateway stopping")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, srv := range servers {
		err = errors.Join(err, srv.Shutdown(shutdownCtx))
	}
	return err
}
