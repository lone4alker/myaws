package s3

import (
	"crypto/md5"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// headerStep is a step with request headers.
type headerStep struct {
	step
	header map[string]string
}

func TestCopyObject(t *testing.T) {
	h, dir := newBucket(t)
	do(h, http.MethodPut, "/photos2")
	r := httptest.NewRequest(http.MethodPut, "/photos/a%20b", strings.NewReader("hello"))
	r.Header.Set("Content-Type", "text/plain")
	r.Header.Set("x-amz-meta-color", "blue")
	r.Header.Set("Cache-Control", "max-age=60")
	if rec := send(h, r); rec.Code != http.StatusOK {
		t.Fatalf("PUT: got %d %s", rec.Code, rec.Body)
	}
	for _, st := range []headerStep{
		{step{"copy", "PUT", "/photos/b", "", 200, ""}, map[string]string{copySource: "photos/a%20b"}},
		{step{"copy keeps the headers of the source", "PUT", "/photos/kept", "", 200, ""}, map[string]string{copySource: "photos/b", "Cache-Control": "no-store"}},
		{step{"copy to another bucket with new metadata", "PUT", "/photos2/c", "", 200, ""}, map[string]string{copySource: "/photos/a%20b",
			"x-amz-metadata-directive": "REPLACE", "Content-Type": "image/png", "x-amz-meta-size": "big", "Cache-Control": "no-cache"}},
		{step{"copy onto itself", "PUT", "/photos/b", "", 400, "InvalidRequest"}, map[string]string{copySource: "photos/b"}},
		{step{"copy onto itself with new metadata", "PUT", "/photos/b", "", 200, ""}, map[string]string{copySource: "photos/b",
			"x-amz-metadata-directive": "REPLACE", "x-amz-meta-color": "red"}},
		{step{"missing source key", "PUT", "/photos/d", "", 404, "NoSuchKey"}, map[string]string{copySource: "photos/nope"}},
		{step{"missing source bucket", "PUT", "/photos/d", "", 404, "NoSuchBucket"}, map[string]string{copySource: "nope/a"}},
		{step{"missing destination bucket", "PUT", "/nope/d", "", 404, "NoSuchBucket"}, map[string]string{copySource: "photos/b"}},
		{step{"source with no key", "PUT", "/photos/d", "", 400, "InvalidArgument"}, map[string]string{copySource: "photos"}},
		{step{"source with a bad version ID", "PUT", "/photos/d", "", 400, "InvalidArgument"}, map[string]string{copySource: "photos/b?versionId=xyz"}},
		{step{"source with another query", "PUT", "/photos/d", "", 400, "InvalidArgument"}, map[string]string{copySource: "photos/b?acl"}},
		{step{"unknown directive", "PUT", "/photos/d", "", 400, "InvalidArgument"}, map[string]string{copySource: "photos/b",
			"x-amz-metadata-directive": "MOVE"}},
		{step{"UploadPartCopy", "PUT", "/photos/k?partNumber=1&uploadId=x", "", 501, "NotImplemented"}, map[string]string{copySource: "photos/b"}},
	} {
		st.run(t, h, st.header)
	}
	checkRefs(t, dir)
	wantFiles(t, filepath.Join(dir, "blobs"), 1, "four rows use one blob, because a copy moves no bytes")

	for _, tt := range []struct{ path, typ, color, size, cache string }{
		{"/photos/b", defaultType, "red", "", ""}, // REPLACE with no Content-Type gets the default
		{"/photos/kept", "text/plain", "blue", "", "max-age=60"},
		{"/photos2/c", "image/png", "", "big", "no-cache"},
	} {
		rec := do(h, http.MethodGet, tt.path)
		got := []string{rec.Body.String(), rec.Header().Get("ETag"), rec.Header().Get("Content-Type"),
			rec.Header().Get("x-amz-meta-color"), rec.Header().Get("x-amz-meta-size"), rec.Header().Get("Cache-Control")}
		want := []string{"hello", `"` + etagOf("hello") + `"`, tt.typ, tt.color, tt.size, tt.cache}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("GET %s: got %q, want %q", tt.path, got, want)
		}
	}

	step{"overwrite b", "PUT", "/photos/b", "other", 200, ""}.run(t, h, nil)
	step{"a copy over b frees its old blob", "PUT", "/photos/b", "", 200, ""}.run(t, h, map[string]string{copySource: "photos2/c"})
	checkRefs(t, dir)
	runSteps(t, h, []step{
		{"delete the source", "DELETE", "/photos/a%20b", "", 204, ""},
		{"the copy keeps the blob", "GET", "/photos/b", "", 200, ""},
		{"delete a copy", "DELETE", "/photos/b", "", 204, ""},
		{"delete another copy", "DELETE", "/photos/kept", "", 204, ""},
		{"delete the last copy", "DELETE", "/photos2/c", "", 204, ""},
	})
	checkRefs(t, dir)
	wantFiles(t, filepath.Join(dir, "blobs"), 0, "the last row is gone")
}

