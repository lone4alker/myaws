package s3

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	minPartSize     = 5 << 20 // each part but the last
	maxPartNumber   = 10000
	maxCompleteBody = 4 << 20 // 10,000 parts as XML
)

// uploadRow is what Complete gives the object; a part row holds an objectRow, so release works on parts too.
type uploadRow struct {
	Key     string            `json:"key"`
	Type    string            `json:"type"`
	Meta    map[string]string `json:"meta,omitempty"`
	Created time.Time         `json:"created"`
}

type initiateMultipartUploadResult struct {
	XMLName  xml.Name `xml:"urn:myaws:s3 InitiateMultipartUploadResult"`
	Bucket   string
	Key      string
	UploadID string `xml:"UploadId"`
}

type completeMultipartUpload struct {
	XMLName xml.Name       `xml:"CompleteMultipartUpload"`
	Parts   []completePart `xml:"Part"`
}

type completePart struct {
	PartNumber int
	ETag       string
}

type completeMultipartUploadResult struct {
	XMLName xml.Name `xml:"urn:myaws:s3 CompleteMultipartUploadResult"`
	Bucket  string
	Key     string
	ETag    string
}

type listPartsResult struct {
	XMLName  xml.Name `xml:"urn:myaws:s3 ListPartsResult"`
	Bucket   string
	Key      string
	UploadID string    `xml:"UploadId"`
	Parts    []partXML `xml:"Part"`
}

type partXML struct {
	PartNumber   int
	LastModified string
	ETag         string
	Size         int64
}

// createUpload is CreateMultipartUpload. The object gets its Content-Type and metadata now.
func (s *service) createUpload(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	meta, err := userMeta(r.Header)
	if err != nil {
		return err
	}
	id := rand.Text() // base32, so it has no "/"
	v, err := json.Marshal(uploadRow{Key: key, Type: cmp.Or(r.Header.Get("Content-Type"), defaultType),
		Meta: meta, Created: time.Now().UTC()})
	if err != nil {
		return err
	}
	err = s.meta.update(r.Context(), func(tx *bolt.Tx) error {
		if !bucketExists(tx, bucket) {
			return errNoSuchBucket
		}
		return tx.Bucket(tableUploads).Put(uploadKey(bucket, id), v)
	})
	if err != nil {
		return err
	}
	writeXML(w, http.StatusOK, initiateMultipartUploadResult{Bucket: bucket, Key: key, UploadID: id})
	return nil
}

