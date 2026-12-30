package s3

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/xml"
	"net/http"
	"strconv"
	"strings"

	bolt "go.etcd.io/bbolt"
)

const maxListKeys = 1000

type listBucketResult struct {
	XMLName               xml.Name `xml:"urn:myaws:s3 ListBucketResult"`
	Name                  string
	Prefix                string
	Delimiter             string `xml:",omitempty"`
	StartAfter            string `xml:",omitempty"`
	ContinuationToken     string `xml:",omitempty"`
	NextContinuationToken string `xml:",omitempty"`
	MaxKeys               int
	KeyCount              int
	IsTruncated           bool
	Contents              []objectXML
	CommonPrefixes        []prefixXML
}

type objectXML struct {
	Key          string
	LastModified string
	ETag         string
	Size         int64
}

type prefixXML struct{ Prefix string }

// listObjects is ListObjectsV2: one cursor walk over the sorted rows of the bucket.
func (s *service) listObjects(w http.ResponseWriter, r *http.Request, bucket string) error {
	q := r.URL.Query()
	res := listBucketResult{Name: bucket, Prefix: q.Get("prefix"), Delimiter: q.Get("delimiter"),
		StartAfter: q.Get("start-after"), ContinuationToken: q.Get("continuation-token")}
	var err error
	if res.MaxKeys, err = maxKeys(q.Get("max-keys")); err != nil {
		return err
	}
	next, err := base64.RawURLEncoding.DecodeString(res.ContinuationToken)
	if err != nil {
		return errInvalidArgument
	}
	// The token is the next key to read. No key has a 0 byte, so "\x00" is the place right after start-after.
	start := max(res.Prefix, string(next), res.StartAfter+"\x00")
	base, prefix := objectKey(bucket, ""), objectKey(bucket, res.Prefix)
	err = s.meta.view(r.Context(), func(tx *bolt.Tx) error {
		if !bucketExists(tx, bucket) {
			return errNoSuchBucket
		}
		c := tx.Bucket(tableObjects).Cursor()
		for k, v := c.Seek(objectKey(bucket, start)); res.MaxKeys > 0 && bytes.HasPrefix(k, prefix); { // with max-keys=0, no page would be the last
			key := string(k[len(base):])
			if res.KeyCount == res.MaxKeys {
				res.IsTruncated = true
				res.NextContinuationToken = base64.RawURLEncoding.EncodeToString([]byte(key))
				return nil
			}
			res.KeyCount++
			if p, ok := commonPrefix(key, res.Prefix, res.Delimiter); ok {
				res.CommonPrefixes = append(res.CommonPrefixes, prefixXML{p})
				k, v = c.Seek(append(objectKey(bucket, p), 0xff)) // keys are UTF-8, so no key under p has 0xff next
				continue
			}
			row, err := decodeRow(v)
			if err != nil {
				return err
			}
			res.Contents = append(res.Contents, objectXML{Key: key, LastModified: row.Modified.Format(timeFormat),
				ETag: `"` + row.ETag + `"`, Size: row.Size})
			k, v = c.Next()
		}
		return nil
	})
	return reply(w, err, res)
}

// maxKeys reads the max-keys parameter: 1000 at most, and 1000 when it is absent.
func maxKeys(v string) (int, error) {
	n, err := strconv.Atoi(cmp.Or(v, strconv.Itoa(maxListKeys)))
	if err != nil || n < 0 {
		return 0, errInvalidArgument
	}
	return min(n, maxListKeys), nil
}

// commonPrefix rolls key up to the prefix, the text after it, and the delimiter: S3's "folder".
func commonPrefix(key, prefix, delim string) (string, bool) {
	name, _, found := strings.Cut(key[len(prefix):], delim)
	return prefix + name + delim, found && delim != ""
}
