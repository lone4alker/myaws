package main

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"myaws/internal/client"
	"myaws/internal/s3"
)

func TestS3Commands(t *testing.T) {
	srv := httptest.NewServer(s3.New(t.TempDir(), slog.New(slog.DiscardHandler)))
	defer srv.Close()
	dir := t.TempDir()
	cat, empty, out := filepath.Join(dir, "cat.txt"), filepath.Join(dir, "empty"), filepath.Join(dir, "out.txt")
	big, bigOut := filepath.Join(dir, "big.bin"), filepath.Join(dir, "big.out")
	bigData := strings.Repeat("0123456789abcdef", client.PartSize/16) + "x" // one byte more than a part
	for p, data := range map[string]string{cat: "hello world", empty: "", big: bigData} {
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runCLI(t, srv.URL, []cliStep{
		{"mb photos", []string{"made bucket photos"}, false},
		{"ls", []string{"  photos\n"}, false},
		{"head photos", []string{"bucket photos exists"}, false},
		{"put " + cat + " photos/2024/cat.txt --meta color=blue", []string{"11 bytes", `"5eb63bbbe01eeed093cb22bb8f5acdc3")`}, false}, // ")" right after the ETag: no version without versioning
		{"put " + empty + " photos/empty", []string{"0 bytes"}, false},
		{"put " + big + " photos/big.bin", []string{"8388609 bytes", `-2"`}, false},
		{"get photos/big.bin " + bigOut, []string{"(8388609 bytes)"}, false},
		{"put " + cat + " photos/2024/trip/b.txt", nil, false},
		{"put " + cat + " photos/rtl\u202eb", nil, false},
		{"ls photos", []string{"11  2024/cat.txt\n", "0  empty\n", `"rtl\u202eb"`}, false},
		{"ls photos --delimiter /", []string{"PRE  2024/\n", "empty\n"}, false},
		{"ls photos --prefix 2024/ --page-size 1", []string{"2024/cat.txt", "2024/trip/b.txt"}, false},
		{"get photos/2024/cat.txt -", []string{"hello world"}, false},
		{"get photos/2024/cat.txt - --range bytes=0-4", []string{"hello"}, false},
		{"get photos/2024/cat.txt " + out, []string{"(11 bytes)"}, false},
		{"head photos/2024/cat.txt", []string{"Size:          11", "Content-Type:  text/plain", "x-amz-meta-color: blue"}, false},
		{"cp photos/2024/cat.txt photos/copy.txt", []string{"copied photos/2024/cat.txt to photos/copy.txt", `"5eb63bbbe01eeed093cb22bb8f5acdc3")`}, false},
		{"head photos/copy.txt", []string{"Content-Type:  text/plain", "x-amz-meta-color: blue"}, false},
		{"cp photos/2024/cat.txt photos/copy.txt --type text/html", nil, false},
		{"head photos/copy.txt", []string{"Content-Type:  text/html"}, false},
		{"put " + cat + " photos/2024/cat.txt --if-none-match", []string{"PreconditionFailed"}, true},
		{"cp photos/2024/cat.txt photos/copy.txt --if-match nope", []string{"PreconditionFailed"}, true},
		{"put " + dir + " photos/folder", []string{"is a folder"}, true},
		{"put " + cat + " photos/backup/", []string{"uploaded photos/backup/cat.txt"}, false},
		{"cp photos/backup/cat.txt photos/", []string{"to photos/cat.txt"}, false},
		{"ls --versions", []string{"need a BUCKET"}, true},
		{"ls --prefix 2024/", []string{"need a BUCKET"}, true},
		{"rb photos", []string{"BucketNotEmpty"}, true},
		{"rm photos/2024/cat.txt", []string{"deleted photos/2024/cat.txt"}, false},
		{"get photos/2024/cat.txt " + out + ".missing", []string{"NoSuchKey", "GET /photos/2024%2Fcat.txt"}, true},
		{"rm photos", []string{`"photos" is not BUCKET/KEY`}, true},
		{"ls nope", []string{"NoSuchBucket"}, true},
	})
	if got, err := os.ReadFile(out); err != nil || string(got) != "hello world" {
		t.Fatalf("downloaded file: got %q (%v)", got, err)
	}
	if got, err := os.ReadFile(bigOut); err != nil || string(got) != bigData {
		t.Fatalf("downloaded big file: got %d bytes (%v), want %d", len(got), err, len(bigData))
	}
	if _, err := os.Stat(out + ".missing"); !os.IsNotExist(err) {
		t.Fatalf("a failed get left a file: %v", err)
	}
}

type cliStep struct {
	args    string
	want    []string // each must be in the output
	wantErr bool
}

// runCLI runs each step as "myaws --endpoint url s3 args" and checks its output.
func runCLI(t *testing.T, url string, steps []cliStep) {
	t.Helper()
	for _, st := range steps {
		root := newRoot()
		var buf bytes.Buffer
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(append([]string{"--endpoint", url, "s3"}, strings.Fields(st.args)...))
		err := root.ExecuteContext(t.Context())
		if (err != nil) != st.wantErr {
			t.Fatalf("%s: got error %v, want error %v\n%s", st.args, err, st.wantErr, &buf)
		}
		for _, w := range st.want {
			if !strings.Contains(buf.String(), w) {
				t.Fatalf("%s: output has no %q:\n%s", st.args, w, &buf)
			}
		}
	}
}

// TestVersionCommands uses the version IDs that a new meta.db gives: each write takes the next number.
func TestVersionCommands(t *testing.T) {
	srv := httptest.NewServer(s3.New(t.TempDir(), slog.New(slog.DiscardHandler)))
	defer srv.Close()
	one, two := filepath.Join(t.TempDir(), "one.txt"), filepath.Join(t.TempDir(), "two.txt")
	for p, data := range map[string]string{one: "one", two: "two"} {
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const v1, v2, marker = "1", "2", "3"
	runCLI(t, srv.URL, []cliStep{
		{"mb photos", nil, false},
		{"versioning photos", []string{"versioning of photos: never enabled"}, false},
		{"versioning photos on", []string{`"on" is not enable or suspend`}, true},
		{"versioning photos enable", []string{"versioning of photos: Enabled"}, false},
		{"put " + one + " photos/a.txt", []string{", version " + v1 + ")"}, false},
		{"put " + two + " photos/a.txt", []string{", version " + v2 + ")"}, false},
		{"head photos/a.txt", []string{"Size:          3", "Version-Id:    " + v2}, false},
		{"rm photos/a.txt", []string{"added delete marker " + marker + " to photos/a.txt"}, false},
		{"get photos/a.txt -", []string{"NoSuchKey: version " + marker + " is a delete marker"}, true},
		{"head photos/a.txt --version-id " + marker, []string{"version " + marker + " is a delete marker", "HTTP 405"}, true},
		{"ls photos --versions", []string{"MARKER  3         latest  a.txt", "3  2                 a.txt", "3  1                 a.txt"}, false},
		{"ls photos --versions --page-size 1", []string{marker, v2, v1}, false},
		{"get photos/a.txt - --version-id " + v1, []string{"one"}, false},
		{"head photos/a.txt --version-id " + v1, []string{"Version-Id:    " + v1}, false},
		{"cp photos/a.txt photos/a.txt --version-id " + v1, []string{"copied", ", version 4)"}, false},
		{"get photos/a.txt -", []string{"one"}, false},
		{"rm photos/a.txt --version-id " + marker, []string{"deleted delete marker " + marker + " of photos/a.txt"}, false},
		{"rb photos", []string{"BucketNotEmpty"}, true},
		{"versioning photos suspend", []string{"versioning of photos: Suspended"}, false},
		{"versioning nope", []string{"NoSuchBucket"}, true},
	})
}