func TestConditionalWrites(t *testing.T) {
	h, dir := newBucket(t)
	put(h, "/photos/src", "src")
	id := newUpload(t, h, "/photos/k")
	absent := map[string]string{"If-None-Match": "*"}
	tag := func(body string) string { return `"` + etagOf(body) + `"` }
	sum := md5.Sum([]byte("three"))
	for _, st := range []headerStep{
		{step{"put if absent", "PUT", "/photos/k", "one", 200, ""}, absent},
		{step{"put if absent again", "PUT", "/photos/k", "two", 412, "PreconditionFailed"}, absent},
		{step{"If-None-Match with an ETag", "PUT", "/photos/k", "two", 501, "NotImplemented"}, map[string]string{"If-None-Match": tag("one")}},
		{step{"If-Match with another ETag", "PUT", "/photos/k", "two", 412, "PreconditionFailed"}, map[string]string{"If-Match": tag("other")}},
		{step{"If-Match on a missing key", "PUT", "/photos/nope", "two", 404, "NoSuchKey"}, map[string]string{"If-Match": tag("one")}},
		{step{"copy if absent onto a key that exists", "PUT", "/photos/k", "", 412, "PreconditionFailed"},
			map[string]string{copySource: "photos/src", "If-None-Match": "*"}},
		{step{"copy if absent onto a new key", "PUT", "/photos/new", "", 200, ""}, map[string]string{copySource: "photos/src", "If-None-Match": "*"}},
		{step{"part", "PUT", "/photos/k?partNumber=1&uploadId=" + id, "three", 200, ""}, nil},
		{step{"complete if absent onto a key that exists", "POST", "/photos/k?uploadId=" + id,
			completeXML(completePart{1, etagOf("three")}), 412, "PreconditionFailed"}, absent},
		{step{"the upload stays after a 412", "GET", "/photos/k?uploadId=" + id, "", 200, ""}, nil},
		{step{"If-Match with the ETag", "PUT", "/photos/k", "two", 200, ""}, map[string]string{"If-Match": tag("one")}},
		{step{"complete with If-Match", "POST", "/photos/k?uploadId=" + id,
			completeXML(completePart{1, etagOf("three")}), 200, ""}, map[string]string{"If-Match": tag("two")}},
	} {
		st.run(t, h, st.header)
	}
	rec := do(h, http.MethodGet, "/photos/k")
	if want := fmt.Sprintf(`"%x-1"`, md5.Sum(sum[:])); rec.Body.String() != "three" || rec.Header().Get("ETag") != want {
		t.Fatalf("GET /photos/k: got %q ETag %s, want %q ETag %s", rec.Body, rec.Header().Get("ETag"), "three", want)
	}
	checkRefs(t, dir)
}

// TestConditionInCommit checks that the commit checks the condition again: another PUT
// can store the key after the early check, while the body arrives.
func TestConditionInCommit(t *testing.T) {
	h, dir := newBucket(t)
	pr, pw := io.Pipe()
	r := httptest.NewRequest(http.MethodPut, "/photos/k", pr)
	r.ContentLength = 1
	r.Header.Set("If-None-Match", "*")
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- send(h, r) }()
	if _, err := pw.Write([]byte("x")); err != nil { // returns when the PUT reads its body, after the early check
		t.Fatal(err)
	}
	if rec := put(h, "/photos/k", "won"); rec.Code != http.StatusOK {
		t.Fatalf("the other PUT: got %d %s", rec.Code, rec.Body)
	}
	pw.Close()
	if rec := <-done; rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("PUT if absent: got %d %s, want 412", rec.Code, rec.Body)
	}
	if rec := do(h, http.MethodGet, "/photos/k"); rec.Body.String() != "won" {
		t.Fatalf("GET: got %q, want the bytes of the PUT that won", rec.Body)
	}
	checkRefs(t, dir)
}
