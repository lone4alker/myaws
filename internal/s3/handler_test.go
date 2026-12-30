package s3

import (
	"encoding/xml"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSplitPath(t *testing.T) {
	tests := []struct {
		name, path, bucket, key string
	}{
		{"service root", "/", "", ""},
		{"bucket", "/b", "b", ""},
		{"bucket with slash", "/b/", "b", ""},
		{"key", "/b/k", "b", "k"},
		{"slashes in key", "/b/2024/cat.jpg", "b", "2024/cat.jpg"},
		{"double slash", "/b/a//c", "b", "a//c"},
		{"escaped slash", "/b/a%2Fc", "b", "a/c"},
		{"escaped slash in bucket", "/b%2Fx/k", "b/x", "k"},
		{"plus is a plus", "/b/a+b", "b", "a+b"},
		{"escaped space", "/b/a%20b", "b", "a b"},
		{"dot segments", "/b/a/../c", "b", "a/../c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tt.path, nil)
			bucket, key, err := splitPath(r.URL.EscapedPath())
			if err != nil || bucket != tt.bucket || key != tt.key {
				t.Fatalf("splitPath(%q) = %q, %q, %v; want %q, %q", tt.path, bucket, key, err, tt.bucket, tt.key)
			}
		})
	}
	if _, _, err := splitPath("/b/%zz"); err == nil {
		t.Fatal("splitPath accepted a bad escape")
	}
}

// TestAllow sends each method to each kind of resource: a 405 must name the methods that get another status.
func TestAllow(t *testing.T) {
	h, _ := newBucket(t)
	for _, path := range []string{"/", "/photos", "/photos/k", "/photos?versioning", "/photos/k?uploadId=x", "/photos/k?versionId=null"} {
		var allow string
		var works []string
		for _, m := range []string{"DELETE", "GET", "HEAD", "POST", "PUT"} {
			if rec := do(h, m, path); rec.Code == http.StatusMethodNotAllowed {
				allow = rec.Header().Get("Allow")
			} else {
				works = append(works, m)
			}
		}
		if want := strings.Join(works, ", "); allow != want {
			t.Errorf("%s: got Allow %q, want %q", path, allow, want)
		}
	}
}

func TestNotImplemented(t *testing.T) {
	tests := []struct {
		method, path, header string
		wantBody             bool
	}{
		{http.MethodGet, "/photos", "", true},
		{http.MethodPost, "/photos?uploads", "", true},
		{http.MethodPut, "/photos/k?tagging", "", true},
		{http.MethodHead, "/photos/k?acl", "", false},
		{http.MethodPut, "/photos/k", "x-amz-content-sha256", true}, // an aws-chunked body has its own framing
		{http.MethodPut, "/photos/k", "x-amz-checksum-crc32", true},
		{http.MethodPut, "/photos/k", "x-amz-server-side-encryption", true},
		{http.MethodPut, "/photos/k", "x-amz-copy-source-if-match", true},
	}
	h := New(t.TempDir(), slog.New(slog.DiscardHandler))
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path+" "+tt.header, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.header != "" {
				r.Header.Set(tt.header, "x")
			}
			rec := send(h, r)
			id := rec.Header().Get("x-amz-request-id")
			if rec.Code != http.StatusNotImplemented || id == "" {
				t.Fatalf("got %d with request ID %q, want 501 with an ID", rec.Code, id)
			}
			if !tt.wantBody {
				if rec.Body.Len() != 0 {
					t.Fatalf("HEAD has a body: %q", rec.Body)
				}
				return
			}
			var got errorBody
			if err := xml.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("body is not XML: %v\n%s", err, rec.Body)
			}
			if got.Code != "NotImplemented" || got.RequestID != id {
				t.Fatalf("got code %q, request ID %q; want NotImplemented, %q", got.Code, got.RequestID, id)
			}
		})
	}
}
