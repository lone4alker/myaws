package s3

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil && d.Type().IsRegular() {
			out = append(out, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// wantFiles checks how many files are in dir and its subfolders.
func wantFiles(t *testing.T, dir string, n int, why string) {
	t.Helper()
	if got := files(t, dir); len(got) != n {
		t.Fatalf("got files %v, want %d: %s", got, n, why)
	}
}

func putBlob(t *testing.T, b blobStore, data string) tempBlob {
	t.Helper()
	tb, err := b.write(t.Context(), strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.remove() // the caller owns the temp file, as in putObject
	if err := b.place(t.Context(), tb); err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestBlobWriteAndPlace(t *testing.T) {
	tests := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"small", []byte("hello")},
		{"many chunks", bytes.Repeat([]byte("abc"), 1<<20)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := blobStore{dir: t.TempDir()}
			tb, err := b.write(t.Context(), bytes.NewReader(tt.data))
			if err != nil {
				t.Fatal(err)
			}
			sha, md := sha256.Sum256(tt.data), md5.Sum(tt.data)
			if tb.hash != hex.EncodeToString(sha[:]) || !bytes.Equal(tb.md5, md[:]) || tb.size != int64(len(tt.data)) {
				t.Fatalf("got %s %x %d, want %x %x %d", tb.hash, tb.md5, tb.size, sha, md, len(tt.data))
			}
			if err := b.place(t.Context(), tb); err != nil {
				t.Fatal(err)
			}
			if got := files(t, b.dir); len(got) != 1 || filepath.Base(got[0]) != tb.hash {
				t.Fatalf("got files %v, want one blob named %s", got, tb.hash)
			}
			f, err := b.open(t.Context(), tb.hash)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if got, err := io.ReadAll(f); err != nil || !bytes.Equal(got, tt.data) {
				t.Fatalf("read back %d bytes (%v), want %d", len(got), err, len(tt.data))
			}
		})
	}
}

func TestBlobSameBytesStoredOnce(t *testing.T) {
	b := blobStore{dir: t.TempDir()}
	putBlob(t, b, "hello")
	putBlob(t, b, "hello")
	wantFiles(t, b.dir, 1, "the same bytes are one blob")
}

func TestBlobPlaceReplacesDamagedBlob(t *testing.T) {
	b := blobStore{dir: t.TempDir()}
	tb := putBlob(t, b, "hello")
	if err := os.Truncate(b.path(tb.hash), 2); err != nil {
		t.Fatal(err)
	}
	putBlob(t, b, "hello")
	if got, err := os.ReadFile(b.path(tb.hash)); err != nil || string(got) != "hello" {
		t.Fatalf("got %q (%v), want hello", got, err)
	}
}

func TestRemoveStale(t *testing.T) {
	b := blobStore{dir: t.TempDir()}
	old, fresh := filepath.Join(b.dir, "tmp", "put-old"), filepath.Join(b.dir, "tmp", "put-fresh")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	twoHours := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, twoHours, twoHours); err != nil {
		t.Fatal(err)
	}
	b.removeStale(time.Hour)
	if got := files(t, b.dir); len(got) != 1 || got[0] != fresh {
		t.Fatalf("got %v, want only %s", got, fresh)
	}
}

func TestBlobFailureLeavesNoFiles(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	t.Run("reader fails halfway", func(t *testing.T) {
		b := blobStore{dir: t.TempDir()}
		r := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(errors.New("connection lost")))
		if _, err := b.write(t.Context(), r); err == nil {
			t.Fatal("write succeeded")
		}
		wantFiles(t, b.dir, 0, "the write failed")
	})
	t.Run("write canceled", func(t *testing.T) {
		b := blobStore{dir: t.TempDir()}
		if _, err := b.write(canceled, strings.NewReader("hello")); err == nil {
			t.Fatal("write succeeded")
		}
		wantFiles(t, b.dir, 0, "the write failed")
	})
	t.Run("place canceled", func(t *testing.T) {
		b := blobStore{dir: t.TempDir()}
		tb, err := b.write(t.Context(), strings.NewReader("hello"))
		if err != nil {
			t.Fatal(err)
		}
		err = b.place(canceled, tb)
		tb.remove()
		if err == nil {
			t.Fatal("place succeeded")
		}
		wantFiles(t, b.dir, 0, "the place failed")
	})
}
