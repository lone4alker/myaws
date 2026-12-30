package gateway

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStartsServiceOnDemand(t *testing.T) {
	builds := NewBuilds(t.TempDir(), slog.New(slog.DiscardHandler))
	if err := builds.Build(t.Context(), "s3"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir()) // s3d keeps its data in the working directory; its source does not change, so no build runs here
	var addr string      // where Start started the service of the last request
	start := func(ctx context.Context, name string) (string, func(), error) {
		a, stop, err := builds.Start(ctx, name)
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
			req.Host = "localhost"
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

// TestBuildsAgain runs a service of a temp module: after an edit, the next request reaches the new code.
func TestBuildsAgain(t *testing.T) {
	mod := filepath.Join(t.TempDir(), "with space")
	main := filepath.Join(mod, "cmd", "echod", "main.go")
	write := func(body string, mtime time.Time) {
		t.Helper()
		src := `package main

import (
	"flag"
	"net/http"
)

func main() {
	addr := flag.String("addr", "", "")
	flag.Parse()
	http.ListenAndServe(*addr, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(` + "`" + body + "`" + `)) }))
}
`
		if err := os.MkdirAll(filepath.Dir(main), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(main, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(main, mtime, mtime); err != nil { // a set time: two writes in one tick must still differ
			t.Fatal(err)
		}
	}
	goMod := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Now().Add(-time.Hour)
	write("one", t0)
	goMod("module myaws\n\ngo 1.22\n")
	t.Chdir(mod)
	dir := t.TempDir()
	builds := NewBuilds(dir, slog.New(slog.DiscardHandler))
	get := func() (string, error) {
		t.Helper()
		addr, stop, err := builds.Start(t.Context(), "echo")
		if err != nil {
			return "", err
		}
		defer stop()
		resp, err := http.Get("http://" + addr + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b), nil
	}
	folders := func() (names []string) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}

	if got, err := get(); err != nil || got != "one" {
		t.Fatalf("first request: got %q (%v), want one", got, err)
	}
	first := folders()
	if got, _ := get(); got != "one" || len(first) != 1 || !slices.Equal(folders(), first) {
		t.Fatalf("no edit: got %q from the build folders %v, want one from %v", got, folders(), first)
	}
	write("two", t0.Add(time.Second))
	if got, err := get(); err != nil || got != "two" {
		t.Fatalf("after an edit: got %q (%v), want two", got, err)
	}
	second := folders()
	if len(second) != 1 || slices.Equal(second, first) {
		t.Fatalf("build folders %v after the new build, want one new folder in place of %v", second, first)
	}
	goMod("module myaws\n\ngo 1.22\n\n// a comment\n")
	if got, err := get(); err != nil || got != "two" || slices.Equal(folders(), second) {
		t.Fatalf("after an edit of go.mod: got %q (%v) from %v, want a new build", got, err, folders())
	}
	write("three` + nope + `", t0.Add(2*time.Second)) // does not compile: nope is not defined
	if _, err := get(); err == nil || !strings.Contains(err.Error(), "building service echo") {
		t.Fatalf("after a broken edit: got %v, want a build error, not the old binary", err)
	}
	write("four", t0.Add(3*time.Second))
	if got, err := get(); err != nil || got != "four" {
		t.Fatalf("after the fix: got %q (%v), want four", got, err)
	}
}
