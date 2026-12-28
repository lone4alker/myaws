// Package gateway is the entry point to one service. For each request it
// starts the service, forwards the request, and stops the service after the
// response.
package gateway

import (
	"context"
	"log/slog"
	"net/http"
)

// StartFunc starts the named service and returns its address and a func that stops it.
type StartFunc func(ctx context.Context, name string) (addr string, stop func(), err error)

// New returns the http.Handler in front of the named service.
func New(name string, start StartFunc, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log := log.With("service", name, "method", r.Method, "path", r.URL.Path)
		addr, stop, err := start(r.Context(), name)
		if err != nil {
			log.Error("starting service failed", "err", err)
			http.Error(w, "service "+name+" did not start", http.StatusBadGateway)
			return
		}
		log.Info("service started", "addr", addr)
		defer func() {
			stop()
			log.Info("service stopped")
		}()
		newProxy(name, addr, log).ServeHTTP(w, r)
	})
}
