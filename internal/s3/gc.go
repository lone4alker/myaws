package s3

import (
	"context"
	"encoding/binary"
	"errors"
	"io/fs"

	bolt "go.etcd.io/bbolt"
)

// addRef counts one more row that uses the blob.
func addRef(tx *bolt.Tx, hash string) error {
	refs := tx.Bucket(tableRefs)
	return refs.Put([]byte(hash), binary.BigEndian.AppendUint64(nil, count(refs, []byte(hash))+1))
}

// removeRow deletes the row at k in table, if it exists, and counts one row less for its blob; true means the count hit 0.
func removeRow(tx *bolt.Tx, table, k []byte) (bool, error) {
	rows := tx.Bucket(table)
	v := rows.Get(k)
	if v == nil {
		return false, nil
	}
	row, err := decodeRow(v)
	if err != nil {
		return false, err
	}
	if err := rows.Delete(k); err != nil || row.Marker {
		return false, err // a delete marker has no blob
	}
	refs, hash := tx.Bucket(tableRefs), []byte(row.Blob)
	if n := count(refs, hash); n > 1 {
		return false, refs.Put(hash, binary.BigEndian.AppendUint64(nil, n-1))
	}
	if err := refs.Delete(hash); err != nil {
		return false, err
	}
	return true, tx.Bucket(tableGC).Put(hash, nil)
}

// count is the number of rows that use the blob hash.
func count(refs *bolt.Bucket, hash []byte) uint64 {
	if v := refs.Get(hash); v != nil {
		return binary.BigEndian.Uint64(v)
	}
	return 0
}

// commit runs fn in one update, then collects the blobs that fn freed.
func (s *service) commit(ctx context.Context, fn func(*bolt.Tx) (bool, error)) error {
	var freed bool
	err := s.meta.update(ctx, func(tx *bolt.Tx) (err error) {
		freed, err = fn(tx)
		return err
	})
	if err == nil && freed {
		s.collect(ctx)
	}
	return err
}

// collect runs after the commit, so a failed commit cannot lose a blob; the write is done, so it only logs errors.
func (s *service) collect(ctx context.Context) {
	err := s.meta.update(ctx, func(tx *bolt.Tx) error {
		queue, refs := tx.Bucket(tableGC), tx.Bucket(tableRefs)
		for _, h := range keysWithPrefix(queue, nil) {
			// The bbolt lock keeps PUTs out, so the count cannot change before the remove.
			if count(refs, h) == 0 {
				if err := s.blobs.remove(string(h)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					s.log.Warn("gc: blob stays for the next collect", "blob", string(h), "err", err) // Windows: a GET has it open
					continue
				}
			}
			if err := queue.Delete(h); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.log.Warn("gc: collect failed", "err", err)
	}
}
