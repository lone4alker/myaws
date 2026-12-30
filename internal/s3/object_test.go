package s3

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func send(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func put(h http.Handler, path, body string) *httptest.ResponseRecorder {
	return send(h, httptest.NewRequest(http.MethodPut, path, strings.NewReader(body)))
}

func newBucket(t *testing.T) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	h := New(dir, slog.New(slog.DiscardHandler))
	if rec := do(h, http.MethodPut, "/photos"); rec.Code != http.StatusOK {
		t.Fatalf("PUT /photos: got %d %s", rec.Code, rec.Body)
	}
	return h, dir
}

type step struct {
	name, method, path, body string
	wantStatus               int
	wantCode                 string
}

func runSteps(t *testing.T, h http.Handler, steps []step) {
	t.Helper()
	for _, st := range steps {
		st.run(t, h, nil)
	}
}

// run sends the request of st with header, and checks the reply.
func (st step) run(t *testing.T, h http.Handler, header map[string]string) {
	t.Helper()
	t.Run(st.name, func(t *testing.T) {
		r := httptest.NewRequest(st.method, st.path, strings.NewReader(st.body))
		for k, v := range header {
			r.Header.Set(k, v)
		}
		rec := send(h, r)
		if rec.Code != st.wantStatus {
			t.Fatalf("got %d %s, want %d", rec.Code, rec.Body, st.wantStatus)
		}
		if st.method == http.MethodHead && rec.Body.Len() != 0 {
			t.Fatalf("HEAD has a body: %s", rec.Body)
		}
		if st.wantCode == "" {
			return
		}
		var e errorBody
		if err := xml.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Code != st.wantCode {
			t.Fatalf("got code %q (%v), want %q", e.Code, err, st.wantCode)
		}
	})
}

func withHeader(k, v string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(k, v) }
}

func TestObjectErrors(t *testing.T) {
	h, dir := newBucket(t)
	other := md5.Sum([]byte("other"))
	tests := []struct {
		name, method, path, body string
		edit                     func(*http.Request)
		wantStatus               int
		wantCode                 string
	}{
		{"missing bucket", "PUT", "/nope/k", "hello", nil, 404, "NoSuchBucket"},
		{"key too long", "PUT", "/photos/" + strings.Repeat("a", 1025), "hello", nil, 400, "KeyTooLongError"},
		{"key not UTF-8", "PUT", "/photos/%FF", "hello", nil, 400, "InvalidURI"},
		{"key that XML cannot carry", "PUT", "/photos/a%01b", "hello", nil, 400, "InvalidArgument"},
		{"no bucket before the key", "GET", "//photos/k", "", nil, 400, "InvalidBucketName"},
		{"broken query", "GET", "/photos?list-type=2&prefix=zzz;x", "", nil, 400, "InvalidURI"},
		{"no Content-Length", "PUT", "/photos/k", "hello", func(r *http.Request) { r.ContentLength = -1 }, 411, "MissingContentLength"},
		{"too large", "PUT", "/photos/k", "hello", func(r *http.Request) { r.ContentLength = maxObjectSize + 1 }, 400, "EntityTooLarge"},
		{"short body", "PUT", "/photos/k", "hello", func(r *http.Request) { r.ContentLength = 10 }, 400, "IncompleteBody"},
		{"Content-MD5 not base64", "PUT", "/photos/k", "hello", withHeader("Content-MD5", "abc"), 400, "InvalidDigest"},
		{"Content-MD5 mismatch", "PUT", "/photos/k", "hello", withHeader("Content-MD5", base64.StdEncoding.EncodeToString(other[:])), 400, "BadDigest"},
		{"metadata too large", "PUT", "/photos/k", "hello", withHeader("x-amz-meta-big", strings.Repeat("a", 2048)), 400, "MetadataTooLarge"},
		{"get missing key", "GET", "/photos/nope", "", nil, 404, "NoSuchKey"},
		{"get missing bucket", "GET", "/nope/k", "", nil, 404, "NoSuchBucket"},
		{"post", "POST", "/photos/k", "", nil, 405, "MethodNotAllowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			if tt.edit != nil {
				tt.edit(r)
			}
			rec := send(h, r)
			var e errorBody
			if err := xml.Unmarshal(rec.Body.Bytes(), &e); err != nil || rec.Code != tt.wantStatus || e.Code != tt.wantCode {
				t.Fatalf("got %d %q (%v), want %d %s", rec.Code, e.Code, err, tt.wantStatus, tt.wantCode)
			}
		})
	}
	wantFiles(t, filepath.Join(dir, "tmp"), 0, "a rejected PUT leaves no temp file")
	wantFiles(t, filepath.Join(dir, "blobs"), 0, "a rejected PUT leaves no blob")
}

