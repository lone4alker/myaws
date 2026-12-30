package s3

import (
	"context"
	"errors"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"
)

// The first update creates the tables; a view before it sees none.
var (
	tableBuckets = []byte("buckets")
	tableObjects = []byte("objects")
	tableRefs    = []byte("refs") // blob hash → count of rows that use it
	tableGC      = []byte("gc")   // blob hashes at count 0, waiting for collect
	tableUploads = []byte("uploads")
	tableParts   = []byte("parts")
	tables       = [][]byte{tableBuckets, tableObjects, tableRefs, tableGC, tableUploads, tableParts}
)

// objectKey is the row key in tableObjects; a bucket name has no "/", so the split is unique.
func objectKey(bucket, key string) []byte { return []byte(bucket + "/" + key) }

// uploadKey ends in "/": it is the prefix of the part keys, and the ID "ab" cannot match the parts of "abc".
func uploadKey(bucket, id string) []byte { return []byte(bucket + "/" + id + "/") }

// partKey pads the part number, so the parts of an upload sort by number.
func partKey(bucket, id string, n int) []byte { return fmt.Appendf(uploadKey(bucket, id), "%05d", n) }

// meta opens bbolt for one transaction at a time, so concurrent s3d processes take turns on its file lock.
type meta struct {
	path    string
	timeout time.Duration
}

// update creates the tables in the same transaction, so fn always finds them.
func (m meta) update(ctx context.Context, fn func(*bolt.Tx) error) error {
	return m.open(ctx, func(db *bolt.DB) error {
		return db.Update(func(tx *bolt.Tx) error {
			for _, t := range tables {
				if _, err := tx.CreateBucketIfNotExists(t); err != nil {
					return err
				}
			}
			return fn(tx)
		})
	})
}

func (m meta) view(ctx context.Context, fn func(*bolt.Tx) error) error {
	return m.open(ctx, func(db *bolt.DB) error { return db.View(fn) })
}

// open turns a lock wait past timeout into SlowDown, so the client tries again.
func (m meta) open(ctx context.Context, fn func(*bolt.DB) error) error {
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
	return errors.Join(fn(db), db.Close())
}
