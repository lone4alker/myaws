package s3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"
)

// open creates the tables, so every transaction finds them.
var (
	tableBuckets  = []byte("buckets")
	tableObjects  = []byte("objects") // the latest version of each key, if it is an object, so a list and a GET read one row
	tableRefs     = []byte("refs")    // blob hash → count of rows that use it
	tableGC       = []byte("gc")      // blob hashes at count 0, waiting for collect
	tableUploads  = []byte("uploads")
	tableParts    = []byte("parts")
	tableVersions = []byte("versions") // the old versions and the delete markers, newest first for each key
	tables        = [][]byte{tableBuckets, tableObjects, tableRefs, tableGC, tableUploads, tableParts, tableVersions}
)

// objectKey is the row key in tableObjects; a bucket name has no "/", so the split is unique.
func objectKey(bucket, key string) []byte { return []byte(bucket + "/" + key) }

// uploadKey ends in "/": it is the prefix of the part keys, and the ID "ab" cannot match the parts of "abc".
func uploadKey(bucket, id string) []byte { return []byte(bucket + "/" + id + "/") }

// partKey pads the part number, so the parts of an upload sort by number.
func partKey(bucket, id string, n int) []byte { return fmt.Appendf(uploadKey(bucket, id), "%05d", n) }

// getJSON reads the row at k in table into row; a missing row is the error missing.
func getJSON(tx *bolt.Tx, table, k []byte, row any, missing error) error {
	v := tx.Bucket(table).Get(k)
	if v == nil {
		return missing
	}
	return json.Unmarshal(v, row)
}

// putJSON stores row as JSON at k in table.
func putJSON(tx *bolt.Tx, table, k []byte, row any) error {
	v, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return tx.Bucket(table).Put(k, v)
}

// meta opens bbolt for one transaction at a time, so concurrent s3d processes take turns on its file lock.
type meta struct {
	path    string
	timeout time.Duration
}

func (m meta) update(ctx context.Context, fn func(*bolt.Tx) error) error {
	return m.open(ctx, func(db *bolt.DB) error { return db.Update(fn) })
}

func (m meta) view(ctx context.Context, fn func(*bolt.Tx) error) error {
	return m.open(ctx, func(db *bolt.DB) error { return db.View(fn) })
}

// open turns a lock wait past timeout into SlowDown, which tells a client that it can try again.
func (m meta) open(ctx context.Context, fn func(*bolt.DB) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	db, err := bolt.Open(m.path, 0o600, &bolt.Options{Timeout: m.timeout})
	if errors.Is(err, bolterrors.ErrTimeout) {
		return errSlowDown
	}
	if err != nil {
		return fmt.Errorf("opening %s: %w", m.path, err)
	}
	defer func() { err = errors.Join(err, db.Close()) }() // so a panic in fn also releases the file lock
	if err := createTables(db); err != nil {
		return fmt.Errorf("creating the tables in %s: %w", m.path, err)
	}
	return fn(db)
}

// createTables writes only when a table is missing: in a new meta.db, or in one from before that table existed.
func createTables(db *bolt.DB) error {
	var missing bool
	if err := db.View(func(tx *bolt.Tx) error {
		missing = slices.ContainsFunc(tables, func(t []byte) bool { return tx.Bucket(t) == nil })
		return nil
	}); err != nil || !missing {
		return err
	}
	return db.Update(func(tx *bolt.Tx) error {
		for _, t := range tables {
			if _, err := tx.CreateBucketIfNotExists(t); err != nil {
				return err
			}
		}
		return nil
	})
}
