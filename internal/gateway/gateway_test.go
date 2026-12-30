package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

// echoStart is a StartFunc that runs echo in place of a real service.
func echoStart(context.Context, string) (string, func(), error) {
	svc := httptest.NewServer(http.HandlerFunc(echo))
	return svc.Listener.Addr().String(), svc.Close, nil
}

func TestServeHTTP(t *testing.T) {
	failStart := func(context.Context, string) (string, func(), error) { return "", nil, errors.New("no binary") }
	downStart := func(context.Context, string) (string, func(), error) {
		addr, err := freeAddr()
		return addr, func() {}, err
	}
	tests := []struct {
		name               string
		start              StartFunc
		method, path, body string
		wantStatus         int
		wantBody           string
	}{
		{"keeps path and query", echoStart, "GET", "/b/k?x=1", "", 200, "GET /b/k?x=1\n"},
		{"root", echoStart, "GET", "/", "", 200, "GET /?\n"},
		{"keeps double slashes", echoStart, "GET", "/b/a//c", "", 200, "GET /b/a//c?\n"},
		{"keeps escaped slashes", echoStart, "GET", "/b/a%2Fc", "", 200, "GET /b/a%2Fc?\n"},
		{"forwards the body", echoStart, "PUT", "/b/k", "hello", 200, "PUT /b/k?\nhello"},
		{"service does not start", failStart, "GET", "/b/k", "", 502, "service s3 did not start"},
		{"service does not answer", downStart, "GET", "/b/k", "", 502, "service s3 did not answer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			req.Host = "localhost"
			rec := httptest.NewRecorder()
			New("s3", tt.start, slog.New(slog.DiscardHandler)).ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus || !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("got %d %q, want %d with %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
		})
	}
}

func TestHost(t *testing.T) {
	for host, want := range map[string]int{
		"localhost:9001": 200, "LocalHost": 200, "127.0.0.1:9001": 200, "[::1]:9001": 200,
		"evil.example:9001": 403, "127.0.0.1.evil.example": 403, "192.168.1.5:9001": 403, "": 403,
	} {
		req := httptest.NewRequest(http.MethodGet, "/b/k", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		New("s3", echoStart, slog.New(slog.DiscardHandler)).ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Host %q: got %d, want %d", host, rec.Code, want)
		}
	}
}
