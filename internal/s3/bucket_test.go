package s3

import (
	"encoding/xml"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func do(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestBuckets(t *testing.T) {
	h := New(t.TempDir(), slog.New(slog.DiscardHandler))
	steps := []struct {
		name, method, path string
		wantStatus         int
		wantCode           string
	}{
		{"head on a new database", "HEAD", "/photos", 404, ""},
		{"create", "PUT", "/photos", 200, ""},
		{"create again", "PUT", "/photos", 409, "BucketAlreadyOwnedByYou"},
		{"bad name", "PUT", "/Bad_Name", 400, "InvalidBucketName"},
		{"head", "HEAD", "/photos", 200, ""},
		{"delete missing", "DELETE", "/nope", 404, "NoSuchBucket"},
		{"method not allowed", "POST", "/", 405, "MethodNotAllowed"},
		{"subresource", "PUT", "/books?acl", 501, "NotImplemented"},
		{"delete", "DELETE", "/photos", 204, ""},
		{"head after delete", "HEAD", "/photos", 404, ""},
		{"create after delete", "PUT", "/photos", 200, ""},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			rec := do(h, st.method, st.path)
			if rec.Code != st.wantStatus {
				t.Fatalf("got %d %s, want %d", rec.Code, rec.Body, st.wantStatus)
			}
			if st.method == "HEAD" && rec.Body.Len() != 0 {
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
}

func TestListBuckets(t *testing.T) {
	h := New(t.TempDir(), slog.New(slog.DiscardHandler))
	if rec := do(h, "GET", "/"); rec.Code != 200 {
		t.Fatalf("list on a new database: got %d %s", rec.Code, rec.Body)
	}
	for _, b := range []string{"photos", "books"} {
		if rec := do(h, "PUT", "/"+b); rec.Code != 200 {
			t.Fatalf("PUT /%s: got %d %s", b, rec.Code, rec.Body)
		}
	}
	rec := do(h, "GET", "/")
	var res listAllMyBucketsResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("%v\n%s", err, rec.Body)
	}
	var names []string
	for _, b := range res.Buckets {
		names = append(names, b.Name)
		if _, err := time.Parse(timeFormat, b.CreationDate); err != nil {
			t.Fatalf("bucket %s: %v", b.Name, err)
		}
	}
	if want := []string{"books", "photos"}; !slices.Equal(names, want) {
		t.Fatalf("got %v, want %v (sorted)", names, want)
	}
}
