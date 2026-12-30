package s3

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io/fs"

	bolt "go.etcd.io/bbolt"
)

// addRef counts one more row that uses the blob.
func addRef(tx *bolt.Tx, hash string) error {
	refs := tx.Bucket(tableRefs)
	return refs.Put([]byte(hash), binary.BigEndian.AppendUint64(nil, count(refs, []byte(hash))+1))
}

// store moves tb into the blob store, then links the row at k in table to it.
func (s *service) store(ctx context.Context, tx *bolt.Tx, table, k []byte, tb tempBlob, row []byte) (bool, error) {
	if err := s.blobs.place(ctx, tb); err != nil {
		return false, err
	}
	return link(tx, table, k, tb.hash, row)
}

// link points the row at k in table to blob hash and releases its old blob; true means that blob went into tableGC.
func link(tx *bolt.Tx, table, k []byte, hash string, row []byte) (bool, error) {
	if err := addRef(tx, hash); err != nil { // before release: the same blob again queues nothing
		return false, err
	}
	freed, err := release(tx, table, k)
	if err != nil {
		return false, err
	}
	return freed, tx.Bucket(table).Put(k, row)
}

// release counts one row less for the blob of the row at k in table, if it exists; true means the count hit 0.
func release(tx *bolt.Tx, table, k []byte) (bool, error) {
	v := tx.Bucket(table).Get(k)
	if v == nil {
		return false, nil
	}
	var row objectRow
	if err := json.Unmarshal(v, &row); err != nil {
		return false, err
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

// collect runs after the commit, so a failed commit cannot lose a blob; the write is done, so it only logs errors.
func (s *service) collect(ctx context.Context) {
	err := s.meta.update(ctx, func(tx *bolt.Tx) error {
		queue, refs := tx.Bucket(tableGC), tx.Bucket(tableRefs)
		var hashes []string
		if err := queue.ForEach(func(k, _ []byte) error {
			hashes = append(hashes, string(k))
			return nil
		}); err != nil {
			return err
		}
		for _, h := range hashes {
			// The bbolt lock keeps PUTs out, so the count cannot change before the remove.
			if count(refs, []byte(h)) == 0 {
				if err := s.blobs.remove(h); err != nil && !errors.Is(err, fs.ErrNotExist) {
					s.log.Warn("gc: blob stays for the next collect", "blob", h, "err", err) // Windows: a GET has it open
					continue
				}
			}
			if err := queue.Delete([]byte(h)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.log.Warn("gc: collect failed", "err", err)
	}
}
