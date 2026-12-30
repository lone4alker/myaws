package s3

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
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

func (row objectRow) versionID() string {
	if row.Version == "" {
		return nullVersion
	}
	return row.Version
}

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
	v := tx.Bucket(tableBuckets).Get([]byte(bucket))
	if v == nil {
		return "", errNoSuchBucket
	}
	var row bucketRow
	err := json.Unmarshal(v, &row)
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
	v, err := json.Marshal(row)
	if err != nil {
		return false, err
	}
	if row.Marker {
		return freed, tx.Bucket(tableVersions).Put(versionKey(bucket, key, seq), v)
	}
	return freed, tx.Bucket(tableObjects).Put(objectKey(bucket, key), v)
}

// retire takes the latest object of bucket/key out of tableObjects. It becomes an old version, but a null version
// goes away when versioning is not enabled; a suspended bucket also drops an old null version.
func retire(tx *bolt.Tx, bucket, key, state string) (bool, error) {
	objects, k := tx.Bucket(tableObjects), objectKey(bucket, key)
	var freed bool
	if v := objects.Get(k); v != nil {
		cur, err := decodeRow(v)
		if err != nil {
			return false, err
		}
		if cur.Version == "" && state != versioningEnabled {
			if freed, err = removeRow(tx, tableObjects, k); err != nil {
				return false, err
			}
		} else {
			if err := tx.Bucket(tableVersions).Put(versionKey(bucket, key, cur.Seq), bytes.Clone(v)); err != nil {
				return false, err
			}
			if err := objects.Delete(k); err != nil {
				return false, err
			}
		}
	}
	if state != versioningSuspended {
		return freed, nil
	}
	_, table, nk, err := findVersion(tx, bucket, key, nullVersion)
	if err == errNoSuchVersion {
		return freed, nil
	}
	if err != nil {
		return false, err
	}
	dropped, err := removeRow(tx, table, nk)
	return freed || dropped, err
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
	versions := tx.Bucket(tableVersions)
	if id != nullVersion {
		vk := versionKey(bucket, key, seq)
		if v := versions.Get(vk); v != nil {
			if row, err := decodeRow(v); err != nil || row.versionID() == id { // a null version can have this sequence too
				return row, tableVersions, vk, err
			}
		}
		return objectRow{}, nil, nil, errNoSuchVersion
	}
	// shortcut: the null version is found by a walk over the versions of its key; index it if keys get many versions.
	p := versionPrefix(bucket, key)
	c := versions.Cursor()
	for vk, v := c.Seek(p); bytes.HasPrefix(vk, p); vk, v = c.Next() {
		if row, err := decodeRow(v); err != nil || row.Version == "" {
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
		b := tx.Bucket(tableBuckets)
		v := b.Get([]byte(bucket))
		if v == nil {
			return errNoSuchBucket
		}
		var row bucketRow
		if err := json.Unmarshal(v, &row); err != nil {
			return err
		}
		row.Versioning = cfg.Status
		v, err := json.Marshal(row)
		if err != nil {
			return err
		}
		return b.Put([]byte(bucket), v)
	})
}

