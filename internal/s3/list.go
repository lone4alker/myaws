package s3

import (
	"bytes"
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
	// The token is the next key to read; "\x00" makes a seek start after start-after.
	seek := objectKey(bucket, res.Prefix)
	if res.StartAfter != "" {
		seek = maxBytes(seek, append(objectKey(bucket, res.StartAfter), 0))
	}
	if res.ContinuationToken != "" {
		next, err := base64.RawURLEncoding.DecodeString(res.ContinuationToken)
		if err != nil {
			return errInvalidArgument
		}
		seek = maxBytes(seek, objectKey(bucket, string(next)))
	}
	base, prefix := objectKey(bucket, ""), objectKey(bucket, res.Prefix)
	err = s.meta.view(r.Context(), func(tx *bolt.Tx) error {
		if !bucketExists(tx, bucket) {
			return errNoSuchBucket
		}
		c := tx.Bucket(tableObjects).Cursor()
		for k, v := c.Seek(seek); bytes.HasPrefix(k, prefix); {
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
	if err != nil {
		return err
	}
	writeXML(w, http.StatusOK, res)
	return nil
}

// maxKeys reads the max-keys parameter: 1000 at most, and 1000 when it is absent.
func maxKeys(v string) (int, error) {
	if v == "" {
		return maxListKeys, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, errInvalidArgument
	}
	return min(n, maxListKeys), nil
}

// commonPrefix rolls key up to the prefix, the text after it, and the delimiter: S3's "folder".
func commonPrefix(key, prefix, delim string) (string, bool) {
	if delim == "" {
		return "", false
	}
	i := strings.Index(key[len(prefix):], delim)
	if i < 0 {
		return "", false
	}
	return key[:len(prefix)+i+len(delim)], true
}

func maxBytes(a, b []byte) []byte {
	if bytes.Compare(a, b) >= 0 {
		return a
	}
	return b
}
