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
	if etag, err := c.Upload(ctx, "photos", "small.txt", strings.NewReader("hello"), 5, PutOptions{}); err != nil || strings.Contains(etag, "-") {
		t.Fatalf("Upload of 5 bytes: got ETag %q (%v), want the ETag of one PUT", etag, err)
	}
	etag, err := c.Upload(ctx, "photos", "big.bin", bytes.NewReader(data), int64(len(data)), opts)
	if err != nil || !strings.HasSuffix(etag, `-2"`) {
		t.Fatalf("Upload above PartSize: got ETag %q (%v), want one that ends in -2", etag, err)
	}
	r, err := c.GetObject(ctx, "photos", "big.bin", "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("GetObject: got %d bytes (%v), want the %d bytes sent", len(got), err, len(data))
	}
	o, err := c.HeadObject(ctx, "photos", "big.bin")
	if err != nil || o.ETag != etag || o.Type != "text/plain" || o.Meta["color"] != "blue" {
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
