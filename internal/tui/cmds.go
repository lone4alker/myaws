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

// doneMsg reports an action that worked; reload asks the browser to list again and select focus.
type doneMsg struct {
	text   string
	reload bool
	focus  string
}

type createdMsg struct{ bucket string }

type errMsg struct{ err error }

type retryMsg struct{} // time to ask the gateway again

type headMsg struct {
	bucket, key string
	obj         client.Object
}

type viewMsg struct {
	name  string   // bucket/key, printable
	note  string   // the size, or why there is no text
	lines []string // printable text lines
}

// submitMsg is a filled dialog: a file to upload to bucket/key, or a bucket to create.
type submitMsg struct {
	kind              dialogKind
	file, bucket, key string
}

// replyMsg wraps the reply to the request of the dialog, so no other reply closes it.
type replyMsg struct{ msg tea.Msg }

type closeDialogMsg struct{}

type openPickerMsg struct{}

type pickedMsg struct{ path string } // "" when the user canceled

func bucketsCmd(ctx context.Context, c *client.Client) tea.Cmd {
	return func() tea.Msg {
		bs, err := c.ListBuckets(ctx)
		if err != nil {
			return errMsg{err}
		}
		return bucketsMsg{bs}
	}
}

func createBucketCmd(ctx context.Context, c *client.Client, bucket string) tea.Cmd {
	return func() tea.Msg {
		if err := c.CreateBucket(ctx, bucket); err != nil {
			return errMsg{err}
		}
		return createdMsg{bucket}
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

// viewCmd reads the start of an object with a range GET, for the viewer.
func viewCmd(ctx context.Context, c *client.Client, bucket, key string, size int64) tea.Cmd {
	return func() tea.Msg {
		name := client.Printable(bucket + "/" + key)
		if size == 0 {
			return viewMsg{name: name, note: "The object is empty."}
		}
		body, err := c.GetObject(ctx, bucket, key, fmt.Sprintf("bytes=0-%d", viewLimit-1))
		if err != nil {
			return errMsg{err}
		}
		defer body.Close()
		data, err := io.ReadAll(io.LimitReader(body, viewLimit))
		if err != nil {
			return errMsg{err}
		}
		lines, ok := textLines(data, size > viewLimit)
		switch {
		case !ok:
			return viewMsg{name: name, note: fmt.Sprintf("This object is not text (%s). Press d to download it.", humanSize(size))}
		case size > viewLimit:
			return viewMsg{name, fmt.Sprintf("The first %s of %s", humanSize(viewLimit), humanSize(size)), lines}
		}
		return viewMsg{name, humanSize(size), lines}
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
		if fi.IsDir() {
			return errMsg{fmt.Errorf("%s is a folder: upload one file at a time", client.Printable(file))}
		}
		opts := client.PutOptions{Type: mime.TypeByExtension(filepath.Ext(file))}
		if _, err := c.PutObject(ctx, bucket, key, f, fi.Size(), opts); err != nil {
			return errMsg{err}
		}
		return doneMsg{fmt.Sprintf("uploaded %s (%s)", client.Printable(bucket+"/"+key), humanSize(fi.Size())), true, key}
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
		return doneMsg{text: fmt.Sprintf("downloaded %s to %s (%s)", client.Printable(name), client.Printable(dst), humanSize(n))}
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
		return doneMsg{text: "deleted " + client.Printable(e.name), reload: true}
	}
}
