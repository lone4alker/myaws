package s3

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/xml"
	"io"
	"net/http"
	"strconv"
	"strings"

	bolt "go.etcd.io/bbolt"
)

// The versioning states of a bucket; "" is a bucket that never had versioning, and a bucket never goes back to it.
const (
	versioningEnabled   = "Enabled"
	versioningSuspended = "Suspended"
)

const (
	nullVersion   = "null" // the version ID of a write when versioning is not enabled
	versionHeader = "x-amz-version-id"
	markerHeader  = "x-amz-delete-marker"
	maxConfigBody = 64 << 10
)

// versionPrefix ends in a 0 byte: no key has one, so the rows of "a" sort before the rows of "a!" and never mix.
func versionPrefix(bucket, key string) []byte { return append(objectKey(bucket, key), 0) }

// versionKey inverts seq, so the newest version of a key sorts first.
func versionKey(bucket, key string, seq uint64) []byte {
	return binary.BigEndian.AppendUint64(versionPrefix(bucket, key), ^seq)
}

func (row objectRow) versionID() string { return cmp.Or(row.Version, nullVersion) }

// formatVersion writes seq in hex with no padding, so an ID is short enough for a list column.
func formatVersion(seq uint64) string { return strconv.FormatUint(seq, 16) }

// parseVersion returns the sequence in a version ID, 0 for "null"; findVersion then matches the exact ID.
func parseVersion(id string) (uint64, error) {
	if id == nullVersion {
		return 0, nil
	}
	seq, err := strconv.ParseUint(id, 16, 64)
	if err != nil || seq == 0 {
		return 0, errInvalidVersion
	}
	return seq, nil
}

// versioning returns the versioning state of the bucket, or NoSuchBucket.
func versioning(tx *bolt.Tx, bucket string) (string, error) {
	var row bucketRow
	err := getJSON(tx, tableBuckets, []byte(bucket), &row, errNoSuchBucket)
	return row.Versioning, err
}

// putLatest makes row the latest version of bucket/key and counts its blob; true means a blob went into tableGC.
func putLatest(tx *bolt.Tx, bucket, key, state string, row *objectRow) (bool, error) {
	seq, err := tx.Bucket(tableVersions).NextSequence()
	if err != nil {
		return false, err
	}
	row.Seq, row.Version = seq, ""
	if state == versioningEnabled {
		row.Version = formatVersion(seq)
	}
	if !row.Marker {
		if err := addRef(tx, row.Blob); err != nil { // before retire: the same blob again queues nothing
			return false, err
		}
	}
	freed, err := retire(tx, bucket, key, state)
	if err != nil {
		return false, err
	}
	if row.Marker {
		return freed, putJSON(tx, tableVersions, versionKey(bucket, key, seq), row)
	}
	return freed, putJSON(tx, tableObjects, objectKey(bucket, key), row)
}

// retire makes room for a new latest version: without versioning the null version goes away, then a latest object becomes an old version.
func retire(tx *bolt.Tx, bucket, key, state string) (freed bool, err error) {
	if state != versioningEnabled {
		if _, freed, err = deleteVersion(tx, bucket, key, nullVersion); err != nil {
			return false, err
		}
	}
	objects, k := tx.Bucket(tableObjects), objectKey(bucket, key)
	v := objects.Get(k)
	if v == nil {
		return freed, nil
	}
	row, err := decodeRow(v)
	if err != nil {
		return false, err
	}
	if err := tx.Bucket(tableVersions).Put(versionKey(bucket, key, row.Seq), bytes.Clone(v)); err != nil {
		return false, err
	}
	return freed, objects.Delete(k)
}

// findVersion returns version id of bucket/key, and the table and the row key that hold it.
func findVersion(tx *bolt.Tx, bucket, key, id string) (objectRow, []byte, []byte, error) {
	if !bucketExists(tx, bucket) {
		return objectRow{}, nil, nil, errNoSuchBucket
	}
	seq, err := parseVersion(id)
	if err != nil {
		return objectRow{}, nil, nil, err
	}
	k := objectKey(bucket, key)
	if v := tx.Bucket(tableObjects).Get(k); v != nil {
		if row, err := decodeRow(v); err != nil || row.versionID() == id {
			return row, tableObjects, k, err
		}
	}
	// shortcut: the null version is found by a walk over the versions of its key; index it if keys get many versions.
	p := versionPrefix(bucket, key)
	if id != nullVersion {
		p = versionKey(bucket, key, seq) // one row at most, and it can be the null version
	}
	c := tx.Bucket(tableVersions).Cursor()
	for vk, v := c.Seek(p); bytes.HasPrefix(vk, p); vk, v = c.Next() {
		if row, err := decodeRow(v); err != nil || row.versionID() == id {
			return row, tableVersions, bytes.Clone(vk), err
		}
	}
	return objectRow{}, nil, nil, errNoSuchVersion
}

