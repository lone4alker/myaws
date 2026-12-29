package tui

import (
	"context"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"myaws/internal/client"
)

// Every client call of the TUI is here, in a tea.Cmd, so Update never waits on the network.

type bucketsMsg struct{ buckets []client.Bucket }

type listedMsg struct {
	bucket, prefix string
	page           client.ListPage
}

// doneMsg reports an action that worked; reload asks the browser to list again.
type doneMsg struct {
	text   string
	reload bool
}

type errMsg struct{ err error }

type openUploadMsg struct{}

type pickedMsg struct{ path string } // "" when the user canceled

type headMsg struct {
	bucket, key string
	obj         client.Object
}

func bucketsCmd(ctx context.Context, c *client.Client) tea.Cmd {
	return func() tea.Msg {
		bs, err := c.ListBuckets(ctx)
		if err != nil {
			return errMsg{err}
		}
		return bucketsMsg{bs}
	}
}

func headCmd(ctx context.Context, c *client.Client, bucket, key string) tea.Cmd {
	return func() tea.Msg {
		o, err := c.HeadObject(ctx, bucket, key)
		if err != nil {
			return errMsg{err}
		}
		return headMsg{bucket, key, o}
	}
}

// listCmd lists one folder: the keys and the common prefixes under prefix, with delimiter "/".
// shortcut: it reads all pages of a folder at once; read more on scroll when folders pass ~10,000 keys.
func listCmd(ctx context.Context, c *client.Client, bucket, prefix string) tea.Cmd {
	return func() tea.Msg {
		var all client.ListPage
		in := client.ListInput{Prefix: prefix, Delimiter: "/"}
		for {
			page, err := c.ListObjects(ctx, bucket, in)
			if err != nil {
				return errMsg{err}
			}
			all.Objects = append(all.Objects, page.Objects...)
			all.Prefixes = append(all.Prefixes, page.Prefixes...)
			if page.NextToken == "" {
				return listedMsg{bucket, prefix, all}
			}
			in.Token = page.NextToken
		}
	}
}

func putCmd(ctx context.Context, c *client.Client, bucket, key, file string) tea.Cmd {
	return func() tea.Msg {
		f, err := os.Open(file)
		if err != nil {
			return errMsg{err}
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return errMsg{err}
		}
		opts := client.PutOptions{Type: mime.TypeByExtension(filepath.Ext(file))}
		if _, err := c.PutObject(ctx, bucket, key, f, fi.Size(), opts); err != nil {
			return errMsg{err}
		}
		return doneMsg{fmt.Sprintf("uploaded %s (%s)", client.Printable(key), humanSize(fi.Size())), true}
	}
}

// downloadCmd saves the object in dir under the last part of its key. A key is not a path,
// so a name such as ".." or "a\b" is refused, and an existing file is never overwritten.
func downloadCmd(ctx context.Context, c *client.Client, bucket, key, dir string) tea.Cmd {
	return func() tea.Msg {
		name := path.Base(key)
		if !filepath.IsLocal(name) || strings.ContainsAny(name, `/\`) {
			return errMsg{fmt.Errorf("%s is not a safe file name here", client.Printable(name))}
		}
		dst := filepath.Join(dir, name)
		body, err := c.GetObject(ctx, bucket, key, "")
		if err != nil {
			return errMsg{err}
		}
		defer body.Close()
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return errMsg{err}
		}
		n, err := io.Copy(f, body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(dst) // a part of the object must not look like all of it
			return errMsg{err}
		}
		return doneMsg{fmt.Sprintf("downloaded %s to %s (%s)", client.Printable(name), client.Printable(dst), humanSize(n)), false}
	}
}

// deleteCmd deletes an object, or a bucket when bucket is "" (the bucket list).
func deleteCmd(ctx context.Context, c *client.Client, bucket string, e entry) tea.Cmd {
	return func() tea.Msg {
		var err error
		if bucket == "" {
			err = c.DeleteBucket(ctx, e.key)
		} else {
			err = c.DeleteObject(ctx, bucket, e.key)
		}
		if err != nil {
			return errMsg{err}
		}
		return doneMsg{"deleted " + client.Printable(e.name), true}
	}
}
