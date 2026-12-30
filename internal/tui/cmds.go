package tui

import (
	"cmp"
	"context"
	"errors"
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

// listedVersionsMsg is all versions and delete markers of one folder.
type listedVersionsMsg struct {
	bucket, prefix string
	page           client.VersionsPage
}

// versioningMsg is the versioning state of a bucket; changed means the user just set it.
type versioningMsg struct {
	bucket, status string
	changed        bool
}

// doneMsg reports an action that worked; reload asks the browser to list again and select focus.
type doneMsg struct {
	text   string
	reload bool
	focus  string
}

type createdMsg struct{ bucket string }

type errMsg struct{ err error }

// existsErr is a 412 with the ETag of the object at target now, so the replace can send If-Match.
type existsErr struct{ target, etag string }

func (e existsErr) Error() string {
	return client.Printable(e.target) + " exists. Press enter again to replace it."
}

type retryMsg struct{} // time to ask the gateway again

type headMsg struct {
	bucket, key, version string
	obj                  client.Object
}

type viewMsg struct {
	name  string   // bucket/key, printable
	note  string   // the size, or why there is no text
	lines []string // printable text lines
}

// submitMsg is a filled dialog: a file or the object srcBucket/srcKey to write to bucket/key, or a bucket to create.
type submitMsg struct {
	kind              dialogKind
	file, bucket, key string
	srcBucket, srcKey string
	srcVersion        string            // copy this version of the source; "" is the latest
	replace           bool              // the copy takes opts.Type and opts.Meta, not those of the source
	opts              client.PutOptions // the conditions of the write, and the type and metadata
	progress          chan progress     // an upload reports on it; putCmd closes it
}

// progress is how far an upload is: the bytes of the file read so far, and its size.
type progress struct {
	target      string // bucket/key
	sent, total int64
}

func (p progress) percent() int64 { return min(p.sent, p.total) * 100 / max(p.total, 1) }

// progressMsg is one report of an upload; ch gives the next one.
type progressMsg struct {
	progress
	ch <-chan progress
}

// waitProgress waits for the next report of an upload; it ends when putCmd closes ch.
func waitProgress(ch <-chan progress) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		p, ok := <-ch
		if !ok {
			return nil
		}
		return progressMsg{p, ch}
	}
}

// progressReader reports each read on ch; ch holds only the latest report, so a slow screen skips some.
type progressReader struct {
	r  io.Reader
	p  progress
	ch chan progress
}

