package s3

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"time"

	bolt "go.etcd.io/bbolt"
)

// timeFormat is the date format of S3 XML.
const timeFormat = "2006-01-02T15:04:05.000Z"

// bucketRow is the value of a row in tableBuckets.
type bucketRow struct {
	Created    time.Time `json:"created"`
	Versioning string    `json:"versioning,omitempty"` // "", Enabled or Suspended
}

type listAllMyBucketsResult struct {
	XMLName xml.Name    `xml:"urn:myaws:s3 ListAllMyBucketsResult"`
	Buckets []bucketXML `xml:"Buckets>Bucket"`
}

type bucketXML struct {
	Name         string
	CreationDate string
}

func bucketExists(tx *bolt.Tx, name string) bool {
	return tx.Bucket(tableBuckets).Get([]byte(name)) != nil
}

// bucketEmpty seeks to "name/", not "name", so keys of bucket "name2" do not count. Old versions and delete markers count.
func bucketEmpty(tx *bolt.Tx, name string) bool {
	prefix := objectKey(name, "")
	for _, t := range [][]byte{tableObjects, tableVersions} {
		if k, _ := tx.Bucket(t).Cursor().Seek(prefix); bytes.HasPrefix(k, prefix) {
			return false
		}
	}
	return true
}

func (s *service) createBucket(w http.ResponseWriter, r *http.Request, name string) error {
	if !validBucketName(name) {
		return errInvalidBucketName
	}
	err := s.meta.update(r.Context(), func(tx *bolt.Tx) error {
		if bucketExists(tx, name) {
			return errBucketAlreadyOwnedByYou
		}
		v, err := json.Marshal(bucketRow{Created: time.Now().UTC()})
		if err != nil {
			return err
		}
		return tx.Bucket(tableBuckets).Put([]byte(name), v)
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/"+name)
	return nil
}

func (s *service) headBucket(r *http.Request, name string) error {
	return s.meta.view(r.Context(), func(tx *bolt.Tx) error {
		if !bucketExists(tx, name) {
			return errNoSuchBucket
		}
		return nil
	})
}

// deleteBucket also drops the uploads in progress: no ListMultipartUploads exists to find them later.
func (s *service) deleteBucket(w http.ResponseWriter, r *http.Request, name string) error {
	var freed bool
	err := s.meta.update(r.Context(), func(tx *bolt.Tx) error {
		if !bucketExists(tx, name) {
			return errNoSuchBucket
		}
		if !bucketEmpty(tx, name) {
			return errBucketNotEmpty
		}
		var err error
		if freed, err = dropUploads(tx, objectKey(name, "")); err != nil {
			return err
		}
		return tx.Bucket(tableBuckets).Delete([]byte(name))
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

func (s *service) listBuckets(w http.ResponseWriter, r *http.Request) error {
	var res listAllMyBucketsResult
	err := s.meta.view(r.Context(), func(tx *bolt.Tx) error {
		return tx.Bucket(tableBuckets).ForEach(func(k, v []byte) error {
			var row bucketRow
			if err := json.Unmarshal(v, &row); err != nil {
				return err
			}
			res.Buckets = append(res.Buckets, bucketXML{Name: string(k), CreationDate: row.Created.Format(timeFormat)})
			return nil
		})
	})
	if err != nil {
		return err
	}
	writeXML(w, http.StatusOK, res)
	return nil
}
