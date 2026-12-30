package s3

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// blobStore names each file by its sha256; tmp/ is beside blobs/ so a rename stays atomic.
type blobStore struct{ dir string }

type tempBlob struct {
	path string
	hash string // hex sha256, the blob name
	md5  []byte // the S3 ETag, not a security check
	size int64
}

// remove is best effort: removeStale deletes what a failed remove leaves.
func (t tempBlob) remove() { os.Remove(t.path) }

func (b blobStore) path(hash string) string {
	return filepath.Join(b.dir, "blobs", hash[:2], hash)
}

// write copies r to a temp blob.
func (b blobStore) write(ctx context.Context, r io.Reader) (tempBlob, error) {
	return b.fill(func(w io.Writer) (int64, error) { return io.Copy(w, ctxReader{ctx, r}) })
}

// fill makes a synced temp file with the bytes that copyTo writes; on error it leaves no file.
func (b blobStore) fill(copyTo func(io.Writer) (int64, error)) (tempBlob, error) {
	dir := filepath.Join(b.dir, "tmp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return tempBlob{}, fmt.Errorf("making %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "put-*")
	if err != nil {
		return tempBlob{}, fmt.Errorf("making a temp file: %w", err)
	}
	sha, md := sha256.New(), md5.New()
	n, err := copyTo(io.MultiWriter(f, sha, md))
	if err == nil {
		err = f.Sync() // bytes reach the disk before the rename names them
	}
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return tempBlob{}, fmt.Errorf("writing a temp blob: %w", err)
	}
	return tempBlob{path: f.Name(), hash: hex.EncodeToString(sha.Sum(nil)), md5: md.Sum(nil), size: n}, nil
}

// place moves t into blobs/. It never deletes t: the caller does, so a failed delete cannot fail a PUT.
func (b blobStore) place(ctx context.Context, t tempBlob) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	final := b.path(t.hash)
	if fi, err := os.Stat(final); err == nil && fi.Size() == t.size {
		return nil // already stored; a wrong size means damage, so replace it
	}
	shard := filepath.Dir(final)
	if err := os.MkdirAll(shard, 0o755); err != nil {
		return fmt.Errorf("making %s: %w", shard, err)
	}
	if err := os.Rename(t.path, final); err != nil {
		return fmt.Errorf("placing blob %s: %w", t.hash, err)
	}
	return errors.Join(syncDir(shard), syncDir(filepath.Dir(shard)))
}

func (b blobStore) remove(hash string) error { return os.Remove(b.path(hash)) }

// removeStale deletes temp files that no write touched for maxAge: a crash or a failed remove left them.
func (b blobStore) removeStale(maxAge time.Duration) {
	dir := filepath.Join(b.dir, "tmp")
	entries, _ := os.ReadDir(dir) // best effort: the next s3d start tries again
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > maxAge {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func (b blobStore) open(ctx context.Context, hash string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return os.Open(b.path(hash))
}

// syncDir makes a rename in dir survive a crash; Windows cannot sync a folder.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// ctxReader ends the copy when the request is canceled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
