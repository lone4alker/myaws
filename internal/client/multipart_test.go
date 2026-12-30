package client

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"myaws/internal/s3"
)

func TestPartSize(t *testing.T) {
	for size, want := range map[int64]int64{PartSize + 1: PartSize, PartSize * maxParts: PartSize, PartSize*maxParts + 1: PartSize + 1} {
		if got := partSize(size); got != want || got*maxParts < size {
			t.Errorf("partSize(%d): got %d, want %d", size, got, want)
		}
	}
}

func TestUpload(t *testing.T) {
	dir := t.TempDir()
	srv := httptest.NewServer(s3.New(dir, slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	c, ctx := New(srv.URL, srv.Client()), t.Context()
	if err := c.CreateBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("0123456789abcdef"), PartSize/16+1) // two parts: PartSize, then 16 bytes
	opts := PutOptions{Type: "text/plain", Meta: map[string]string{"color": "blue"}}
	if w, err := c.Upload(ctx, "photos", "small.txt", strings.NewReader("hello"), 5, PutOptions{}); err != nil || strings.Contains(w.ETag, "-") {
		t.Fatalf("Upload of 5 bytes: got %+v (%v), want the ETag of one PUT", w, err)
	}
	w, err := c.Upload(ctx, "photos", "big.bin", bytes.NewReader(data), int64(len(data)), opts)
	if err != nil || !strings.HasSuffix(w.ETag, `-2"`) || w.VersionID != "" {
		t.Fatalf("Upload above PartSize: got %+v (%v), want an ETag that ends in -2, and no version", w, err)
	}
	r, err := c.GetObject(ctx, "photos", "big.bin", GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("GetObject: got %d bytes (%v), want the %d bytes sent", len(got), err, len(data))
	}
	o, err := c.HeadObject(ctx, "photos", "big.bin", "")
	if err != nil || o.ETag != w.ETag || o.Type != "text/plain" || o.Meta["color"] != "blue" {
		t.Fatalf("HeadObject: got %+v (%v)", o, err)
	}

	// The condition goes with the Complete; after the 412, the client aborts the upload.
	_, err = c.Upload(ctx, "photos", "big.bin", bytes.NewReader(data), int64(len(data)), PutOptions{IfNoneMatch: true})
	if e, ok := errors.AsType[*Error](err); !ok || e.Code != "PreconditionFailed" {
		t.Fatalf("Upload in parts onto a key that exists: got %v, want PreconditionFailed", err)
	}

	// The body ends 11 bytes before size, so the second part fails, and the abort must free the first.
	if _, err := c.Upload(ctx, "photos", "short.bin", bytes.NewReader(data[:PartSize+5]), int64(len(data)), PutOptions{}); err == nil {
		t.Fatal("Upload with a short body succeeded")
	}
	blobs := 0
	err = filepath.WalkDir(filepath.Join(dir, "blobs"), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			blobs++
		}
		return err
	})
	if err != nil || blobs != 2 {
		t.Fatalf("got %d blobs (%v), want only the blobs of small.txt and big.bin", blobs, err)
	}
}