func (pr *progressReader) Read(b []byte) (int, error) {
	n, err := pr.r.Read(b)
	pr.p.sent += int64(n)
	select {
	case <-pr.ch: // drop the report that the screen did not take
	default:
	}
	pr.ch <- pr.p // the reader is the only sender, so the buffer has room
	return n, err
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

func headCmd(ctx context.Context, c *client.Client, bucket string, e entry) tea.Cmd {
	return func() tea.Msg {
		o, err := c.HeadObject(ctx, bucket, e.key, e.version)
		if err != nil {
			return errMsg{err}
		}
		return headMsg{bucket, e.key, e.version, o}
	}
}

// viewCmd reads the start of an object version with a range GET, for the viewer.
func viewCmd(ctx context.Context, c *client.Client, bucket string, e entry) tea.Cmd {
	key, size := e.key, e.size
	return func() tea.Msg {
		name := client.Printable(bucket + "/" + key)
		if e.version != "" {
			name += " · version " + client.Printable(e.version)
		}
		if size == 0 {
			return viewMsg{name: name, note: "The object is empty."}
		}
		body, err := c.GetObject(ctx, bucket, key, client.GetOptions{VersionID: e.version, Range: fmt.Sprintf("bytes=0-%d", viewLimit-1)})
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
func listCmd(ctx context.Context, c *client.Client, bucket, prefix string) tea.Cmd {
	return func() tea.Msg {
		// shortcut: it reads all pages of a folder at once; read more on scroll when folders pass ~10,000 keys.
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

// versionsCmd lists all versions and delete markers of one folder.
func versionsCmd(ctx context.Context, c *client.Client, bucket, prefix string) tea.Cmd {
	return func() tea.Msg {
		// shortcut: it reads all pages of a folder at once, as listCmd does.
		var all client.VersionsPage
		in := client.VersionsInput{Prefix: prefix, Delimiter: "/"}
		for {
			page, err := c.ListObjectVersions(ctx, bucket, in)
			if err != nil {
				return errMsg{err}
			}
			all.Versions = append(all.Versions, page.Versions...)
			all.Prefixes = append(all.Prefixes, page.Prefixes...)
			if !page.Truncated {
				return listedVersionsMsg{bucket, prefix, all}
			}
			in.KeyMarker, in.VersionIDMarker = page.NextKeyMarker, page.NextVersionIDMarker
		}
	}
}

func versioningCmd(ctx context.Context, c *client.Client, bucket string) tea.Cmd {
	return func() tea.Msg {
		status, err := c.GetBucketVersioning(ctx, bucket)
		if err != nil {
			return errMsg{err}
		}
		return versioningMsg{bucket: bucket, status: status}
	}
}

func setVersioningCmd(ctx context.Context, c *client.Client, bucket, status string) tea.Cmd {
	return func() tea.Msg {
		if err := c.PutBucketVersioning(ctx, bucket, status); err != nil {
			return errMsg{err}
		}
		return versioningMsg{bucket, status, true}
	}
}

// putCmd uploads s.file with s.opts, and reports on s.progress.
func putCmd(ctx context.Context, c *client.Client, s submitMsg) tea.Cmd {
	bucket, key, file := s.bucket, s.key, s.file
	return func() tea.Msg {
		defer close(s.progress)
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
		opts := s.opts
		opts.Type = cmp.Or(opts.Type, mime.TypeByExtension(filepath.Ext(file)))
		if opts.IfNoneMatch && fi.Size() > client.PartSize {
			// s3d checks the condition at Complete, after all parts: ask before the parts go out.
			if o, err := c.HeadObject(ctx, bucket, key, ""); err == nil {
				return errMsg{existsErr{bucket + "/" + key, o.ETag}}
			}
		}
		body := &progressReader{r: f, p: progress{target: bucket + "/" + key, total: fi.Size()}, ch: s.progress}
		res, err := c.Upload(ctx, bucket, key, body, fi.Size(), opts)
		if err != nil {
			return errMsg{exists(ctx, c, bucket, key, err)}
		}
		return doneMsg{fmt.Sprintf("uploaded %s (%s)", client.Printable(bucket+"/"+key), humanSize(fi.Size())) + versionNote(res.VersionID), true, key}
	}
}

// copyCmd copies s.srcBucket/s.srcKey to s.bucket/s.key; s3d moves no bytes.
func copyCmd(ctx context.Context, c *client.Client, s submitMsg) tea.Cmd {
	return func() tea.Msg {
		s.opts.SourceVersion = s.srcVersion
		res, err := c.CopyObject(ctx, s.srcBucket, s.srcKey, s.bucket, s.key, s.replace, s.opts)
		if err != nil {
			return errMsg{exists(ctx, c, s.bucket, s.key, err)}
		}
		return doneMsg{"copied to " + client.Printable(s.bucket+"/"+s.key) + versionNote(res.VersionID), true, s.key}
	}
}

// exists turns a 412 into existsErr; the HEAD reads the ETag that the replace sends as If-Match.
func exists(ctx context.Context, c *client.Client, bucket, key string, err error) error {
	if e, ok := errors.AsType[*client.Error](err); !ok || e.Code != "PreconditionFailed" {
		return err
	}
	if o, herr := c.HeadObject(ctx, bucket, key, ""); herr == nil {
		return existsErr{bucket + "/" + key, o.ETag}
	}
	return err
}

// downloadCmd saves the object version in dir as the last part of its key; it refuses ".." or "a\b", and never overwrites.
func downloadCmd(ctx context.Context, c *client.Client, bucket string, e entry, dir string) tea.Cmd {
	key := e.key
	return func() tea.Msg {
		name := path.Base(key)
		if !filepath.IsLocal(name) || strings.ContainsAny(name, `/\`) {
			return errMsg{fmt.Errorf("%s is not a safe file name here", client.Printable(name))}
		}
		dst := filepath.Join(dir, name)
		body, err := c.GetObject(ctx, bucket, key, client.GetOptions{VersionID: e.version})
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

// deleteCmd deletes an object or one of its versions, or a bucket when bucket is "" (the bucket list).
func deleteCmd(ctx context.Context, c *client.Client, bucket string, e entry) tea.Cmd {
	return func() tea.Msg {
		name := client.Printable(e.name)
		if bucket == "" {
			if err := c.DeleteBucket(ctx, e.key); err != nil {
				return errMsg{err}
			}
			return doneMsg{text: "deleted " + name, reload: true}
		}
		d, err := c.DeleteObject(ctx, bucket, e.key, e.version)
		switch {
		case err != nil:
			return errMsg{err}
		case e.version != "" && d.DeleteMarker:
			return doneMsg{text: "deleted delete marker " + client.Printable(e.version) + " of " + name, reload: true, focus: e.key}
		case e.version != "":
			return doneMsg{text: "deleted version " + client.Printable(e.version) + " of " + name, reload: true, focus: e.key}
		case d.DeleteMarker:
			return doneMsg{text: "added delete marker " + client.Printable(d.VersionID) + " to " + name + ": press v to see its versions", reload: true}
		}
		return doneMsg{text: "deleted " + name, reload: true}
	}
}
