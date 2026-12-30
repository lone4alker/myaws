package client

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Download saves an object as file and returns its size; until it has all the bytes, they are in a temp file.
func (c *Client) Download(ctx context.Context, bucket, key, file string, overwrite bool, opts GetOptions) (int64, error) {
	perm, err := targetPerm(file, overwrite)
	if err != nil {
		return 0, err
	}
	body, err := c.GetObject(ctx, bucket, key, opts)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	tmp := filepath.Join(filepath.Dir(file), ".myaws-"+rand.Text()+".part") // the same folder: a rename cannot cross disks
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)     // os.CreateTemp ignores the umask
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp) // no-op after the rename
	n, err := io.Copy(f, body)
	if err := errors.Join(err, f.Close()); err != nil {
		return 0, err
	}
	if _, err := targetPerm(file, overwrite); err != nil {
		return 0, err // another download made the file in the meantime
	}
	return n, os.Rename(tmp, file)
}

// targetPerm returns the permissions for a download to file, or an error when the rename must not replace it.
func targetPerm(file string, overwrite bool) (fs.FileMode, error) {
	fi, err := os.Stat(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0o666, nil
	case err != nil:
		return 0, err
	case !overwrite:
		return 0, fmt.Errorf("%s exists", file)
	case !fi.Mode().IsRegular() || fi.Mode().Perm()&0o200 == 0:
		return 0, fmt.Errorf("%s is a folder, a device or a read-only file", file)
	}
	return fi.Mode().Perm(), nil
}
