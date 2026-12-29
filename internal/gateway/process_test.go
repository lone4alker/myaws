package gateway

import (
	"context"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStartsServiceOnDemand(t *testing.T) {
	dir := t.TempDir()
	if err := Build(t.Context(), dir, "s3"); err != nil {
		t.Fatal(err)
	}
	var addr string // where Exec started the service of the last request
	start := func(ctx context.Context, name string) (string, func(), error) {
		a, stop, err := Exec(dir)(ctx, name)
		addr = a
		return a, stop, err
	}

	tests := []struct {
		name, service, method, body string
		wantStatus                  int
	}{
		{"first request starts s3d", "s3", "GET", "", 501},
		{"next request starts it again", "s3", "PUT", "hello", 501},
		{"no binary for the service", "nobin", "GET", "", 502},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/b/k", strings.NewReader(tt.body))
			rec := httptest.NewRecorder()
			New(tt.service, start, slog.New(slog.DiscardHandler)).ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("got %d %q, want %d", rec.Code, rec.Body.String(), tt.wantStatus)
			}
			if c, err := net.Dial("tcp", addr); err == nil {
				c.Close()
				t.Fatalf("%sd still listens on %s after the response", tt.service, addr)
			}
		})
	}
}