// uploadPart stores a part as a blob with a count, as PUT does; a part sent again replaces the old one.
func (s *service) uploadPart(w http.ResponseWriter, r *http.Request, bucket, key, id, number string) error {
	ctx := r.Context()
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 || n > maxPartNumber {
		return errInvalidArgument
	}
	wantMD5, err := checkBody(r)
	if err != nil {
		return err
	}
	// Check the upload before the first body read, so a rejected client sends no body.
	if err := s.meta.view(ctx, func(tx *bolt.Tx) error {
		_, err := getUpload(tx, bucket, key, id)
		return err
	}); err != nil {
		return err
	}
	tb, err := s.receive(r, wantMD5)
	if err != nil {
		return err
	}
	defer tb.remove()
	row := objectRow{Blob: tb.hash, Size: tb.size, ETag: hex.EncodeToString(tb.md5), Modified: time.Now().UTC()}
	v, err := json.Marshal(row)
	if err != nil {
		return err
	}
	var freed bool
	err = s.meta.update(ctx, func(tx *bolt.Tx) error {
		if _, err := getUpload(tx, bucket, key, id); err != nil { // an Abort or a Complete can win while the body arrives
			return err
		}
		var err error
		freed, err = s.store(ctx, tx, tableParts, partKey(bucket, id, n), tb, v)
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

// completeUpload is CompleteMultipartUpload. Parts that the list does not name are dropped.
func (s *service) completeUpload(w http.ResponseWriter, r *http.Request, bucket, key, id string) error {
	ctx := r.Context()
	var req completeMultipartUpload
	if err := xml.NewDecoder(io.LimitReader(r.Body, maxCompleteBody)).Decode(&req); err != nil || len(req.Parts) == 0 {
		return errMalformedXML
	}
	for i := 1; i < len(req.Parts); i++ {
		if req.Parts[i].PartNumber <= req.Parts[i-1].PartNumber {
			return errInvalidPartOrder
		}
	}
	var (
		u     uploadRow
		parts []objectRow
	)
	err := s.meta.view(ctx, func(tx *bolt.Tx) error {
		var err error
		if u, err = getUpload(tx, bucket, key, id); err != nil {
			return err
		}
		if err := checkWrite(tx, bucket, key, r.Header); err != nil { // before the copy of the parts
			return err
		}
		parts, err = listedParts(tx, bucket, id, req.Parts)
		return err
	})
	if err != nil {
		return err
	}
	// The ETag is the MD5 of the binary part MD5s, then "-" and the number of parts.
	sums, size := md5.New(), int64(0)
	for i, p := range parts {
		if p.Size < minPartSize && i < len(parts)-1 {
			return errEntityTooSmall
		}
		b, err := hex.DecodeString(p.ETag)
		if err != nil {
			return fmt.Errorf("part ETag %q of upload %s: %w", p.ETag, id, err)
		}
		sums.Write(b)
		size += p.Size
	}
	// shortcut: Complete copies the parts into one blob; keep a part list in the row when large uploads get slow.
	src := &concat{ctx: ctx, blobs: s.blobs, parts: parts}
	defer src.Close()
	tb, err := s.blobs.write(ctx, src)
	if errors.Is(err, fs.ErrNotExist) {
		return errInvalidPart // an UploadPart replaced a part, and GC removed its blob
	}
	if err != nil {
		return err
	}
	defer tb.remove()
	if tb.size != size {
		return fmt.Errorf("upload %s: the part blobs have %d bytes, the part rows %d", id, tb.size, size)
	}
	row := objectRow{Blob: tb.hash, Size: tb.size, ETag: fmt.Sprintf("%x-%d", sums.Sum(nil), len(parts)),
		Type: u.Type, Meta: u.Meta, Modified: time.Now().UTC()}
	v, err := json.Marshal(row)
	if err != nil {
		return err
	}
	var freed bool
	err = s.meta.update(ctx, func(tx *bolt.Tx) error {
		// An Abort, another Complete, an UploadPart or a PUT can win during the copy.
		if _, err := getUpload(tx, bucket, key, id); err != nil {
			return err
		}
		if err := checkWrite(tx, bucket, key, r.Header); err != nil {
			return err
		}
		now, err := listedParts(tx, bucket, id, req.Parts)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(now, parts, func(a, b objectRow) bool { return a.Blob == b.Blob }) {
			return errInvalidPart
		}
		freedOld, err := s.store(ctx, tx, tableObjects, objectKey(bucket, key), tb, v)
		if err != nil {
			return err
		}
		freedParts, err := dropUploads(tx, uploadKey(bucket, id))
		freed = freedOld || freedParts
		return err
	})
	if err != nil {
		return err
	}
	if freed {
		s.collect(ctx)
	}
	writeXML(w, http.StatusOK, completeMultipartUploadResult{Bucket: bucket, Key: key, ETag: `"` + row.ETag + `"`})
	return nil
}

// abortUpload is AbortMultipartUpload: it drops the upload and frees its parts.
func (s *service) abortUpload(w http.ResponseWriter, r *http.Request, bucket, key, id string) error {
	var freed bool
	err := s.meta.update(r.Context(), func(tx *bolt.Tx) error {
		if _, err := getUpload(tx, bucket, key, id); err != nil {
			return err
		}
		var err error
		freed, err = dropUploads(tx, uploadKey(bucket, id))
		return err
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

// listParts is ListParts.
func (s *service) listParts(w http.ResponseWriter, r *http.Request, bucket, key, id string) error {
	// shortcut: one page with all 10,000 parts at most; add max-parts and part-number-marker when a client needs pages.
	res := listPartsResult{Bucket: bucket, Key: key, UploadID: id}
	err := s.meta.view(r.Context(), func(tx *bolt.Tx) error {
		if _, err := getUpload(tx, bucket, key, id); err != nil {
			return err
		}
		prefix := uploadKey(bucket, id)
		c := tx.Bucket(tableParts).Cursor()
		for k, v := c.Seek(prefix); bytes.HasPrefix(k, prefix); k, v = c.Next() {
			n, err := strconv.Atoi(string(k[len(prefix):]))
			if err != nil {
				return fmt.Errorf("part key %q: %w", k, err)
			}
			var row objectRow
			if err := json.Unmarshal(v, &row); err != nil {
				return err
			}
			res.Parts = append(res.Parts, partXML{PartNumber: n, LastModified: row.Modified.Format(timeFormat),
				ETag: `"` + row.ETag + `"`, Size: row.Size})
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeXML(w, http.StatusOK, res)
	return nil
}

// getUpload returns the upload id of bucket/key. An ID of another key is NoSuchUpload too.
func getUpload(tx *bolt.Tx, bucket, key, id string) (uploadRow, error) {
	var u uploadRow
	if !bucketExists(tx, bucket) {
		return u, errNoSuchBucket
	}
	var v []byte
	if t := tx.Bucket(tableUploads); t != nil { // a meta.db from before multipart has the table after its next update
		v = t.Get(uploadKey(bucket, id))
	}
	if v == nil {
		return u, errNoSuchUpload
	}
	if err := json.Unmarshal(v, &u); err != nil {
		return u, err
	}
	if u.Key != key {
		return u, errNoSuchUpload
	}
	return u, nil
}

// listedParts returns the rows of the parts that a Complete names. A missing part or another ETag is InvalidPart.
func listedParts(tx *bolt.Tx, bucket, id string, list []completePart) ([]objectRow, error) {
	parts := make([]objectRow, 0, len(list))
	for _, p := range list {
		v := tx.Bucket(tableParts).Get(partKey(bucket, id, p.PartNumber))
		if v == nil {
			return nil, errInvalidPart
		}
		var row objectRow
		if err := json.Unmarshal(v, &row); err != nil {
			return nil, err
		}
		if strings.Trim(p.ETag, `"`) != row.ETag {
			return nil, errInvalidPart
		}
		parts = append(parts, row)
	}
	return parts, nil
}

// dropUploads deletes the uploads and parts under prefix (uploadKey, or "bucket/" for all) and releases their blobs.
func dropUploads(tx *bolt.Tx, prefix []byte) (bool, error) {
	freed := false
	for _, k := range keysWithPrefix(tx.Bucket(tableParts), prefix) {
		f, err := release(tx, tableParts, k)
		if err != nil {
			return false, err
		}
		freed = freed || f
		if err := tx.Bucket(tableParts).Delete(k); err != nil {
			return false, err
		}
	}
	for _, k := range keysWithPrefix(tx.Bucket(tableUploads), prefix) {
		if err := tx.Bucket(tableUploads).Delete(k); err != nil {
			return false, err
		}
	}
	return freed, nil
}

// keysWithPrefix copies the keys before the caller deletes them: a delete during a cursor walk can skip a key.
func keysWithPrefix(b *bolt.Bucket, prefix []byte) [][]byte {
	var keys [][]byte
	c := b.Cursor()
	for k, _ := c.Seek(prefix); bytes.HasPrefix(k, prefix); k, _ = c.Next() {
		keys = append(keys, bytes.Clone(k))
	}
	return keys
}

// concat reads the part blobs in order, with one file open at a time: 10,000 open parts can pass the open-file limit.
type concat struct {
	ctx   context.Context
	blobs blobStore
	parts []objectRow
	f     *os.File
}

func (c *concat) Read(p []byte) (int, error) {
	for {
		if c.f == nil {
			if len(c.parts) == 0 {
				return 0, io.EOF
			}
			f, err := c.blobs.open(c.ctx, c.parts[0].Blob)
			if err != nil {
				return 0, err
			}
			c.f, c.parts = f, c.parts[1:]
		}
		n, err := c.f.Read(p)
		if err != io.EOF {
			return n, err
		}
		c.f.Close()
		c.f = nil
		if n > 0 {
			return n, nil
		}
	}
}

// Close closes the open part blob after a failed copy; Windows cannot remove an open file.
func (c *concat) Close() error {
	if c.f == nil {
		return nil
	}
	return c.f.Close()
}
