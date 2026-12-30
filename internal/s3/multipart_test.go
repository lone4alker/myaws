package s3

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// newUpload starts an upload of path and returns its ID.
func newUpload(t *testing.T, h http.Handler, path string, edits ...func(*http.Request)) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path+"?uploads", nil)
	for _, e := range edits {
		e(r)
	}
	rec := send(h, r)
	var res initiateMultipartUploadResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); rec.Code != http.StatusOK || err != nil || res.UploadID == "" {
		t.Fatalf("POST %s?uploads: got %d %s (%v)", path, rec.Code, rec.Body, err)
	}
	return res.UploadID
}

func etagOf(body string) string {
	sum := md5.Sum([]byte(body))
	return hex.EncodeToString(sum[:])
}

// completeXML is a Complete body as an S3 client sends it: with the AWS namespace and quoted ETags.
func completeXML(parts ...completePart) string {
	var b strings.Builder
	b.WriteString(`<CompleteMultipartUpload xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	for _, p := range parts {
		fmt.Fprintf(&b, `<Part><PartNumber>%d</PartNumber><ETag>"%s"</ETag></Part>`, p.PartNumber, p.ETag)
	}
	b.WriteString(`</CompleteMultipartUpload>`)
	return b.String()
}

func TestMultipart(t *testing.T) {
	h, dir := newBucket(t)
	id := newUpload(t, h, "/photos/big.bin", withHeader("Content-Type", "text/plain"), withHeader("x-amz-meta-color", "blue"))
	partPath := func(n int) string { return fmt.Sprintf("/photos/big.bin?partNumber=%d&uploadId=%s", n, id) }
	one, two := strings.Repeat("a", minPartSize), "end"
	for _, p := range []struct {
		n    int
		body string
	}{{1, strings.Repeat("x", minPartSize)}, {2, two}, {1, one}} { // part 1 again replaces it
		if rec := put(h, partPath(p.n), p.body); rec.Code != http.StatusOK || rec.Header().Get("ETag") != `"`+etagOf(p.body)+`"` {
			t.Fatalf("part %d: got %d ETag %q %s", p.n, rec.Code, rec.Header().Get("ETag"), rec.Body)
		}
		checkRefs(t, dir)
	}
	if got := files(t, filepath.Join(dir, "blobs")); len(got) != 2 {
		t.Fatalf("got blobs %v, want 2: a part sent again frees the old one", got)
	}

	rec := do(h, http.MethodGet, "/photos/big.bin?uploadId="+id)
	var lp listPartsResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &lp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("ListParts: got %d %s (%v)", rec.Code, rec.Body, err)
	}
	if len(lp.Parts) != 2 || lp.Parts[0].PartNumber != 1 || lp.Parts[0].Size != minPartSize || lp.Parts[0].ETag != `"`+etagOf(one)+`"` ||
		lp.Parts[1].PartNumber != 2 || lp.Parts[1].Size != 3 || lp.UploadID != id {
		t.Fatalf("ListParts: got %+v", lp)
	}

	rec = send(h, httptest.NewRequest(http.MethodPost, "/photos/big.bin?uploadId="+id,
		strings.NewReader(completeXML(completePart{1, etagOf(one)}, completePart{2, etagOf(two)}))))
	a, b := md5.Sum([]byte(one)), md5.Sum([]byte(two))
	want := fmt.Sprintf(`"%x-2"`, md5.Sum(append(a[:], b[:]...)))
	var res completeMultipartUploadResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.ETag != want {
		t.Fatalf("Complete: got %d %s (%v), want ETag %s", rec.Code, rec.Body, err, want)
	}
	checkRefs(t, dir)
	if got := files(t, filepath.Join(dir, "blobs")); len(got) != 1 {
		t.Fatalf("got blobs %v, want only the object: Complete frees the parts", got)
	}

	rec = do(h, http.MethodGet, "/photos/big.bin")
	if rec.Body.String() != one+two || rec.Header().Get("ETag") != want ||
		rec.Header().Get("Content-Type") != "text/plain" || rec.Header().Get("x-amz-meta-color") != "blue" {
		t.Fatalf("GET: got %d, %d bytes, headers %v", rec.Code, rec.Body.Len(), rec.Header())
	}
	runSteps(t, h, []step{
		{"part after complete", "PUT", partPath(3), "x", 404, "NoSuchUpload"},
		{"list after complete", "GET", "/photos/big.bin?uploadId=" + id, "", 404, "NoSuchUpload"},
	})
}

func TestMultipartErrors(t *testing.T) {
	h, dir := newBucket(t)
	id, other := newUpload(t, h, "/photos/k"), newUpload(t, h, "/photos/gone")
	path := "/photos/k?uploadId=" + id
	part := func(n string) string { return "/photos/k?partNumber=" + n + "&uploadId=" + id }
	cp := func(n int, body string) completePart { return completePart{n, etagOf(body)} }
	small, tail := "small", "tail"
	runSteps(t, h, []step{
		{"create in a missing bucket", "POST", "/nope/k?uploads", "", 404, "NoSuchBucket"},
		{"create with a long key", "POST", "/photos/" + strings.Repeat("a", 1025) + "?uploads", "", 400, "KeyTooLongError"},
		{"part number 0", "PUT", part("0"), "x", 400, "InvalidArgument"},
		{"part number 10001", "PUT", part("10001"), "x", 400, "InvalidArgument"},
		{"no part number", "PUT", path, "x", 400, "InvalidArgument"},
		{"unknown upload", "PUT", "/photos/k?partNumber=1&uploadId=nope", "x", 404, "NoSuchUpload"},
		{"upload of another key", "PUT", "/photos/other?partNumber=1&uploadId=" + id, "x", 404, "NoSuchUpload"},
		{"upload ID with a part key in it", "PUT", part("1") + "/00001", "x", 404, "NoSuchUpload"},
		{"part 1", "PUT", part("1"), small, 200, ""},
		{"part 2", "PUT", part("2"), tail, 200, ""},
		{"head", "HEAD", path, "", 405, ""},
		{"bad XML", "POST", path, "<Complete", 400, "MalformedXML"},
		{"no parts", "POST", path, completeXML(), 400, "MalformedXML"},
		{"parts out of order", "POST", path, completeXML(cp(2, tail), cp(1, small)), 400, "InvalidPartOrder"},
		{"part never sent", "POST", path, completeXML(cp(1, small), cp(3, tail)), 400, "InvalidPart"},
		{"wrong ETag", "POST", path, completeXML(cp(1, tail)), 400, "InvalidPart"},
		{"small part before the last", "POST", path, completeXML(cp(1, small), cp(2, tail)), 400, "EntityTooSmall"},
		{"failed completes make no object", "GET", "/photos/k", "", 404, "NoSuchKey"},
		{"only the last part may be small", "POST", path, completeXML(cp(2, tail)), 200, ""},
		{"complete again", "POST", path, completeXML(cp(2, tail)), 404, "NoSuchUpload"},
		{"abort after complete", "DELETE", path, "", 404, "NoSuchUpload"},
		{"part of the other upload", "PUT", "/photos/gone?partNumber=1&uploadId=" + other, small, 200, ""},
		{"abort", "DELETE", "/photos/gone?uploadId=" + other, "", 204, ""},
		{"abort again", "DELETE", "/photos/gone?uploadId=" + other, "", 404, "NoSuchUpload"},
		{"list after abort", "GET", "/photos/gone?uploadId=" + other, "", 404, "NoSuchUpload"},
	})
	if rec := do(h, http.MethodGet, "/photos/k"); rec.Body.String() != tail {
		t.Fatalf("GET /photos/k: got %d %q, want %q", rec.Code, rec.Body, tail)
	}
	checkRefs(t, dir)
	if got := files(t, filepath.Join(dir, "blobs")); len(got) != 1 {
		t.Fatalf("got blobs %v, want only the object: Complete drops part 1, and Abort frees its part", got)
	}
}

func TestDeleteBucketDropsUploads(t *testing.T) {
	h, dir := newBucket(t)
	do(h, http.MethodPut, "/photos2")
	id, id2 := newUpload(t, h, "/photos/k"), newUpload(t, h, "/photos2/k")
	runSteps(t, h, []step{
		{"part in photos", "PUT", "/photos/k?partNumber=1&uploadId=" + id, "one", 200, ""},
		{"part in photos2", "PUT", "/photos2/k?partNumber=1&uploadId=" + id2, "two", 200, ""},
		{"an upload does not make a bucket full", "DELETE", "/photos", "", 204, ""},
		{"create photos again", "PUT", "/photos", "", 200, ""},
		{"the upload went with the bucket", "GET", "/photos/k?uploadId=" + id, "", 404, "NoSuchUpload"},
		{"photos2 keeps its upload", "GET", "/photos2/k?uploadId=" + id2, "", 200, ""},
	})
	checkRefs(t, dir)
	if got := files(t, filepath.Join(dir, "blobs")); len(got) != 1 {
		t.Fatalf("got blobs %v, want only the part in photos2", got)
	}
}
