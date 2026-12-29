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
	t.Chdir(t.TempDir()) // s3d keeps its data in the working directory
	var addr string      // where Exec started the service of the last request
	start := func(ctx context.Context, name string) (string, func(), error) {
		a, stop, err := Exec(dir)(ctx, name)
		addr = a
		return a, stop, err
	}

	tests := []struct {
		name, service, method, path, body string
		wantStatus                        int
		wantBody                          string
	}{
		{"first request starts s3d", "s3", "PUT", "/photos", "", 200, ""},
		{"next s3d finds the bucket on disk", "s3", "HEAD", "/photos", "", 200, ""},
		{"PUT sends the body to s3d", "s3", "PUT", "/photos/k", "hello", 200, ""},
		{"GET reads it back", "s3", "GET", "/photos/k", "", 200, "hello"},
		{"no binary for the service", "nobin", "GET", "/", "", 502, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			rec := httptest.NewRecorder()
			New(tt.service, start, slog.New(slog.DiscardHandler)).ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus || (tt.wantBody != "" && rec.Body.String() != tt.wantBody) {
				t.Fatalf("got %d %q, want %d %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
			if c, err := net.Dial("tcp", addr); err == nil {
				c.Close()
				t.Fatalf("%sd still listens on %s after the response", tt.service, addr)
			}
		})
	}
}
