package s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	bolt "go.etcd.io/bbolt"
)

// Scrub checks each blob in dir once and reports to out; true means that a blob is damaged or missing.
func Scrub(ctx context.Context, dir string, out io.Writer, log *slog.Logger) (bool, error) {
	if _, err := os.Stat(filepath.Join(dir, "meta.db")); err != nil {
		return false, fmt.Errorf("no s3d data in %s: %w", dir, err) // else a wrong -data reports a good store
	}
	s := newService(dir, log)
	good, damaged, err := s.checkBlobs(ctx, out)
	if err != nil {
		return false, err
	}
	missing, err := s.reportMissing(ctx, good, out)
	if err != nil {
		return false, err
	}
	unused, err := s.freeUnused(ctx, good)
	if err != nil {
		return false, err
	}
	fmt.Fprintf(out, "scrub: %d good, %d damaged, %d missing, %d unused given to GC\n", len(good), damaged, missing, unused)
	return damaged+missing > 0, nil
}

// checkBlobs hashes with BoltDB closed: a big blob takes longer than the 5 s lock wait of other s3d processes.
func (s *service) checkBlobs(ctx context.Context, out io.Writer) (map[string]bool, int, error) {
	good, damaged := map[string]bool{}, 0
	err := filepath.WalkDir(filepath.Join(s.blobs.dir, "blobs"), func(p string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil // no blob yet
		case err != nil || d.IsDir():
			return err
		}
		name := d.Name()
		if len(name) != 64 || strings.Trim(name, "0123456789abcdef") != "" || p != s.blobs.path(name) {
			fmt.Fprintf(out, "unknown  %q\n", p) // only a blob name can go to path and to gc
			return nil
		}
		sum, read, err := s.blobs.sum(ctx, name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// GC removed it during the walk.
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			fmt.Fprintf(out, "damaged  %s  cannot be read: %v\n", name, err) // such as a bad disk block
			damaged++
		case sum == name:
			good[name] = true
		default:
			switch moved, err := s.quarantine(ctx, name, read); {
			case err != nil:
				fmt.Fprintf(out, "damaged  %s  stays in blobs/: %v\n", name, err) // Windows: a GET has it open
				damaged++
			case moved:
				fmt.Fprintf(out, "damaged  %s  moved to quarantine/\n", name)
				damaged++
			} // else GC or a PUT replaced it during the hash
		}
		return nil
	})
	return good, damaged, err
}

// sum returns the sha256 of the blob hash, and the file that it read.
func (b blobStore) sum(ctx context.Context, hash string) (string, os.FileInfo, error) {
	f, err := b.open(ctx, hash)
	if err != nil {
		return "", nil, err
	}
	defer f.Close() // before the move: Windows cannot move an open file
	fi, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, ctxReader{ctx, f}); err != nil {
		return "", nil, err
	}
	return hex.EncodeToString(h.Sum(nil)), fi, nil
}

// quarantine moves a damaged blob out, as place keeps a blob of the right size; false: the file was replaced.
func (s *service) quarantine(ctx context.Context, hash string, read os.FileInfo) (bool, error) {
	dir := filepath.Join(s.blobs.dir, "quarantine")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	moved := false
	err := s.meta.update(ctx, func(*bolt.Tx) error { // the lock keeps place and collect out
		now, err := os.Stat(s.blobs.path(hash))
		if err != nil || !os.SameFile(read, now) {
			return nil
		}
		moved = true
		return os.Rename(s.blobs.path(hash), filepath.Join(dir, hash))
	})
	return moved, err
}

// reportMissing names each row whose blob is gone; the lock keeps place and collect out, so the check is exact.
func (s *service) reportMissing(ctx context.Context, good map[string]bool, out io.Writer) (int, error) {
	missing := map[string]bool{}
	var lines []string
	err := s.meta.view(ctx, func(tx *bolt.Tx) error {
		if err := tx.Bucket(tableRefs).ForEach(func(k, _ []byte) error {
			if h := string(k); !good[h] {
				if _, err := os.Stat(s.blobs.path(h)); errors.Is(err, fs.ErrNotExist) {
					missing[h] = true
				}
			}
			return nil
		}); err != nil || len(missing) == 0 {
			return err
		}
		for _, table := range [][]byte{tableObjects, tableVersions, tableParts} {
			if err := tx.Bucket(table).ForEach(func(k, v []byte) error {
				row, err := decodeRow(v)
				if err == nil && missing[row.Blob] {
					lines = append(lines, fmt.Sprintf("missing  %s  %s", row.Blob, rowName(table, k, row)))
				}
				return err
			}); err != nil {
				return err
			}
		}
		return nil
	})
	for _, l := range lines {
		fmt.Fprintln(out, l)
	}
	return len(missing), err
}

// rowName names a row; a versions key ends in a 0 byte and 8 bytes of sequence.
func rowName(table, k []byte, row objectRow) string {
	switch {
	case bytes.Equal(table, tableParts):
		return fmt.Sprintf("upload part %q", k)
	case bytes.Equal(table, tableVersions):
		k = k[:len(k)-9]
	}
	return fmt.Sprintf("%q version %s", k, row.versionID())
}

// freeUnused gives blobs with no count to GC; place and its count share a transaction, so no PUT is cut off.
func (s *service) freeUnused(ctx context.Context, good map[string]bool) (int, error) {
	n := 0
	err := s.commit(ctx, func(tx *bolt.Tx) (bool, error) {
		refs, queue := tx.Bucket(tableRefs), tx.Bucket(tableGC)
		for h := range good {
			if count(refs, []byte(h)) == 0 {
				if err := queue.Put([]byte(h), nil); err != nil {
					return false, err
				}
				n++
			}
		}
		return n > 0, nil
	})
	return n, err
}
