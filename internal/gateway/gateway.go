// Package gateway forwards each request to a service that it starts for that request and stops after it.
package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// StartFunc starts the named service and returns its address and a func that stops it.
type StartFunc func(ctx context.Context, name string) (addr string, stop func(), err error)

// New returns the http.Handler in front of the named service.
func New(name string, start StartFunc, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopback(r.Host) {
			http.Error(w, "the gateway answers only to localhost", http.StatusForbidden)
			return
		}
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

// loopback tells if host names this machine; with DNS rebinding, a web page reaches 127.0.0.1 under its own name.
func loopback(host string) bool {
	name := (&url.URL{Host: host}).Hostname()
	ip, err := netip.ParseAddr(name)
	return strings.EqualFold(name, "localhost") || err == nil && ip.IsLoopback()
}
