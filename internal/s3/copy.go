package s3

import (
	"cmp"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// copySource names the source of CopyObject: "bucket/key", escaped as a path.
const copySource = "x-amz-copy-source"

type copyObjectResult struct {
	XMLName      xml.Name `xml:"urn:myaws:s3 CopyObjectResult"`
	ETag         string
	LastModified string
}

// copyObject is CopyObject. The new row points to the blob of the source, so no bytes move.
// The ETag is the one of the source: S3 gives a copy of a multipart object a new MD5, but that reads all bytes.
func (s *service) copyObject(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	ctx := r.Context()
	if err := checkKey(key); err != nil {
		return err
	}
	src, query, _ := strings.Cut(r.Header.Get(copySource), "?")
	if query != "" {
		return errNotImplemented // shortcut: no versionId in the source yet; phase 12 adds it
	}
	srcBucket, srcKey, err := splitPath(src) // splitPath also removes a leading "/"
	if err != nil || srcBucket == "" || srcKey == "" {
		return errInvalidArgument
	}
	var replace bool
	switch r.Header.Get("x-amz-metadata-directive") {
	case "", "COPY":
	case "REPLACE":
		replace = true
	default:
		return errInvalidArgument
	}
	if !replace && srcBucket == bucket && srcKey == key {
		return errInvalidRequest
	}
	meta, err := userMeta(r.Header)
	if err != nil {
		return err
	}
	var (
		row   objectRow
		freed bool
	)
	err = s.meta.update(ctx, func(tx *bolt.Tx) error {
		if err := checkWrite(tx, bucket, key, r.Header); err != nil {
			return err
		}
		var err error
		if row, err = getRow(tx, srcBucket, srcKey); err != nil {
			return err
		}
		if replace {
			row.Type, row.Meta = cmp.Or(r.Header.Get("Content-Type"), defaultType), meta
		}
		row.Modified = time.Now().UTC()
		v, err := json.Marshal(row)
		if err != nil {
			return err
		}
		freed, err = link(tx, tableObjects, objectKey(bucket, key), row.Blob, v)
		return err
	})
	if err != nil {
		return err
	}
	if freed {
		s.collect(ctx)
	}
	writeXML(w, http.StatusOK, copyObjectResult{ETag: `"` + row.ETag + `"`, LastModified: row.Modified.Format(timeFormat)})
	return nil
}
