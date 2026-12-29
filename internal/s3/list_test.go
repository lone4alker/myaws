package s3

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func list(t *testing.T, h http.Handler, query string) listBucketResult {
	t.Helper()
	rec := do(h, http.MethodGet, "/photos?list-type=2&"+query)
	var res listBucketResult
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("list %q: got %d (%v) %s", query, rec.Code, err, rec.Body)
	}
	return res
}

// listAll follows NextContinuationToken and returns every key and common prefix.
func listAll(t *testing.T, h http.Handler, query string) (entries []string, pages int) {
	t.Helper()
	token := ""
	for pages < 100 {
		q := query
		if token != "" {
			q += "&continuation-token=" + url.QueryEscape(token)
		}
		res := list(t, h, q)
		pages++
		for _, c := range res.Contents {
			entries = append(entries, c.Key)
		}
		for _, p := range res.CommonPrefixes {
			entries = append(entries, p.Prefix)
		}
		if !res.IsTruncated {
			return entries, pages
		}
		token = res.NextContinuationToken
	}
	t.Fatal("more than 100 pages")
	return nil, 0
}

func seedRows(t *testing.T, dir, bucket string, keys []string) {
	t.Helper()
	m := meta{path: filepath.Join(dir, "meta.db"), timeout: 5 * time.Second}
	v, err := json.Marshal(objectRow{Blob: "x", ETag: "e", Size: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.update(t.Context(), func(tx *bolt.Tx) error {
		for _, k := range keys {
			if err := tx.Bucket(tableObjects).Put(objectKey(bucket, k), v); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestListObjects(t *testing.T) {
	h, _ := newBucket(t)
	keys := []string{"2024/cat.jpg", "2024/dog.jpg", "2024/trip/a.jpg", "2024/trip/b.jpg", "backup/cat.jpg", "readme.txt"}
	for _, k := range keys {
		put(h, "/photos/"+k, k)
	}
	do(h, http.MethodPut, "/photos2")
	put(h, "/photos2/x.txt", "x")

	tests := []struct {
		name, query            string
		wantKeys, wantPrefixes []string
		wantTruncated          bool
	}{
		{"all, and none of photos2", "", keys, nil, false},
		{"prefix", "prefix=2024/", keys[:4], nil, false},
		{"delimiter", "delimiter=/", []string{"readme.txt"}, []string{"2024/", "backup/"}, false},
		{"prefix and delimiter", "prefix=2024/&delimiter=/", keys[:2], []string{"2024/trip/"}, false},
		{"start-after", "start-after=2024/trip/a.jpg", keys[3:], nil, false},
		{"start-after before the prefix", "prefix=backup/&start-after=2024/", keys[4:5], nil, false},
		{"max-keys", "max-keys=2", keys[:2], nil, true},
		{"no match", "prefix=zzz", nil, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := list(t, h, tt.query)
			var gotKeys, gotPrefixes []string
			for _, c := range res.Contents {
				gotKeys = append(gotKeys, c.Key)
				sum := md5.Sum([]byte(c.Key))
				if c.ETag != `"`+hex.EncodeToString(sum[:])+`"` || c.Size != int64(len(c.Key)) || c.LastModified == "" {
					t.Errorf("%s: got ETag %s, size %d, date %q", c.Key, c.ETag, c.Size, c.LastModified)
				}
			}
			for _, p := range res.CommonPrefixes {
				gotPrefixes = append(gotPrefixes, p.Prefix)
			}
			if !slices.Equal(gotKeys, tt.wantKeys) || !slices.Equal(gotPrefixes, tt.wantPrefixes) {
				t.Fatalf("got %v %v, want %v %v", gotKeys, gotPrefixes, tt.wantKeys, tt.wantPrefixes)
			}
			if res.IsTruncated != tt.wantTruncated || res.KeyCount != len(gotKeys)+len(gotPrefixes) {
				t.Fatalf("got IsTruncated %v, KeyCount %d", res.IsTruncated, res.KeyCount)
			}
		})
	}
}

func TestListErrors(t *testing.T) {
	h, _ := newBucket(t)
	runSteps(t, h, []step{
		{"negative max-keys", "GET", "/photos?list-type=2&max-keys=-1", "", 400, "InvalidArgument"},
		{"max-keys not a number", "GET", "/photos?list-type=2&max-keys=ten", "", 400, "InvalidArgument"},
		{"bad token", "GET", "/photos?list-type=2&continuation-token=%25%25", "", 400, "InvalidArgument"},
		{"missing bucket", "GET", "/nope?list-type=2", "", 404, "NoSuchBucket"},
		{"ListObjects V1", "GET", "/photos", "", 501, "NotImplemented"},
		{"other query", "GET", "/photos?versions", "", 501, "NotImplemented"},
	})
}

func TestListPages(t *testing.T) {
	h, dir := newBucket(t)
	keys := make([]string, 2500)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%04d", i)
	}
	seedRows(t, dir, "photos", keys)
	got, pages := listAll(t, h, "")
	if pages != 3 || !slices.Equal(got, keys) {
		t.Fatalf("got %d keys in %d pages, want %d keys in 3 pages, in order", len(got), pages, len(keys))
	}
}

func TestListPageEndsOnCommonPrefix(t *testing.T) {
	h, dir := newBucket(t)
	seedRows(t, dir, "photos", []string{"a/1", "a/2", "b", "c/1", "c/2", "d"})
	want := []string{"a/", "b", "c/", "d"}
	for _, n := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("max-keys=%d", n), func(t *testing.T) {
			got, _ := listAll(t, h, fmt.Sprintf("delimiter=/&max-keys=%d", n))
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}
