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

// release counts one row less for the blob of the row at k, if that row exists.
// At 0 the blob goes into tableGC, and release returns true.
func release(tx *bolt.Tx, k []byte) (bool, error) {
	v := tx.Bucket(tableObjects).Get(k)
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

func count(refs *bolt.Bucket, hash []byte) uint64 {
	if v := refs.Get(hash); v != nil {
		return binary.BigEndian.Uint64(v)
	}
	return 0
}

// collect removes the blobs in tableGC that no row uses. It runs after the commit that
// queued them, so a failed commit cannot leave a row without its blob. The object
// operation has already committed, so collect logs its errors and does not return them.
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
