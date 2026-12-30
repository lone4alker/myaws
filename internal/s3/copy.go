package s3

import (
	"cmp"
	"encoding/xml"
	"net/http"
	"net/url"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	copySource    = "x-amz-copy-source" // "bucket/key", escaped as a path, and an optional "?versionId="
	metaDirective = "x-amz-metadata-directive"
)

type copyObjectResult struct {
	XMLName      xml.Name `xml:"urn:myaws:s3 CopyObjectResult"`
	ETag         string
	LastModified string
}

// copyObject is CopyObject. The new row points to the blob of the source, so no bytes move.
// The ETag is the one of the source: S3 gives a copy of a multipart object a new MD5, but that reads all bytes.
func (s *service) copyObject(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	ctx := r.Context()
	src, query, _ := strings.Cut(r.Header.Get(copySource), "?")
	var srcVersion string
	if query != "" {
		q, err := url.ParseQuery(query)
		if err != nil || len(q) != 1 || !q.Has("versionId") {
			return errInvalidArgument
		}
		if srcVersion = q.Get("versionId"); srcVersion == "" {
			return errInvalidVersion
		}
	}
	srcBucket, srcKey, err := splitPath(src) // splitPath also removes a leading "/"
	if err != nil || srcBucket == "" || srcKey == "" {
		return errInvalidArgument
	}
	directive := cmp.Or(r.Header.Get(metaDirective), "COPY")
	replace := directive == "REPLACE"
	if !replace && directive != "COPY" {
		return errInvalidArgument
	}
	if !replace && srcVersion == "" && srcBucket == bucket && srcKey == key {
		return errCopyOntoItself // a copy of an old version onto its key is how S3 restores it
	}
	meta, err := userMeta(r.Header)
	if err != nil {
		return err
	}
	var (
		row                    objectRow
		state, srcState, srcID string
	)
	err = s.commit(ctx, func(tx *bolt.Tx) (_ bool, err error) {
		if err := checkWrite(tx, bucket, key, r.Header); err != nil {
			return false, err
		}
		if state, err = versioning(tx, bucket); err != nil {
			return false, err
		}
		if srcState, err = versioning(tx, srcBucket); err != nil {
			return false, err
		}
		if srcVersion == "" {
			row, err = getRow(tx, srcBucket, srcKey)
		} else if row, _, _, err = findVersion(tx, srcBucket, srcKey, srcVersion); err == nil && row.Marker {
			err = errCopyMarker
		}
		if err != nil {
			return false, err
		}
		srcID = row.versionID()
		if replace {
			row.Type, row.Meta, row.Headers = cmp.Or(r.Header.Get("Content-Type"), defaultType), meta, storedHeaders(r.Header)
		}
		row.Modified = time.Now().UTC()
		return putLatest(tx, bucket, key, state, &row)
	})
	if err != nil {
		return err
	}
	setVersion(w.Header(), state, row)
	if srcState != "" {
		w.Header().Set("x-amz-copy-source-version-id", srcID)
	}
	writeXML(w, http.StatusOK, copyObjectResult{ETag: `"` + row.ETag + `"`, LastModified: row.Modified.Format(timeFormat)})
	return nil
}
