package s3

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

func scrub(t *testing.T, dir string) (bool, string) {
	t.Helper()
	var out strings.Builder
	bad, err := Scrub(t.Context(), dir, &out, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return bad, out.String()
}

func blobPath(dir, data string) string {
	sum := sha256.Sum256([]byte(data))
	return blobStore{dir: dir}.path(hex.EncodeToString(sum[:]))
}

func wantReport(t *testing.T, out string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(out, l) {
			t.Fatalf("the report has no %q:\n%s", l, out)
		}
	}
}

func TestScrub(t *testing.T) {
	t.Run("no damage", func(t *testing.T) {
		h, dir := newBucket(t)
		put(h, "/photos/a", "apple")
		before := files(t, dir)
		bad, out := scrub(t, dir)
		if bad {
			t.Fatalf("damage in a good store:\n%s", out)
		}
		wantReport(t, out, "scrub: 1 good, 0 damaged, 0 missing, 0 unused")
		if after := files(t, dir); !slices.Equal(after, before) {
			t.Fatalf("files %v after the scrub, want %v", after, before)
		}
	})

	t.Run("no data", func(t *testing.T) {
		if _, err := Scrub(t.Context(), t.TempDir(), &strings.Builder{}, slog.New(slog.DiscardHandler)); err == nil {
			t.Fatal("the scrub of a folder with no data reports a good store")
		}
	})

	t.Run("a changed byte", func(t *testing.T) {
		h, dir := newBucket(t)
		put(h, "/photos/a", "apple")
		p := blobPath(dir, "apple")
		if err := os.WriteFile(p, []byte("appla"), 0o644); err != nil { // the same size, so place keeps it
			t.Fatal(err)
		}
		bad, out := scrub(t, dir)
		name := filepath.Base(p)
		if !bad {
			t.Fatalf("no damage found:\n%s", out)
		}
		wantReport(t, out, "damaged  "+name+"  moved to quarantine/", "missing  "+name+`  "photos/a" version null`, "1 damaged, 1 missing")
		if got, err := os.ReadFile(filepath.Join(dir, "quarantine", name)); err != nil || string(got) != "appla" {
			t.Fatalf("quarantine/%s: got %q (%v)", name, got, err)
		}
		if rec := do(h, http.MethodGet, "/photos/a"); rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET of the damaged object: got %d, want 500", rec.Code)
		}
		put(h, "/photos/a", "apple")
		if rec := do(h, http.MethodGet, "/photos/a"); rec.Code != http.StatusOK || rec.Body.String() != "apple" {
			t.Fatalf("GET after a PUT of the right bytes: got %d %q", rec.Code, rec.Body)
		}
	})

	t.Run("missing blobs", func(t *testing.T) {
		h, dir := newBucket(t)
		setVersioning(t, h, versioningEnabled)
		old, cur := putVersion(t, h, "/photos/a", "old"), putVersion(t, h, "/photos/a", "new")
		id := newUpload(t, h, "/photos/big")
		if rec := put(h, "/photos/big?partNumber=1&uploadId="+id, "part"); rec.Code != http.StatusOK {
			t.Fatalf("UploadPart: got %d %s", rec.Code, rec.Body)
		}
		for _, data := range []string{"old", "new", "part"} {
			if err := os.Remove(blobPath(dir, data)); err != nil {
				t.Fatal(err)
			}
		}
		bad, out := scrub(t, dir)
		if !bad {
			t.Fatalf("no missing blob found:\n%s", out)
		}
		wantReport(t, out,
			"missing  "+filepath.Base(blobPath(dir, "new"))+`  "photos/a" version `+cur,
			"missing  "+filepath.Base(blobPath(dir, "old"))+`  "photos/a" version `+old,
			"missing  "+filepath.Base(blobPath(dir, "part"))+`  upload part "photos/`+id+`/00001"`,
			"0 good, 0 damaged, 3 missing")
	})

	t.Run("unused and unknown files", func(t *testing.T) {
		h, dir := newBucket(t)
		put(h, "/photos/a", "apple")
		putBlob(t, blobStore{dir: dir}, "nobody") // what a crash after place leaves
		unknown := filepath.Join(dir, "blobs", "ab", "notes.txt")
		if err := os.MkdirAll(filepath.Dir(unknown), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unknown, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		bad, out := scrub(t, dir)
		if bad {
			t.Fatalf("damage found:\n%s", out)
		}
		wantReport(t, out, "unknown", "notes.txt", "2 good, 0 damaged, 0 missing, 1 unused given to GC")
		for p, want := range map[string]bool{blobPath(dir, "nobody"): false, blobPath(dir, "apple"): true, unknown: true} {
			if _, err := os.Stat(p); (err == nil) != want {
				t.Fatalf("%s: exists is %v, want %v", p, err == nil, want)
			}
		}
	})
}

func TestScrubOpenBlob(t *testing.T) {
	h, dir := newBucket(t)
	put(h, "/photos/a", "apple")
	p := blobPath(dir, "apple")
	if err := os.WriteFile(p, []byte("appla"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p) // what a GET does while it sends the body
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	bad, out := scrub(t, dir)
	_, err = os.Stat(p)
	switch {
	case !bad:
		t.Fatalf("no damage found:\n%s", out)
	case runtime.GOOS == "windows" && (err != nil || !strings.Contains(out, "stays in blobs/")):
		t.Fatalf("Windows cannot move an open file, so it must stay (%v):\n%s", err, out)
	case runtime.GOOS != "windows" && (err == nil || !strings.Contains(out, "moved to quarantine/")):
		t.Fatalf("Linux moves an open file (%v):\n%s", err, out)
	}
}

func TestScrubDuringWrites(t *testing.T) {
	h, dir := newBucket(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			put(h, "/photos/a", "same") // the same bytes each time, so place and collect act on one blob
			do(h, http.MethodDelete, "/photos/a")
		}
	})
	for range 5 {
		if bad, out := scrub(t, dir); bad {
			t.Errorf("damage found during writes:\n%s", out)
		}
	}
	close(stop)
	wg.Wait()
	scrub(t, dir) // Windows: a blob that the scrub held open can wait in gc
	checkRefs(t, dir)
}
