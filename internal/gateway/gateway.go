// Package gateway forwards each request to a service by its first path
// segment: with route s3, "/s3/b/k" goes to that service as "/b/k".
package gateway

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Gateway is the http.Handler in front of all services.
type Gateway struct {
	proxies map[string]http.Handler // read-only after New
}

// New returns a Gateway that sends each route name to its host:port.
func New(routes map[string]string, log *slog.Logger) (*Gateway, error) {
	g := &Gateway{proxies: make(map[string]http.Handler, len(routes))}
	for name, addr := range routes {
		// ServeHTTP compares the escaped path, so a name with special characters never matches.
		if name == "" || url.PathEscape(name) != name {
			return nil, fmt.Errorf("route name %q: use one path segment with no special characters", name)
		}
		if _, _, err := net.SplitHostPort(addr); err != nil {
			return nil, fmt.Errorf("route %s: %w", name, err)
		}
		g.proxies[name] = newProxy(name, addr, log)
	}
	return g, nil
}

// ServeHTTP uses the escaped path, so "/s3%2Fx" does not match route s3.
// It does not use http.ServeMux, which redirects paths such as "/s3/a//b".
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, _, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	p, ok := g.proxies[name]
	if !ok {
		http.Error(w, "no service has this path", http.StatusNotFound)
		return
	}
	p.ServeHTTP(w, r)
}