// latest returns the latest version of bucket/key: its row in tableObjects, or the delete marker that hides it.
func latest(tx *bolt.Tx, bucket, key string) (objectRow, error) {
	row, err := getRow(tx, bucket, key)
	if err != errNoSuchKey {
		return row, err
	}
	p := versionPrefix(bucket, key)
	if vk, v := tx.Bucket(tableVersions).Cursor().Seek(p); bytes.HasPrefix(vk, p) {
		if row, err := decodeRow(v); err != nil || row.Marker {
			return row, err
		}
	}
	return objectRow{}, errNoSuchKey
}

// deleteVersion removes version id of bucket/key for good, then the next old object becomes the latest.
// A missing version is not an error, as for a DELETE of a missing key.
func deleteVersion(tx *bolt.Tx, bucket, key, id string) (objectRow, bool, error) {
	row, table, k, err := findVersion(tx, bucket, key, id)
	if err == errNoSuchVersion {
		return objectRow{}, false, nil
	}
	if err != nil {
		return row, false, err
	}
	freed, err := removeRow(tx, table, k)
	if err != nil {
		return row, false, err
	}
	return row, freed, promote(tx, bucket, key)
}

// promote moves the newest old version into tableObjects when no latest object is there; a delete marker stays.
func promote(tx *bolt.Tx, bucket, key string) error {
	objects, k := tx.Bucket(tableObjects), objectKey(bucket, key)
	if objects.Get(k) != nil {
		return nil
	}
	p, versions := versionPrefix(bucket, key), tx.Bucket(tableVersions)
	vk, v := versions.Cursor().Seek(p)
	if !bytes.HasPrefix(vk, p) {
		return nil
	}
	if row, err := decodeRow(v); err != nil || row.Marker {
		return err
	}
	if err := objects.Put(k, bytes.Clone(v)); err != nil {
		return err
	}
	return versions.Delete(bytes.Clone(vk))
}

// setVersion sends the version ID of row; S3 sends none for a bucket that never had versioning.
func setVersion(h http.Header, state string, row objectRow) {
	if state != "" {
		h.Set(versionHeader, row.versionID())
	}
}

// versioningConfiguration has no tag on XMLName: a request can use any namespace, and the reply uses ours.
type versioningConfiguration struct {
	XMLName xml.Name
	Status  string `xml:",omitempty"`
}

// putVersioning is PutBucketVersioning; a bucket can go to Enabled or Suspended, never back to none.
func (s *service) putVersioning(r *http.Request, bucket string) error {
	var cfg versioningConfiguration
	err := xml.NewDecoder(io.LimitReader(r.Body, maxConfigBody)).Decode(&cfg)
	if err != nil || cfg.XMLName.Local != "VersioningConfiguration" ||
		(cfg.Status != versioningEnabled && cfg.Status != versioningSuspended) {
		return errMalformedXML
	}
	return s.meta.update(r.Context(), func(tx *bolt.Tx) error {
		var row bucketRow
		if err := getJSON(tx, tableBuckets, []byte(bucket), &row, errNoSuchBucket); err != nil {
			return err
		}
		row.Versioning = cfg.Status
		return putJSON(tx, tableBuckets, []byte(bucket), row)
	})
}

// getVersioning is GetBucketVersioning; a bucket that never had versioning has no Status.
func (s *service) getVersioning(w http.ResponseWriter, r *http.Request, bucket string) error {
	var state string
	err := s.meta.view(r.Context(), func(tx *bolt.Tx) (err error) {
		state, err = versioning(tx, bucket)
		return err
	})
	return reply(w, err, versioningConfiguration{XMLName: xml.Name{Space: "urn:myaws:s3", Local: "VersioningConfiguration"}, Status: state})
}

type listVersionsResult struct {
	XMLName             xml.Name `xml:"urn:myaws:s3 ListVersionsResult"`
	Name                string
	Prefix              string
	KeyMarker           string
	VersionIdMarker     string
	NextKeyMarker       string `xml:",omitempty"`
	NextVersionIdMarker string `xml:",omitempty"`
	MaxKeys             int
	Delimiter           string `xml:",omitempty"`
	IsTruncated         bool
	Entries             []any // versionXML and markerXML in list order: S3 mixes the two elements
	CommonPrefixes      []prefixXML
}

type markerXML struct {
	XMLName      xml.Name `xml:"DeleteMarker"`
	Key          string
	VersionId    string
	IsLatest     bool
	LastModified string
}

type versionXML struct {
	XMLName xml.Name `xml:"Version"`
	markerXML
	ETag string
	Size int64
}

