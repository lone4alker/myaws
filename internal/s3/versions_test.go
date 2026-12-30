package s3

import (
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func setVersioning(t *testing.T, h http.Handler, status string) {
	t.Helper()
	body := `<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>` + status + `</Status></VersioningConfiguration>`
	if rec := send(h, httptest.NewRequest(http.MethodPut, "/photos?versioning", strings.NewReader(body))); rec.Code != http.StatusOK {
		t.Fatalf("PUT ?versioning %s: got %d %s", status, rec.Code, rec.Body)
	}
}

// putVersion puts body at path and returns the version ID of the new version.
func putVersion(t *testing.T, h http.Handler, path, body string) string {
	t.Helper()
	rec := put(h, path, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT %s: got %d %s", path, rec.Code, rec.Body)
	}
	return rec.Header().Get(versionHeader)
}

// wantGet checks the status, the body of a 200, and the version and marker headers of a GET.
func wantGet(t *testing.T, h http.Handler, path string, status int, body, version string, marker bool) {
	t.Helper()
	rec := do(h, http.MethodGet, path)
	switch {
	case rec.Code != status:
		t.Fatalf("GET %s: got %d %s, want %d", path, rec.Code, rec.Body, status)
	case status == http.StatusOK && rec.Body.String() != body:
		t.Fatalf("GET %s: got %q, want %q", path, rec.Body, body)
	case rec.Header().Get(versionHeader) != version:
		t.Fatalf("GET %s: got version %q, want %q", path, rec.Header().Get(versionHeader), version)
	case (rec.Header().Get(markerHeader) == "true") != marker:
		t.Fatalf("GET %s: got %s %q, want %v", path, markerHeader, rec.Header().Get(markerHeader), marker)
	}
}

type versionsPage struct {
	NextKeyMarker, NextVersionIdMarker string
	IsTruncated                        bool
	Name, Prefix, Delimiter            string // so that ",any" gets only the entries
	KeyMarker, VersionIdMarker         string
	MaxKeys                            int
	Entries                            []struct {
		XMLName        xml.Name
		Key, VersionId string
		IsLatest       bool
	} `xml:",any"`
	CommonPrefixes []prefixXML
}

func listVersionsPage(t *testing.T, h http.Handler, query string) versionsPage {
	t.Helper()
	return getXML[versionsPage](t, h, "/photos?versions&"+query)
}

// lines is the page as "key id", with " marker" and " latest" where they apply, then "PRE prefix".
func (p versionsPage) lines() []string {
	var out []string
	for _, e := range p.Entries {
		s := e.Key + " " + e.VersionId
		if e.XMLName.Local == "DeleteMarker" {
			s += " marker"
		}
		if e.IsLatest {
			s += " latest"
		}
		out = append(out, s)
	}
	for _, c := range p.CommonPrefixes {
		out = append(out, "PRE "+c.Prefix)
	}
	return out
}

// listVersionsAll follows the next markers with pages of n entries.
func listVersionsAll(t *testing.T, h http.Handler, query string, n int) []string {
	t.Helper()
	var out []string
	km, vm := "", ""
	for range 100 {
		q := fmt.Sprintf("%s&max-keys=%d&key-marker=%s&version-id-marker=%s", query, n, url.QueryEscape(km), url.QueryEscape(vm))
		p := listVersionsPage(t, h, q)
		if got := p.lines(); len(got) > n {
			t.Fatalf("%q: a page of %d has %v", q, n, got)
		}
		out = append(out, p.lines()...)
		if !p.IsTruncated {
			return out
		}
		km, vm = p.NextKeyMarker, p.NextVersionIdMarker
	}
	t.Fatal("more than 100 pages")
	return nil
}

// checkLatest checks the version rules: tableObjects has the newest version of a key unless a delete marker is newer,
// each row sits at the place of its sequence, and a key has one null version at most.
func checkLatest(t *testing.T, dir string) {
	t.Helper()
	m := meta{path: filepath.Join(dir, "meta.db"), timeout: 5 * time.Second}
	err := m.view(t.Context(), func(tx *bolt.Tx) error {
		newest, nulls := map[string]objectRow{}, map[string]int{}
		if err := tx.Bucket(tableVersions).ForEach(func(k, v []byte) error {
			row, err := decodeRow(v)
			key := string(k[:len(k)-9])
			if ^binary.BigEndian.Uint64(k[len(k)-8:]) != row.Seq {
				t.Errorf("%q: the row has sequence %d at another place", key, row.Seq)
			}
			if _, ok := newest[key]; !ok {
				newest[key] = row
			}
			if row.Version == "" {
				nulls[key]++
			}
			return err
		}); err != nil {
			return err
		}
		if err := tx.Bucket(tableObjects).ForEach(func(k, v []byte) error {
			row, err := decodeRow(v)
			key := string(k)
			if old, ok := newest[key]; ok && old.Seq >= row.Seq || row.Marker {
				t.Errorf("%q: the latest object %+v is not newer than the old version %+v", key, row, old)
			}
			if row.Version == "" {
				nulls[key]++
			}
			delete(newest, key)
			return err
		}); err != nil {
			return err
		}
		for key, row := range newest {
			if !row.Marker {
				t.Errorf("%q: the newest version is an old object, but tableObjects has no row", key)
			}
		}
		for key, n := range nulls {
			if n > 1 {
				t.Errorf("%q: %d null versions", key, n)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestVersioningConfig(t *testing.T) {
	h, _ := newBucket(t)
	config := func(status string) string {
		return `<VersioningConfiguration><Status>` + status + `</Status></VersioningConfiguration>`
	}
	runSteps(t, h, []step{
		{"bad status", "PUT", "/photos?versioning", config("On"), 400, "MalformedXML"},
		{"no status", "PUT", "/photos?versioning", "<VersioningConfiguration/>", 400, "MalformedXML"},
		{"not XML", "PUT", "/photos?versioning", "Enabled", 400, "MalformedXML"},
		{"other element", "PUT", "/photos?versioning", "<Foo><Status>Enabled</Status></Foo>", 400, "MalformedXML"},
		{"missing bucket", "PUT", "/nope?versioning", config("Enabled"), 404, "NoSuchBucket"},
		{"get of a missing bucket", "GET", "/nope?versioning", "", 404, "NoSuchBucket"},
		{"delete", "DELETE", "/photos?versioning", "", 405, "MethodNotAllowed"},
	})
	for _, status := range []string{"", versioningEnabled, versioningSuspended, versioningEnabled} {
		if status != "" {
			setVersioning(t, h, status)
		}
		cfg := getXML[versioningConfiguration](t, h, "/photos?versioning")
		if cfg.Status != status || cfg.XMLName.Space != "urn:myaws:s3" {
			t.Fatalf("after %q: got %+v", status, cfg)
		}
	}
}

func TestVersions(t *testing.T) {
	h, dir := newBucket(t)
	if put(h, "/photos/a", "old").Header().Get(versionHeader) != "" {
		t.Fatal("a bucket that never had versioning sends a version ID")
	}
	setVersioning(t, h, versioningEnabled)
	v1, v2 := putVersion(t, h, "/photos/a", "one"), putVersion(t, h, "/photos/a", "two")
	if v1 == "" || v1 == nullVersion || v1 == v2 {
		t.Fatalf("version IDs %q and %q", v1, v2)
	}
	checkRefs(t, dir)
	wantGet(t, h, "/photos/a", 200, "two", v2, false)
	wantGet(t, h, "/photos/a?versionId="+v1, 200, "one", v1, false)
	wantGet(t, h, "/photos/a?versionId=null", 200, "old", nullVersion, false)
	if rec := do(h, http.MethodHead, "/photos/a?versionId="+v1); rec.Code != 200 || rec.Header().Get("Content-Length") != "3" {
		t.Fatalf("HEAD of v1: got %d, Content-Length %q", rec.Code, rec.Header().Get("Content-Length"))
	}

	rec := do(h, http.MethodDelete, "/photos/a")
	m := rec.Header().Get(versionHeader)
	if rec.Code != 204 || rec.Header().Get(markerHeader) != "true" || m == "" || m == v2 {
		t.Fatalf("DELETE: got %d, marker %q, version %q", rec.Code, rec.Header().Get(markerHeader), m)
	}
	checkRefs(t, dir)
	wantGet(t, h, "/photos/a", 404, "", m, true)
	wantGet(t, h, "/photos/a?versionId="+m, 405, "", m, true)
	wantGet(t, h, "/photos/a?versionId="+v2, 200, "two", v2, false)
	if rec := do(h, http.MethodHead, "/photos/a"); rec.Code != 404 || rec.Header().Get(markerHeader) != "true" {
		t.Fatalf("HEAD after DELETE: got %d, marker %q", rec.Code, rec.Header().Get(markerHeader))
	}
	if rec := do(h, http.MethodGet, "/photos/a?versionId="+m); rec.Header().Get("Last-Modified") == "" {
		t.Fatal("a GET of a delete marker has no Last-Modified")
	}
	if got := list(t, h, "").Contents; len(got) != 0 {
		t.Fatalf("ListObjectsV2 shows a deleted key: %v", got)
	}
	if rec := do(h, http.MethodDelete, "/photos"); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE of a bucket with old versions: got %d", rec.Code)
	}
	want := []string{"a " + m + " marker latest", "a " + v2, "a " + v1, "a null"}
	if got := listVersionsPage(t, h, "").lines(); !slices.Equal(got, want) {
		t.Fatalf("versions: got %v, want %v", got, want)
	}

	if rec := do(h, http.MethodDelete, "/photos/a?versionId="+m); rec.Code != 204 || rec.Header().Get(markerHeader) != "true" ||
		rec.Header().Get(versionHeader) != m {
		t.Fatalf("DELETE of the marker: got %d, headers %v", rec.Code, rec.Header())
	}
	wantGet(t, h, "/photos/a", 200, "two", v2, false) // the marker is gone, so v2 is the latest again
	do(h, http.MethodDelete, "/photos/a?versionId="+v2)
	wantGet(t, h, "/photos/a", 200, "one", v1, false) // the next old version becomes the latest
	checkRefs(t, dir)
	if got := listVersionsPage(t, h, "").lines(); !slices.Equal(got, []string{"a " + v1 + " latest", "a null"}) {
		t.Fatalf("versions after the deletes: got %v", got)
	}

	do(h, http.MethodDelete, "/photos/a?versionId="+v1)
	do(h, http.MethodDelete, "/photos/a?versionId=null")
	wantGet(t, h, "/photos/a", 404, "", "", false)
	checkRefs(t, dir)
	wantFiles(t, filepath.Join(dir, "blobs"), 0, "all versions are gone")
	if rec := do(h, http.MethodDelete, "/photos"); rec.Code != 204 {
		t.Fatalf("DELETE of the empty bucket: got %d %s", rec.Code, rec.Body)
	}
}

func TestSuspended(t *testing.T) {
	h, dir := newBucket(t)
	setVersioning(t, h, versioningEnabled)
	v1 := putVersion(t, h, "/photos/a", "one")
	setVersioning(t, h, versioningSuspended)
	if id := putVersion(t, h, "/photos/a", "two"); id != nullVersion {
		t.Fatalf("PUT in a suspended bucket: version %q", id)
	}
	putVersion(t, h, "/photos/a", "three") // replaces the null version "two"
	checkRefs(t, dir)
	wantFiles(t, filepath.Join(dir, "blobs"), 2, "one for v1 and one for the null version")
	wantGet(t, h, "/photos/a", 200, "three", nullVersion, false)
	wantGet(t, h, "/photos/a?versionId="+v1, 200, "one", v1, false)
	// "three" took the third sequence, but it is the null version: that sequence is no version ID.
	wantGet(t, h, "/photos/a?versionId="+formatVersion(3), 404, "", "", false)

	rec := do(h, http.MethodDelete, "/photos/a")
	if rec.Header().Get(versionHeader) != nullVersion || rec.Header().Get(markerHeader) != "true" {
		t.Fatalf("DELETE in a suspended bucket: headers %v", rec.Header())
	}
	checkRefs(t, dir)
	wantGet(t, h, "/photos/a", 404, "", nullVersion, true)
	wantGet(t, h, "/photos/a?versionId=null", 405, "", nullVersion, true) // the marker replaced the null object
	if got := listVersionsPage(t, h, "").lines(); !slices.Equal(got, []string{"a null marker latest", "a " + v1}) {
		t.Fatalf("versions: got %v", got)
	}

	putVersion(t, h, "/photos/a", "four") // replaces the null marker
	checkRefs(t, dir)
	if got := listVersionsPage(t, h, "").lines(); !slices.Equal(got, []string{"a null latest", "a " + v1}) {
		t.Fatalf("versions after a PUT: got %v", got)
	}

	setVersioning(t, h, versioningEnabled)
	putVersion(t, h, "/photos/a", "five") // the null version "four" moves to tableVersions
	wantGet(t, h, "/photos/a?versionId=null", 200, "four", nullVersion, false)
	// "four" took the fifth sequence, but it is the null version: that sequence is no version ID.
	wantGet(t, h, "/photos/a?versionId="+formatVersion(5), 404, "", "", false)
	checkRefs(t, dir)
}

func TestVersionErrors(t *testing.T) {
	h, _ := newBucket(t)
	setVersioning(t, h, versioningEnabled)
	putVersion(t, h, "/photos/a", "one")
	runSteps(t, h, []step{
		{"not hex", "GET", "/photos/a?versionId=xyz", "", 400, "InvalidArgument"},
		{"empty", "GET", "/photos/a?versionId=", "", 400, "InvalidArgument"},
		{"another form of the ID", "GET", "/photos/a?versionId=01", "", 404, "NoSuchVersion"},
		{"zero", "GET", "/photos/a?versionId=0", "", 400, "InvalidArgument"},
		{"no such version", "GET", "/photos/a?versionId=ff", "", 404, "NoSuchVersion"},
		{"no such version, HEAD", "HEAD", "/photos/a?versionId=ff", "", 404, ""},
		{"delete of a missing version", "DELETE", "/photos/a?versionId=ff", "", 204, ""},
		{"missing bucket", "GET", "/nope/a?versionId=null", "", 404, "NoSuchBucket"},
		{"delete in a missing bucket", "DELETE", "/nope/a", "", 404, "NoSuchBucket"},
		{"PUT with a version ID", "PUT", "/photos/a?versionId=null", "x", 405, "MethodNotAllowed"},
		{"a key with a 0 byte", "PUT", "/photos/a%00b", "x", 400, "InvalidArgument"},
		{"DELETE of a key with a 0 byte", "DELETE", "/photos/a%00b", "", 400, "InvalidArgument"},
		{"GET of a key with a 0 byte", "GET", "/photos/a%00b", "", 400, "InvalidArgument"},
		{"HEAD of a key with a 0 byte", "HEAD", "/photos/a%00b", "", 400, ""},
		{"version marker without a key marker", "GET", "/photos?versions&version-id-marker=null", "", 400, "InvalidArgument"},
		{"bad version marker", "GET", "/photos?versions&key-marker=a&version-id-marker=x", "", 400, "InvalidArgument"},
		{"bad max-keys", "GET", "/photos?versions&max-keys=-1", "", 400, "InvalidArgument"},
		{"versions of a missing bucket", "GET", "/nope?versions", "", 404, "NoSuchBucket"},
	})
}

func TestListVersionsPages(t *testing.T) {
	h, dir := newBucket(t)
	put(h, "/photos/a", "old") // a null version
	setVersioning(t, h, versioningEnabled)
	a2, a3 := putVersion(t, h, "/photos/a", "a2"), putVersion(t, h, "/photos/a", "a3")
	x, y := putVersion(t, h, "/photos/b/x", "x"), putVersion(t, h, "/photos/b/y", "y")
	xm := do(h, http.MethodDelete, "/photos/b/x").Header().Get(versionHeader)
	cm := do(h, http.MethodDelete, "/photos/c").Header().Get(versionHeader) // a marker on a key that has no object
	d := putVersion(t, h, "/photos/d", "d")
	checkLatest(t, dir)
	want := []string{"a " + a3 + " latest", "a " + a2, "a null", "b/x " + xm + " marker latest", "b/x " + x,
		"b/y " + y + " latest", "c " + cm + " marker latest", "d " + d + " latest"}
	if got := listVersionsPage(t, h, "").lines(); !slices.Equal(got, want) {
		t.Fatalf("one page: got %v,\nwant %v", got, want)
	}
	for _, q := range []string{"", "delimiter=/", "prefix=b/", "prefix=b/&delimiter=/", "prefix=a", "delimiter=x"} {
		all := listVersionsPage(t, h, q).lines()
		slices.Sort(all)
		for n := 1; n <= 3; n++ {
			got := listVersionsAll(t, h, q, n)
			slices.Sort(got) // a page puts its common prefixes after its entries
			if !slices.Equal(got, all) {
				t.Fatalf("%q in pages of %d: got %v,\nwant %v", q, n, got, all)
			}
		}
	}
	if got := listVersionsPage(t, h, "delimiter=/").CommonPrefixes; len(got) != 1 || got[0].Prefix != "b/" {
		t.Fatalf("common prefixes: got %v", got)
	}
	for _, q := range []string{"max-keys=0", "prefix=a%00", "prefix=a%00&delimiter=/"} { // a row key has a 0 byte, but no key has one
		if got := listVersionsPage(t, h, q); got.IsTruncated || len(got.lines()) != 0 {
			t.Fatalf("%q: got %+v, want an empty page", q, got)
		}
	}
}

// TestDeleteListedVersions deletes each page before it reads the next one, as a client does that empties a bucket.
func TestDeleteListedVersions(t *testing.T) {
	for n := 1; n <= 4; n++ {
		h, dir := newBucket(t)
		for _, status := range []string{versioningEnabled, versioningSuspended, versioningEnabled} { // so a null version is in the middle
			setVersioning(t, h, status)
			for i := range 3 {
				putVersion(t, h, "/photos/a", fmt.Sprint(status, i))
			}
		}
		km, vm := "", ""
		for more := true; more; {
			p := listVersionsPage(t, h, fmt.Sprintf("max-keys=%d&key-marker=%s&version-id-marker=%s", n, km, vm))
			for _, e := range p.Entries {
				do(h, http.MethodDelete, "/photos/"+e.Key+"?versionId="+e.VersionId)
			}
			more, km, vm = p.IsTruncated, p.NextKeyMarker, p.NextVersionIdMarker
		}
		if left := listVersionsPage(t, h, "").lines(); len(left) != 0 {
			t.Errorf("in pages of %d, these versions stay: %v", n, left)
		}
		checkRefs(t, dir)
	}
}

func TestCopyVersion(t *testing.T) {
	h, dir := newBucket(t)
	setVersioning(t, h, versioningEnabled)
	v1 := putVersion(t, h, "/photos/a", "one")
	putVersion(t, h, "/photos/a", "two")
	copyFrom := func(dst, src string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, dst, nil)
		r.Header.Set(copySource, src)
		return send(h, r)
	}
	rec := copyFrom("/photos/a", "photos/a?versionId="+v1) // a copy of an old version onto its key restores it
	if rec.Code != 200 || rec.Header().Get("x-amz-copy-source-version-id") != v1 || rec.Header().Get(versionHeader) == v1 {
		t.Fatalf("restore of v1: got %d %s, headers %v", rec.Code, rec.Body, rec.Header())
	}
	wantGet(t, h, "/photos/a", 200, "one", rec.Header().Get(versionHeader), false)
	checkRefs(t, dir)

	m := do(h, http.MethodDelete, "/photos/a").Header().Get(versionHeader)
	runCopy := []struct {
		name, src string
		status    int
		code      string
	}{
		{"source is a delete marker", "photos/a?versionId=" + m, 400, "InvalidRequest"},
		{"latest source is a delete marker", "photos/a", 404, "NoSuchKey"},
		{"no such source version", "photos/a?versionId=ff", 404, "NoSuchVersion"},
	}
	for _, c := range runCopy {
		rec := copyFrom("/photos/b", c.src)
		var e errorBody
		if err := xml.Unmarshal(rec.Body.Bytes(), &e); rec.Code != c.status || err != nil || e.Code != c.code {
			t.Fatalf("%s: got %d %s", c.name, rec.Code, rec.Body)
		}
	}
}

func TestCompleteAddsVersion(t *testing.T) {
	h, dir := newBucket(t)
	setVersioning(t, h, versioningEnabled)
	v1 := putVersion(t, h, "/photos/a", "one")
	id := newUpload(t, h, "/photos/a")
	if rec := put(h, "/photos/a?partNumber=1&uploadId="+id, "parts"); rec.Code != 200 {
		t.Fatalf("UploadPart: got %d %s", rec.Code, rec.Body)
	}
	body := completeXML(completePart{PartNumber: 1, ETag: etagOf("parts")})
	rec := send(h, httptest.NewRequest(http.MethodPost, "/photos/a?uploadId="+id, strings.NewReader(body)))
	v2 := rec.Header().Get(versionHeader)
	if rec.Code != 200 || v2 == "" || v2 == v1 {
		t.Fatalf("Complete: got %d %s, version %q", rec.Code, rec.Body, v2)
	}
	wantGet(t, h, "/photos/a", 200, "parts", v2, false)
	wantGet(t, h, "/photos/a?versionId="+v1, 200, "one", v1, false)
	checkRefs(t, dir)
}

// TestOldMetaGetsVersionsTable opens a meta.db from before versioning: it has no versions table yet.
func TestOldMetaGetsVersionsTable(t *testing.T) {
	h, dir := newBucket(t)
	put(h, "/photos/a", "old")
	m := meta{path: filepath.Join(dir, "meta.db"), timeout: 5 * time.Second}
	err := m.update(t.Context(), func(tx *bolt.Tx) error {
		row, err := decodeRow(tx.Bucket(tableObjects).Get(objectKey("photos", "a")))
		if err != nil {
			return err
		}
		row.Seq = 0 // a row from before versioning has no sequence
		v, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if err := tx.Bucket(tableObjects).Put(objectKey("photos", "a"), v); err != nil {
			return err
		}
		return tx.DeleteBucket(tableVersions)
	})
	if err != nil {
		t.Fatal(err)
	}
	wantGet(t, h, "/photos/a", 200, "old", "", false) // a view creates the table first
	setVersioning(t, h, versioningEnabled)
	v := putVersion(t, h, "/photos/a", "new")
	wantGet(t, h, "/photos/a?versionId=null", 200, "old", nullVersion, false)
	wantGet(t, h, "/photos/a", 200, "new", v, false)
	checkRefs(t, dir)
}
