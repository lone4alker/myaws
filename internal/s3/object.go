package s3

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	maxObjectSize = 5 << 30 // one PUT; larger objects need multipart upload
	maxMetaSize   = 2 << 10
	metaPrefix    = "x-amz-meta-"
	defaultType   = "binary/octet-stream" // S3 stores this when a PUT has no Content-Type
)

// objectRow is the value of a row in tableObjects.
type objectRow struct {
	Blob     string            `json:"blob"`
	Size     int64             `json:"size"`
	ETag     string            `json:"etag"`
	Type     string            `json:"type"`
	Meta     map[string]string `json:"meta,omitempty"`
	Modified time.Time         `json:"modified"`
}

// putObject is PutObject: an early check, the body into a temp blob, then the commit checks again.
func (s *service) putObject(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	ctx := r.Context()
	if err := checkKey(key); err != nil {
		return err
	}
	wantMD5, err := checkBody(r)
	if err != nil {
		return err
	}
	meta, err := userMeta(r.Header)
	if err != nil {
		return err
	}
	// Check before the first body read, so a rejected client sends no body.
	if err := s.meta.view(ctx, func(tx *bolt.Tx) error { return checkWrite(tx, bucket, key, r.Header) }); err != nil {
		return err
	}
	tb, err := s.receive(r, wantMD5)
	if err != nil {
		return err
	}
	defer tb.remove() // no-op once place has moved it
	row := objectRow{Blob: tb.hash, Size: tb.size, ETag: hex.EncodeToString(tb.md5),
		Type: cmp.Or(r.Header.Get("Content-Type"), defaultType), Meta: meta, Modified: time.Now().UTC()}
	v, err := json.Marshal(row)
	if err != nil {
		return err
	}
	var freed bool
	err = s.meta.update(ctx, func(tx *bolt.Tx) error {
		if err := checkWrite(tx, bucket, key, r.Header); err != nil { // a DeleteBucket or a PUT can win while the body arrives
			return err
		}
		var err error
		freed, err = s.store(ctx, tx, tableObjects, objectKey(bucket, key), tb, v)
		return err
	})
	if err != nil {
		return err
	}
	if freed {
		s.collect(ctx)
	}
	w.Header().Set("ETag", `"`+row.ETag+`"`)
	return nil
}

// deleteObject returns 204 also for a missing key, as S3 does.
func (s *service) deleteObject(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	var freed bool
	err := s.meta.update(r.Context(), func(tx *bolt.Tx) error {
		if !bucketExists(tx, bucket) {
			return errNoSuchBucket
		}
		k := objectKey(bucket, key)
		var err error
		if freed, err = release(tx, tableObjects, k); err != nil {
			return err
		}
		return tx.Bucket(tableObjects).Delete(k)
	})
	if err != nil {
		return err
	}
	if freed {
		s.collect(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// getObject serves GET and HEAD; http.ServeContent handles Range and the conditional headers.
func (s *service) getObject(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	row, err := s.readRow(r.Context(), bucket, key)
	if err != nil {
		return err
	}
	f, err := s.blobs.open(r.Context(), row.Blob)
	if errors.Is(err, fs.ErrNotExist) { // a DELETE or an overwrite freed the blob after the read
		if row, err = s.readRow(r.Context(), bucket, key); err != nil {
			return err // NoSuchKey: the DELETE won
		}
		f, err = s.blobs.open(r.Context(), row.Blob)
	}
	if err != nil {
		return fmt.Errorf("opening the blob of %s/%s: %w", bucket, key, err)
	}
	defer f.Close()
	h := w.Header()
	h.Set("ETag", `"`+row.ETag+`"`)
	h.Set("Content-Type", row.Type)
	for name, v := range row.Meta {
		h.Set(metaPrefix+name, v)
	}
	if strings.Contains(r.Header.Get("Range"), ",") {
		r = r.Clone(r.Context()) // S3 serves one range, so send the whole object
		r.Header.Del("Range")
	}
	http.ServeContent(w, r, "", row.Modified, f)
	return nil
}

func (s *service) readRow(ctx context.Context, bucket, key string) (objectRow, error) {
	var row objectRow
	err := s.meta.view(ctx, func(tx *bolt.Tx) error {
		var err error
		row, err = getRow(tx, bucket, key)
		return err
	})
	return row, err
}

// getRow returns the row of bucket/key, or NoSuchBucket or NoSuchKey.
func getRow(tx *bolt.Tx, bucket, key string) (objectRow, error) {
	var row objectRow
	if !bucketExists(tx, bucket) {
		return row, errNoSuchBucket
	}
	v := tx.Bucket(tableObjects).Get(objectKey(bucket, key))
	if v == nil {
		return row, errNoSuchKey
	}
	err := json.Unmarshal(v, &row)
	return row, err
}

// checkWrite applies If-None-Match: * and If-Match; only the check in the commit transaction is final.
func checkWrite(tx *bolt.Tx, bucket, key string, h http.Header) error {
	noneMatch, match := h.Get("If-None-Match"), h.Get("If-Match")
	if noneMatch != "" && noneMatch != "*" {
		return errNotImplemented // a write takes only "*"
	}
	row, err := getRow(tx, bucket, key)
	switch {
	case err == errNoSuchKey && match != "":
		return errNoSuchKey // If-Match needs an object
	case err == errNoSuchKey:
		return nil
	case err != nil:
		return err
	case noneMatch == "*":
		return errPreconditionFailed
	case match != "" && match != "*" && strings.Trim(match, `"`) != row.ETag:
		return errPreconditionFailed
	}
	return nil
}

// checkBody checks the body headers of a PUT before the first body read, and returns the Content-MD5.
func checkBody(r *http.Request) ([]byte, error) {
	switch {
	case r.ContentLength < 0:
		return nil, errMissingContentLength
	case r.ContentLength > maxObjectSize:
		return nil, errEntityTooLarge
	}
	return contentMD5(r.Header)
}

// receive writes the body to a temp blob and checks its length and MD5; on error it leaves no blob.
func (s *service) receive(r *http.Request, wantMD5 []byte) (tempBlob, error) {
	tb, err := s.blobs.write(r.Context(), r.Body)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return tempBlob{}, errIncompleteBody
	}
	if err != nil {
		return tempBlob{}, err
	}
	switch {
	case tb.size != r.ContentLength:
		err = errIncompleteBody
	case wantMD5 != nil && !bytes.Equal(wantMD5, tb.md5):
		err = errBadDigest
	}
	if err != nil {
		tb.remove()
		return tempBlob{}, err
	}
	return tb, nil
}

// contentMD5 decodes the base64 Content-MD5 header; nil means no header.
func contentMD5(h http.Header) ([]byte, error) {
	v := h.Get("Content-MD5")
	if v == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(b) != md5.Size {
		return nil, errInvalidDigest
	}
	return b, nil
}

// userMeta reads the x-amz-meta-* headers; S3 keeps their names in lowercase.
func userMeta(h http.Header) (map[string]string, error) {
	m := make(map[string]string)
	size := 0
	for k, vs := range h {
		name, ok := strings.CutPrefix(strings.ToLower(k), metaPrefix)
		if !ok || name == "" {
			continue
		}
		v := strings.Join(vs, ",")
		size += len(name) + len(v)
		m[name] = v
	}
	if size > maxMetaSize {
		return nil, errMetadataTooLarge
	}
	return m, nil
}