// listVersions is ListObjectVersions: one walk that merges tableObjects and tableVersions, both sorted by key.
// The markers are the last entry of the page before, and the walk starts after it.
func (s *service) listVersions(w http.ResponseWriter, r *http.Request, bucket string) error {
	q := r.URL.Query()
	res := listVersionsResult{Name: bucket, Prefix: q.Get("prefix"), Delimiter: q.Get("delimiter"),
		KeyMarker: q.Get("key-marker"), VersionIdMarker: q.Get("version-id-marker")}
	var err error
	if res.MaxKeys, err = maxKeys(q.Get("max-keys")); err != nil {
		return err
	}
	if res.VersionIdMarker != "" && res.KeyMarker == "" {
		return errInvalidArgument
	}
	base, prefix := objectKey(bucket, ""), objectKey(bucket, res.Prefix)
	err = s.meta.view(r.Context(), func(tx *bolt.Tx) error {
		if !bucketExists(tx, bucket) {
			return errNoSuchBucket
		}
		start, err := versionsStart(tx, bucket, res)
		if err != nil {
			return err
		}
		objects, versions := tx.Bucket(tableObjects).Cursor(), tx.Bucket(tableVersions).Cursor()
		ok, ov := objects.Seek(start)
		vk, vv := versions.Seek(start)
		last, lastID := "", ""
		for n := 0; res.MaxKeys > 0; n++ { // with max-keys=0, no page would be the last
			hasO := bytes.HasPrefix(ok, prefix)
			// vk is a key, a 0 byte and 8 bytes of sequence; a prefix with a 0 byte must not match past the key.
			hasV := vk != nil && bytes.HasPrefix(vk[:len(vk)-9], prefix)
			if !hasO && !hasV {
				return nil
			}
			if n == res.MaxKeys {
				res.IsTruncated, res.NextKeyMarker, res.NextVersionIdMarker = true, last, lastID
				return nil
			}
			isObject := hasO && (!hasV || bytes.Compare(ok, vk) < 0) // the object of a key sorts before its old versions
			k, v := ok, ov
			if !isObject {
				k, v = vk[:len(vk)-9], vv
			}
			key := string(k[len(base):])
			if p, isPrefix := commonPrefix(key, res.Prefix, res.Delimiter); isPrefix {
				res.CommonPrefixes = append(res.CommonPrefixes, prefixXML{p})
				last, lastID = p, ""
				skip := append(objectKey(bucket, p), 0xff) // keys are UTF-8, so no key under p has 0xff next
				ok, ov = objects.Seek(skip)
				vk, vv = versions.Seek(skip)
				continue
			}
			row, err := decodeRow(v)
			if err != nil {
				return err
			}
			cur, err := latest(tx, bucket, key)
			if err != nil {
				return err
			}
			last, lastID = key, row.versionID()
			e := markerXML{Key: key, VersionId: lastID, IsLatest: row.Seq == cur.Seq, LastModified: row.Modified.Format(timeFormat)}
			if row.Marker {
				res.Entries = append(res.Entries, e)
			} else {
				res.Entries = append(res.Entries, versionXML{markerXML: e, ETag: `"` + row.ETag + `"`, Size: row.Size})
			}
			if isObject {
				ok, ov = objects.Next()
			} else {
				vk, vv = versions.Next()
			}
		}
		return nil
	})
	return reply(w, err, res)
}

// versionsStart returns the row key where the page starts, in tableObjects and in tableVersions.
func versionsStart(tx *bolt.Tx, bucket string, res listVersionsResult) ([]byte, error) {
	km := res.KeyMarker
	if km == "" || !strings.HasPrefix(km, res.Prefix) {
		return objectKey(bucket, max(km, res.Prefix)), nil
	}
	k := objectKey(bucket, km)
	if p, ok := commonPrefix(km, res.Prefix, res.Delimiter); ok && p == km {
		return append(k, 0xff), nil // the marker is a common prefix: skip all keys under it
	}
	if res.VersionIdMarker == "" {
		return append(k, 1), nil // the versions of km have a 0 byte here, and no key has a 0 or a 1
	}
	seq, err := parseVersion(res.VersionIdMarker)
	if err != nil {
		return nil, err
	}
	if res.VersionIdMarker == nullVersion {
		row, _, _, err := findVersion(tx, bucket, km, nullVersion)
		if err == errNoSuchVersion {
			return k, nil // it is gone, so nothing tells its place: list the versions of km again
		}
		if err != nil {
			return nil, err
		}
		seq = row.Seq
	}
	row, err := getRow(tx, bucket, km)
	switch {
	case err == nil && row.Seq < seq:
		return k, nil // the latest one is older than the marker, because a client deleted the versions that it listed
	case err != nil && err != errNoSuchKey:
		return nil, err
	}
	return append(versionKey(bucket, km, seq), 0), nil // the versions of km that are older than the marker
}
