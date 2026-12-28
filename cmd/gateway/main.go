// Command gateway is the entry point to myaws. Give it one -route for each
// running service: go run ./cmd/gateway -route s3=127.0.0.1:9001

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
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
	addr := flag.String("addr", "127.0.0.1:8080", "listen address; keep it on loopback, because the gateway has no auth")
	routes := map[string]string{}
	flag.Func("route", "a service as `name=host:port`; give one for each service", func(s string) error {
		name, target, ok := strings.Cut(s, "=")
		if !ok {
			return errors.New("want name=host:port")
		}
		if _, dup := routes[name]; dup {
			return fmt.Errorf("route %q is given twice", name)
		}
		routes[name] = target
		return nil
	})
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	g, err := gateway.New(routes, log)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", *addr, err)
	}
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	log.Info("gateway listening", "addr", ln.Addr(), "routes", routes)

	select {
	case err = <-serveErr:
	case <-ctx.Done():
	}
	stop() // a second Ctrl+C now quits at once
	log.Info("gateway stopping")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return errors.Join(err, srv.Shutdown(shutdownCtx))
}