func TestPutGetObject(t *testing.T) {
	h, _ := newBucket(t)
	sum := md5.Sum([]byte("hello world"))
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	r := httptest.NewRequest(http.MethodPut, "/photos/2024/cat.txt", strings.NewReader("hello world"))
	stored := map[string]string{"Content-Type": "text/plain", "X-Amz-Meta-Color": "blue", "Cache-Control": "max-age=60",
		"Content-Disposition": "attachment", "Content-Encoding": "gzip", "Content-Language": "en", "Expires": "0"}
	for k, v := range stored {
		r.Header.Set(k, v)
	}
	r.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(sum[:]))
	if rec := send(h, r); rec.Code != http.StatusOK || rec.Header().Get("ETag") != etag {
		t.Fatalf("PUT: got %d ETag %q %s, want 200 %s", rec.Code, rec.Header().Get("ETag"), rec.Body, etag)
	}

	tests := []struct {
		name, method, rng    string
		wantStatus           int
		wantBody, wantLength string
	}{
		{"get", "GET", "", 200, "hello world", "11"},
		{"head", "HEAD", "", 200, "", "11"},
		{"range", "GET", "bytes=0-4", 206, "hello", "5"},
		{"two ranges get the whole object", "GET", "bytes=0-1,3-4", 200, "hello world", "11"},
		{"an unknown range unit gets the whole object", "GET", "items=0-1", 200, "hello world", "11"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, "/photos/2024/cat.txt", nil)
			if tt.rng != "" {
				r.Header.Set("Range", tt.rng)
			}
			rec := send(h, r)
			if rec.Code != tt.wantStatus || rec.Body.String() != tt.wantBody {
				t.Fatalf("got %d %q, want %d %q", rec.Code, rec.Body, tt.wantStatus, tt.wantBody)
			}
			want := maps.Clone(stored)
			maps.Copy(want, map[string]string{"ETag": etag, "Accept-Ranges": "bytes", "Content-Length": tt.wantLength})
			for k, v := range want {
				if got := rec.Header().Get(k); got != v {
					t.Errorf("%s: got %q, want %q", k, got, v)
				}
			}
			if rec.Header().Get("Last-Modified") == "" {
				t.Error("no Last-Modified")
			}
		})
	}
}

func TestGetConditions(t *testing.T) {
	h, _ := newBucket(t)
	r := httptest.NewRequest(http.MethodPut, "/photos/k", strings.NewReader("hello"))
	r.Header.Set("Content-Encoding", "gzip")
	send(h, r)
	put(h, "/photos/empty", "")
	past, other := map[string]string{"Range": "bytes=50-60"}, map[string]string{"If-Match": `"other"`}
	for _, st := range []headerStep{
		{step{"range past the end", "GET", "/photos/k", "", 416, "InvalidRange"}, past},
		{step{"range past the end, HEAD", "HEAD", "/photos/k", "", 416, ""}, past},
		{step{"range of an empty object", "GET", "/photos/empty", "", 416, "InvalidRange"}, map[string]string{"Range": "bytes=0-4"}},
		{step{"another If-Match", "GET", "/photos/k", "", 412, "PreconditionFailed"}, other},
		{step{"the same If-None-Match", "GET", "/photos/k", "", 304, ""}, map[string]string{"If-None-Match": `"` + etagOf("hello") + `"`}},
	} {
		st.run(t, h, st.header)
	}
	r = httptest.NewRequest(http.MethodGet, "/photos/k", nil)
	r.Header.Set("If-Match", other["If-Match"])
	if got := send(h, r).Header(); got.Get("Content-Encoding") != "" || got.Get("ETag") != "" || got.Get("x-amz-request-id") == "" {
		t.Errorf("a 412 has headers of the object, or no request ID: %v", got)
	}
}