// getVersioning is GetBucketVersioning; a bucket that never had versioning has no Status.
func (s *service) getVersioning(w http.ResponseWriter, r *http.Request, bucket string) error {
	var state string
	err := s.meta.view(r.Context(), func(tx *bolt.Tx) error {
		var err error
		state, err = versioning(tx, bucket)
		return err
	})
	if err != nil {
		return err
	}
	writeXML(w, http.StatusOK, versioningConfiguration{XMLName: xml.Name{Space: "urn:myaws:s3", Local: "VersioningConfiguration"}, Status: state})
	return nil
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

type versionXML struct {
	XMLName      xml.Name `xml:"Version"`
	Key          string
	VersionId    string
	IsLatest     bool
	LastModified string
	ETag         string
	Size         int64
}

type markerXML struct {
	XMLName      xml.Name `xml:"DeleteMarker"`
	Key          string
	VersionId    string
	IsLatest     bool
	LastModified string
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
		objects, versions := tx.Bucket(tableObjects), tx.Bucket(tableVersions)
		seekO, seekV, err := versionsStart(tx, bucket, res)
		if err != nil {
			return err
		}
		oc, vc := objects.Cursor(), versions.Cursor()
		ok, ov := oc.Seek(maxBytes(prefix, seekO))
		vk, vv := vc.Seek(maxBytes(prefix, seekV))
		n, last, lastID := 0, "", ""
		full := func() bool {
			if n < res.MaxKeys {
				n++
				return false
			}
			res.IsTruncated, res.NextKeyMarker, res.NextVersionIdMarker = true, last, lastID
			return true
		}
		add := func(key string, v []byte, isLatest bool) error {
			row, err := decodeRow(v)
			if err != nil {
				return err
			}
			last, lastID = key, row.versionID()
			if row.Marker {
				res.Entries = append(res.Entries, markerXML{Key: key, VersionId: lastID, IsLatest: isLatest,
					LastModified: row.Modified.Format(timeFormat)})
				return nil
			}
			res.Entries = append(res.Entries, versionXML{Key: key, VersionId: lastID, IsLatest: isLatest,
				LastModified: row.Modified.Format(timeFormat), ETag: `"` + row.ETag + `"`, Size: row.Size})
			return nil
		}
		for {
			hasO, hasV := bytes.HasPrefix(ok, prefix), bytes.HasPrefix(vk, prefix)
			var key string
			switch {
			case hasO && hasV:
				key = min(string(ok[len(base):]), string(vk[len(base):len(vk)-9]))
			case hasO:
				key = string(ok[len(base):])
			case hasV:
				key = string(vk[len(base) : len(vk)-9]) // the 0 byte and the sequence end the row key
			default:
				return nil
			}
			if p, isPrefix := commonPrefix(key, res.Prefix, res.Delimiter); isPrefix {
				if full() {
					return nil
				}
				res.CommonPrefixes = append(res.CommonPrefixes, prefixXML{p})
				last, lastID = p, ""
				skip := append(objectKey(bucket, p), 0xff) // keys are UTF-8, so no key under p has 0xff next
				ok, ov = oc.Seek(skip)
				vk, vv = vc.Seek(skip)
				continue
			}
			hasLatest := objects.Get(objectKey(bucket, key)) != nil
			if hasO && string(ok[len(base):]) == key {
				if full() {
					return nil
				}
				if err := add(key, ov, true); err != nil {
					return err
				}
				ok, ov = oc.Next()
			}
			vp := versionPrefix(bucket, key)
			newest, _ := versions.Cursor().Seek(vp)
			for ; bytes.HasPrefix(vk, vp); vk, vv = vc.Next() {
				if full() {
					return nil
				}
				if err := add(key, vv, !hasLatest && bytes.Equal(vk, newest)); err != nil {
					return err
				}
			}
		}
	})
	if err != nil {
		return err
	}
	writeXML(w, http.StatusOK, res)
	return nil
}

// versionsStart returns the first row keys after the markers, in tableObjects and in tableVersions.
func versionsStart(tx *bolt.Tx, bucket string, res listVersionsResult) ([]byte, []byte, error) {
	km := res.KeyMarker
	if km == "" {
		return nil, nil, nil
	}
	k := objectKey(bucket, km)
	if !strings.HasPrefix(km, res.Prefix) {
		return k, k, nil // the prefix seek starts later, or no key matches
	}
	if p, ok := commonPrefix(km, res.Prefix, res.Delimiter); ok && p == km {
		skip := append(k, 0xff) // the marker is a common prefix: skip all keys under it
		return skip, skip, nil
	}
	afterO, afterV := append(bytes.Clone(k), 0), append(bytes.Clone(k), 1) // the keys after km, and the rows after km's own
	if res.VersionIdMarker == "" {
		return afterO, afterV, nil
	}
	seq, err := parseVersion(res.VersionIdMarker)
	if err != nil {
		return nil, nil, err
	}
	if res.VersionIdMarker == nullVersion {
		row, _, _, err := findVersion(tx, bucket, km, nullVersion)
		if err != nil && err != errNoSuchVersion {
			return nil, nil, err
		}
		seq = row.Seq
	}
	if seq > 0 {
		afterV = versionKey(bucket, km, seq-1) // the versions of km that are older than the marker
	}
	return afterO, afterV, nil
}
