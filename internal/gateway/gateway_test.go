package gateway

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// echo writes back what it received.
func echo(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintf(w, "%s %s?%s\n", r.Method, r.URL.EscapedPath(), r.URL.RawQuery)
	_, _ = io.Copy(w, r.Body)
}

// closedAddr returns a loopback address where nothing listens.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func do(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

func TestRoute(t *testing.T) {
	svc := httptest.NewServer(http.HandlerFunc(echo))
	t.Cleanup(svc.Close)
	g, err := New(map[string]string{
		"s3":   svc.Listener.Addr().String(),
		"down": closedAddr(t),
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	gw := httptest.NewServer(g)
	t.Cleanup(gw.Close)

	tests := []struct {
		name, method, path, body string
		wantStatus               int
		wantBody                 string
	}{
		{"removes the service segment", "GET", "/s3/b/k?x=1", "", 200, "GET /b/k?x=1\n"},
		{"service root", "GET", "/s3", "", 200, "GET /?\n"},
		{"keeps double slashes", "GET", "/s3/b/a//c", "", 200, "GET /b/a//c?\n"},
		{"keeps escaped slashes", "GET", "/s3/b/a%2Fc", "", 200, "GET /b/a%2Fc?\n"},
		{"forwards the body", "PUT", "/s3/b/k", "hello", 200, "PUT /b/k?\nhello"},
		{"unknown service", "GET", "/nope/x", "", 404, "no service has this path"},
		{"no service segment", "GET", "/", "", 404, "no service has this path"},
		{"escaped slash in service segment", "GET", "/s3%2Fx", "", 404, "no service has this path"},
		{"escaped service name", "GET", "/%73%33/x", "", 404, "no service has this path"},
		{"service not running", "GET", "/down/x", "", 502, "service down did not answer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := do(t, tt.method, gw.URL+tt.path, tt.body)
			if status != tt.wantStatus || !strings.Contains(body, tt.wantBody) {
				t.Fatalf("got %d %q, want %d with %q", status, body, tt.wantStatus, tt.wantBody)
			}
		})
	}
}

func TestNewRejectsBadRoutes(t *testing.T) {
	tests := []struct {
		name   string
		routes map[string]string
	}{
		{"empty name", map[string]string{"": "127.0.0.1:9001"}},
		{"slash in name", map[string]string{"a/b": "127.0.0.1:9001"}},
		{"space in name", map[string]string{"a b": "127.0.0.1:9001"}},
		{"no port", map[string]string{"s3": "127.0.0.1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := New(tt.routes, slog.New(slog.DiscardHandler)); err == nil {
				t.Fatalf("New(%v) returned no error", tt.routes)
			}
		})
	}
}