func TestOverwriteAndDefaultType(t *testing.T) {
	h, _ := newBucket(t)
	for _, body := range []string{"one", "two"} {
		if rec := put(h, "/photos/k", body); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s: got %d %s", body, rec.Code, rec.Body)
		}
		rec := do(h, http.MethodGet, "/photos/k")
		if rec.Body.String() != body || rec.Header().Get("Content-Type") != defaultType {
			t.Fatalf("got %q %q, want %q %q", rec.Body, rec.Header().Get("Content-Type"), body, defaultType)
		}
	}
}

func TestDeleteObject(t *testing.T) {
	h, _ := newBucket(t)
	runSteps(t, h, []step{
		{"put", "PUT", "/photos/k", "hello", 200, ""},
		{"delete", "DELETE", "/photos/k", "", 204, ""},
		{"get after delete", "GET", "/photos/k", "", 404, "NoSuchKey"},
		{"delete again", "DELETE", "/photos/k", "", 204, ""},
		{"delete a key never stored", "DELETE", "/photos/never", "", 204, ""},
		{"missing bucket", "DELETE", "/nope/k", "", 404, "NoSuchBucket"},
		{"put after delete", "PUT", "/photos/k", "back", 200, ""},
		{"get after put", "GET", "/photos/k", "", 200, ""},
	})
}

func TestConditionalDelete(t *testing.T) {
	h, dir := newBucket(t)
	tag := func(body string) map[string]string { return map[string]string{"If-Match": `"` + etagOf(body) + `"`} }
	exists := map[string]string{"If-Match": "*"}
	put(h, "/photos/k", "one")
	for _, st := range []headerStep{
		{step{"another ETag", "DELETE", "/photos/k", "", 412, "PreconditionFailed"}, tag("two")},
		{step{"the object stays", "GET", "/photos/k", "", 200, ""}, nil},
		{step{"the ETag", "DELETE", "/photos/k", "", 204, ""}, tag("one")},
		{step{"a missing key", "DELETE", "/photos/k", "", 404, "NoSuchKey"}, exists},
	} {
		st.run(t, h, st.header)
	}
	setVersioning(t, h, versioningEnabled)
	id := putVersion(t, h, "/photos/k", "one")
	putVersion(t, h, "/photos/k", "two")
	for _, st := range []headerStep{
		{step{"S3 compares with the latest version, also for an old one", "DELETE", "/photos/k?versionId=" + id, "", 412, "PreconditionFailed"}, tag("one")},
		{step{"any object", "DELETE", "/photos/k", "", 204, ""}, exists},
		{step{"the latest is a delete marker", "DELETE", "/photos/k", "", 412, "PreconditionFailed"}, exists},
	} {
		st.run(t, h, st.header)
	}
	checkRefs(t, dir)
}

func TestKeysRoundTrip(t *testing.T) {
	h, _ := newBucket(t)
	tests := []struct{ name, put, get string }{
		{"double slash", "/photos/a//b", "/photos/a//b"},
		{"escaped slash is a slash", "/photos/c%2Fd", "/photos/c/d"},
		{"space", "/photos/a%20b", "/photos/a%20b"},
		{"plus is not a space", "/photos/a+b", "/photos/a+b"},
		{"dot dot", "/photos/x/../y", "/photos/x/../y"},
		{"unicode", "/photos/caf%C3%A9", "/photos/caf%C3%A9"},
		{"tab", "/photos/a%09b", "/photos/a%09b"},
	}
	for _, tt := range tests {
		if rec := put(h, tt.put, tt.name); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s: got %d %s", tt.put, rec.Code, rec.Body)
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if rec := do(h, http.MethodGet, tt.get); rec.Code != http.StatusOK || rec.Body.String() != tt.name {
				t.Fatalf("GET %s: got %d %q, want %q", tt.get, rec.Code, rec.Body, tt.name)
			}
		})
	}
}
