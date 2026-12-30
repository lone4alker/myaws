package client

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"myaws/internal/s3"
)

// newClient returns a client for a real s3 handler with the bucket photos.
func newClient(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer(s3.New(t.TempDir(), slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	c := New(srv.URL+"/", srv.Client())
	if err := c.CreateBucket(t.Context(), "photos"); err != nil {
		t.Fatal(err)
	}
	return c
}

func putString(t *testing.T, c *Client, key, body string, opts PutOptions) string {
	t.Helper()
	w, err := c.PutObject(t.Context(), "photos", key, strings.NewReader(body), int64(len(body)), opts)
	if err != nil {
		t.Fatalf("PutObject %q: %v", key, err)
	}
	return w.ETag
}

func getString(t *testing.T, c *Client, key, rng string) string {
	t.Helper()
	r, err := c.GetObject(t.Context(), "photos", key, GetOptions{Range: rng})
	if err != nil {
		t.Fatalf("GetObject %q: %v", key, err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBuckets(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	if err := c.HeadBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	bs, err := c.ListBuckets(ctx)
	if err != nil || len(bs) != 1 || bs[0].Name != "photos" || bs[0].Created.IsZero() {
		t.Fatalf("ListBuckets: got %+v (%v)", bs, err)
	}
	if err := c.DeleteBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	if bs, err := c.ListBuckets(ctx); err != nil || len(bs) != 0 {
		t.Fatalf("ListBuckets after delete: got %+v (%v)", bs, err)
	}
}

func TestObjects(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	etag := putString(t, c, "2024/cat.txt", "hello world", PutOptions{Type: "text/plain", Meta: map[string]string{"color": "blue"}})
	if etag != `"5eb63bbbe01eeed093cb22bb8f5acdc3"` {
		t.Fatalf("got ETag %s", etag)
	}
	if got := getString(t, c, "2024/cat.txt", ""); got != "hello world" {
		t.Fatalf("GetObject: got %q", got)
	}
	if got := getString(t, c, "2024/cat.txt", "bytes=0-4"); got != "hello" {
		t.Fatalf("GetObject with a range: got %q", got)
	}
	o, err := c.HeadObject(ctx, "photos", "2024/cat.txt", "")
	if err != nil || o.Size != 11 || o.ETag != etag || o.Type != "text/plain" || o.Meta["color"] != "blue" || o.LastModified.IsZero() {
		t.Fatalf("HeadObject: got %+v (%v)", o, err)
	}
	putString(t, c, "empty", "", PutOptions{})
	if got := getString(t, c, "empty", ""); got != "" {
		t.Fatalf("GetObject of an empty object: got %q", got)
	}
	if _, err := c.DeleteObject(ctx, "photos", "2024/cat.txt", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.HeadObject(ctx, "photos", "2024/cat.txt", ""); err == nil {
		t.Fatal("HeadObject after DeleteObject succeeded")
	}
}

func TestCopyObject(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	etag := putString(t, c, "2024/a b?100%", "hello", PutOptions{Type: "text/plain", Meta: map[string]string{"color": "blue"}})
	if got, err := c.CopyObject(ctx, "photos", "2024/a b?100%", "photos", "b", false, PutOptions{}); err != nil || got.ETag != etag || got.VersionID != "" {
		t.Fatalf("CopyObject: got %+v (%v), want ETag %q and no version", got, err, etag)
	}
	if _, err := c.CopyObject(ctx, "photos", "2024/a b?100%", "photos", "c", true, PutOptions{Type: "image/png"}); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"b": "text/plain blue", "c": "image/png "} {
		o, err := c.HeadObject(ctx, "photos", key, "")
		if got := o.Type + " " + o.Meta["color"]; err != nil || got != want {
			t.Errorf("HeadObject %s: got %q (%v), want %q", key, got, err, want)
		}
	}
	if got := getString(t, c, "b", ""); got != "hello" {
		t.Fatalf("GetObject of the copy: got %q", got)
	}

	_, putErr := c.PutObject(ctx, "photos", "b", strings.NewReader("x"), 1, PutOptions{IfNoneMatch: true})
	_, copyErr := c.CopyObject(ctx, "photos", "b", "photos", "c", false, PutOptions{IfMatch: `"nope"`})
	for _, err := range []error{putErr, copyErr} {
		if e, ok := errors.AsType[*Error](err); !ok || e.Code != "PreconditionFailed" {
			t.Fatalf("got %v, want PreconditionFailed", err)
		}
	}
	if _, err := c.PutObject(ctx, "photos", "b", strings.NewReader("x"), 1, PutOptions{IfMatch: etag}); err != nil {
		t.Fatalf("PutObject with the right If-Match: %v", err)
	}
}

func TestListObjects(t *testing.T) {
	c := newClient(t)
	for _, k := range []string{"2024/a.jpg", "2024/trip/b.jpg", "readme.txt"} {
		putString(t, c, k, k, PutOptions{})
	}
	page, err := c.ListObjects(t.Context(), "photos", ListInput{Delimiter: "/"})
	if err != nil || len(page.Objects) != 1 || page.Objects[0].Key != "readme.txt" || page.Objects[0].Size != 10 ||
		!slices.Equal(page.Prefixes, []string{"2024/"}) || page.NextToken != "" {
		t.Fatalf("delimiter: got %+v (%v)", page, err)
	}
	var keys []string
	in := ListInput{Prefix: "2024/", MaxKeys: 1}
	for pages := 1; ; pages++ {
		page, err := c.ListObjects(t.Context(), "photos", in)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page.Objects {
			keys = append(keys, o.Key)
		}
		if page.NextToken == "" {
			if pages != 2 || !slices.Equal(keys, []string{"2024/a.jpg", "2024/trip/b.jpg"}) {
				t.Fatalf("pages: got %v in %d pages", keys, pages)
			}
			break
		}
		in.Token = page.NextToken
	}
}

// TestKeysRoundTrip checks the URL escaping: each key must reach s3d unchanged.
func TestKeysRoundTrip(t *testing.T) {
	c := newClient(t)
	keys := []string{"100%", "a b", "a%2Fb", "a+b", "a//b", "caf\u00e9", "q?x#y", "x/../y"}
	for _, k := range keys {
		putString(t, c, k, k, PutOptions{})
	}
	for _, k := range keys {
		if got := getString(t, c, k, ""); got != k {
			t.Errorf("GetObject %q: got %q", k, got)
		}
	}
	page, err := c.ListObjects(t.Context(), "photos", ListInput{})
	var got []string
	for _, o := range page.Objects {
		got = append(got, o.Key)
	}
	if err != nil || !slices.Equal(got, keys) {
		t.Fatalf("ListObjects: got %q (%v), want %q", got, err, keys)
	}
}

func TestErrors(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	_, getErr := c.GetObject(ctx, "photos", "nope", GetOptions{})
	_, headErr := c.HeadObject(ctx, "photos", "nope", "")
	putString(t, c, "k", "hello", PutOptions{})
	_, rangeErr := c.GetObject(ctx, "photos", "k", GetOptions{Range: "bytes=50-60"})
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"missing key", getErr, 404, "NoSuchKey"},
		{"HEAD has no error body", headErr, 404, ""},
		{"bad bucket name", c.CreateBucket(ctx, "Bad_Name"), 400, "InvalidBucketName"},
		{"bucket not empty", c.DeleteBucket(ctx, "photos"), 409, "BucketNotEmpty"},
		{"range past the end", rangeErr, 416, "InvalidRange"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, ok := errors.AsType[*Error](tt.err)
			if !ok || e.Status != tt.wantStatus || e.Code != tt.wantCode || e.RequestID == "" {
				t.Fatalf("got %v, want HTTP %d %q with a request ID", tt.err, tt.wantStatus, tt.wantCode)
			}
		})
	}
	if _, err := c.DeleteObject(ctx, "photos", "", ""); !errors.Is(err, errNoKey) {
		t.Fatalf("DeleteObject with no key: got %v", err)
	}
	if err := c.HeadBucket(ctx, "photos"); err != nil {
		t.Fatalf("the bucket must still exist: %v", err)
	}
	if _, err := New("http://127.0.0.1:1", http.DefaultClient).ListBuckets(ctx); err == nil {
		t.Fatal("ListBuckets with no gateway succeeded")
	}
}

func TestUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens at its address now
	_, err := New(srv.URL, srv.Client()).ListBuckets(t.Context())
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("got %v, want ErrUnreachable", err)
	}
	if _, err := newClient(t).ListBuckets(t.Context()); errors.Is(err, ErrUnreachable) {
		t.Fatal("a gateway that answers is unreachable")
	}
}
