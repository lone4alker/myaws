package client

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDownload(t *testing.T) {
	c := newClient(t)
	putString(t, c, "report.txt", "new", PutOptions{})
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("only a part"))
	}))
	defer cut.Close()
	for _, tt := range []struct {
		name, old string // old is the content of the file before the download; "" is no file
		perm      os.FileMode
		c         *Client
		overwrite bool
		want      string
	}{
		{"a new file", "", 0, c, false, "new"},
		{"over an old file", "old", 0o644, c, true, "new"},
		{"an old file, no overwrite", "old", 0o644, c, false, "old"},
		{"a read-only file", "old", 0o444, c, true, "old"},
		{"a cut connection", "", 0, New(cut.URL, cut.Client()), false, ""},
		{"a cut connection over an old file", "old", 0o644, New(cut.URL, cut.Client()), true, "old"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			file, files := filepath.Join(dir, "report.txt"), 0
			if tt.old != "" {
				if err := os.WriteFile(file, []byte(tt.old), tt.perm); err != nil {
					t.Fatal(err)
				}
			}
			if tt.want != "" {
				files = 1
			}
			n, err := tt.c.Download(t.Context(), "photos", "report.txt", file, tt.overwrite, GetOptions{})
			if (err == nil) != (tt.want == "new") || err == nil && n != 3 {
				t.Fatalf("got %d bytes (%v)", n, err)
			}
			if got, _ := os.ReadFile(file); string(got) != tt.want {
				t.Errorf("the file has %q, want %q", got, tt.want)
			}
			if left, _ := os.ReadDir(dir); len(left) != files {
				t.Errorf("files after the download: %v", left)
			}
		})
	}
	if _, err := c.Download(t.Context(), "photos", "report.txt", t.TempDir(), true, GetOptions{}); err == nil {
		t.Error("a download onto a folder succeeded")
	}
}
