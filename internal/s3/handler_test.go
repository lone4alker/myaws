package s3

import (
	"encoding/xml"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

func TestNotImplemented(t *testing.T) {
	tests := []struct {
		method, path string
		wantBody     bool
	}{
		{http.MethodGet, "/photos", true},
		{http.MethodPost, "/photos?uploads", true},
		{http.MethodPut, "/photos/k?tagging", true},
		{http.MethodHead, "/photos/k?acl", false},
	}
	h := New(t.TempDir(), slog.New(slog.DiscardHandler))
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			rec := do(h, tt.method, tt.path)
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
