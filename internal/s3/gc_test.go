package s3

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// checkRefs checks that counts equal rows, rows have blobs, blobs have counts, and tableGC and tmp/ are empty.
func checkRefs(t *testing.T, dir string) {
	t.Helper()
	rows, refs := map[string]uint64{}, map[string]uint64{}
	queued := 0
	m := meta{path: filepath.Join(dir, "meta.db"), timeout: 5 * time.Second}
	err := m.view(t.Context(), func(tx *bolt.Tx) error {
		queued = tx.Bucket(tableGC).Stats().KeyN
		if err := tx.Bucket(tableRefs).ForEach(func(k, _ []byte) error {
			refs[string(k)] = count(tx.Bucket(tableRefs), k)
			return nil
		}); err != nil {
			return err
		}
		for _, table := range [][]byte{tableObjects, tableParts, tableVersions} {
			if err := tx.Bucket(table).ForEach(func(_, v []byte) error {
				var row objectRow
				err := json.Unmarshal(v, &row)
				if !row.Marker { // a delete marker has no blob
					rows[row.Blob]++
				}
				return err
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var blobs []string
	for _, p := range files(t, filepath.Join(dir, "blobs")) {
		blobs = append(blobs, filepath.Base(p))
	}
	slices.Sort(blobs)
	switch tmp := files(t, filepath.Join(dir, "tmp")); {
	case !maps.Equal(rows, refs):
		t.Fatalf("rows per blob %v, counts %v", rows, refs)
	case !slices.Equal(blobs, slices.Sorted(maps.Keys(refs))):
		t.Fatalf("blobs on disk %v, counts %v", blobs, refs)
	case queued != 0 || len(tmp) != 0:
		t.Fatalf("%d blobs wait in gc, temp files %v", queued, tmp)
	}
}

func TestRefCounts(t *testing.T) {
	h, dir := newBucket(t)
	steps := []struct {
		name, method, path, body string
		wantBlobs                int
	}{
		{"put a", "PUT", "/photos/a", "same", 1},
		{"put b with the same bytes", "PUT", "/photos/b", "same", 1},
		{"delete a keeps the shared blob", "DELETE", "/photos/a", "", 1},
		{"delete b frees it", "DELETE", "/photos/b", "", 0},
		{"put c", "PUT", "/photos/c", "one", 1},
		{"overwrite frees the old blob", "PUT", "/photos/c", "two", 1},
		{"overwrite with the same bytes", "PUT", "/photos/c", "two", 1},
		{"delete a missing key", "DELETE", "/photos/a", "", 1},
	}
	for _, st := range steps {
		rec := send(h, httptest.NewRequest(st.method, st.path, strings.NewReader(st.body)))
		if rec.Code >= 300 {
			t.Fatalf("%s: got %d %s", st.name, rec.Code, rec.Body)
		}
		checkRefs(t, dir)
		if got := files(t, filepath.Join(dir, "blobs")); len(got) != st.wantBlobs {
			t.Fatalf("%s: got blobs %v, want %d", st.name, got, st.wantBlobs)
		}
	}
	if rec := do(h, http.MethodGet, "/photos/c"); rec.Body.String() != "two" {
		t.Fatalf("GET /photos/c: got %d %q", rec.Code, rec.Body)
	}
}

// FuzzRefCounts runs one random step per byte. The top 2 bits pick it: 00 PUT, 10 DELETE, 01 DELETE of a version,
// 11 versioning on (bit 0x01) or suspended. 0x03 picks the key, 0x0c the body, and 0x3c the version.
func FuzzRefCounts(f *testing.F) {
	f.Add([]byte{0x00, 0x01, 0x80, 0x81})                         // same bytes under two keys, then delete both
	f.Add([]byte{0x00, 0x04, 0x00, 0x80})                         // overwrite with new bytes, then with the old ones
	f.Add([]byte{0x80, 0x00, 0x00, 0x05})                         // delete a missing key, put one key twice
	f.Add([]byte{0x00, 0xc1, 0x04, 0x80, 0x48, 0x40, 0x4c})       // versions and a marker, then delete them by ID
	f.Add([]byte{0xc1, 0x00, 0x04, 0xc0, 0x08, 0x80, 0x00, 0x40}) // suspended writes replace the null version
	f.Fuzz(func(t *testing.T, ops []byte) {
		h, dir := newBucket(t)
		for _, op := range ops[:min(len(ops), 32)] {
			path := fmt.Sprintf("/photos/k%d", op&0x03)
			var rec *httptest.ResponseRecorder
			switch op & 0xc0 {
			case 0x00:
				rec = put(h, path, fmt.Sprintf("body %d", op&0x0c))
			case 0x80:
				rec = do(h, http.MethodDelete, path)
			case 0x40:
				id := nullVersion
				if n := uint64(op>>2) & 0x0f; n != 0 {
					id = formatVersion(n)
				}
				rec = do(h, http.MethodDelete, path+"?versionId="+id)
			default:
				rec = send(h, httptest.NewRequest(http.MethodPut, "/photos?versioning", strings.NewReader(
					"<VersioningConfiguration><Status>"+map[bool]string{true: "Enabled", false: "Suspended"}[op&0x01 != 0]+
						"</Status></VersioningConfiguration>")))
			}
			if rec.Code >= 300 {
				t.Fatalf("op %#x: got %d %s", op, rec.Code, rec.Body)
			}
			checkRefs(t, dir)
			checkLatest(t, dir)
		}
	})
}

func TestGetMissingBlob(t *testing.T) {
	h, dir := newBucket(t)
	put(h, "/photos/k", "hello")
	for _, p := range files(t, filepath.Join(dir, "blobs")) {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	runSteps(t, h, []step{{"row without its blob", "GET", "/photos/k", "", 500, "InternalError"}})
}

// TestCollectRetriesOpenBlob: Windows cannot remove an open blob, so it waits in tableGC for the next collect.
func TestCollectRetriesOpenBlob(t *testing.T) {
	h, dir := newBucket(t)
	put(h, "/photos/a", "held")
	f, err := os.Open(files(t, filepath.Join(dir, "blobs"))[0]) // what a GET does while it sends the body
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(h, http.MethodDelete, "/photos/a"); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE with the blob open: got %d %s", rec.Code, rec.Body)
	}
	if left := files(t, filepath.Join(dir, "blobs")); runtime.GOOS == "windows" && len(left) != 1 {
		t.Fatalf("got blobs %v, want the open blob to wait", left)
	}
	f.Close()
	put(h, "/photos/b", "other")
	do(h, http.MethodDelete, "/photos/b") // its collect also takes the waiting blob
	checkRefs(t, dir)
}
