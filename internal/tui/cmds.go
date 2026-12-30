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

// listedMsg is the rows of one list: the buckets, a folder with its folders first, or all versions of a folder.
type listedMsg struct {
	bucket, prefix string
	versions       bool
	entries        []entry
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
	bucket, key, version string
	name                 string   // bucket/key, printable
	note                 string   // the size, or why there is no text
	lines                []string // printable text lines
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

// call makes a tea.Cmd that runs fn; an error of fn becomes an errMsg.
func call(fn func() (tea.Msg, error)) tea.Cmd {
	return func() tea.Msg {
		msg, err := fn()
		if err != nil {
			return errMsg{err}
		}
		return msg
	}
}

func bucketsCmd(ctx context.Context, c *client.Client) tea.Cmd {
	return call(func() (tea.Msg, error) {
		bs, err := c.ListBuckets(ctx)
		es := make([]entry, len(bs))
		for i, bk := range bs {
			es[i] = entry{name: bk.Name, key: bk.Name, dir: true, time: bk.Created}
		}
		return listedMsg{entries: es}, err
	})
}

func createBucketCmd(ctx context.Context, c *client.Client, bucket string) tea.Cmd {
	return call(func() (tea.Msg, error) { return createdMsg{bucket}, c.CreateBucket(ctx, bucket) })
}

func headCmd(ctx context.Context, c *client.Client, bucket string, e entry) tea.Cmd {
	return call(func() (tea.Msg, error) {
		o, err := c.HeadObject(ctx, bucket, e.key, e.version)
		return headMsg{bucket, e.key, e.version, o}, err
	})
}

// viewCmd reads the start of an object version with a range GET, for the viewer.
func viewCmd(ctx context.Context, c *client.Client, bucket string, e entry) tea.Cmd {
	key, size := e.key, e.size
	return call(func() (tea.Msg, error) {
		msg := viewMsg{bucket: bucket, key: key, version: e.version, name: client.Printable(bucket + "/" + key)}
		if e.version != "" {
			msg.name += " · version " + client.Printable(e.version)
		}
		if size == 0 {
			msg.note = "The object is empty."
			return msg, nil
		}
		body, err := c.GetObject(ctx, bucket, key, client.GetOptions{VersionID: e.version, Range: fmt.Sprintf("bytes=0-%d", viewLimit-1)})
		if err != nil {
			return nil, err
		}
		defer body.Close()
		data, err := io.ReadAll(io.LimitReader(body, viewLimit))
		if err != nil {
			return nil, err
		}
		var ok bool
		msg.lines, ok = textLines(data, size > viewLimit)
		switch {
		case !ok:
			msg.note = fmt.Sprintf("This object is not text (%s). Press d to download it.", humanSize(size))
		case size > viewLimit:
			msg.note = fmt.Sprintf("The first %s of %s", humanSize(viewLimit), humanSize(size))
		default:
			msg.note = humanSize(size)
		}
		return msg, nil
	})
}

// listCmd lists one folder: the keys and the common prefixes under prefix, with delimiter "/".
func listCmd(ctx context.Context, c *client.Client, bucket, prefix string) tea.Cmd {
	return call(func() (tea.Msg, error) {
		// shortcut: it reads all pages of a folder at once; read more on scroll when folders pass ~10,000 keys.
		var dirs, files []entry
		in := client.ListInput{Prefix: prefix, Delimiter: "/"}
		for {
			page, err := c.ListObjects(ctx, bucket, in)
			if err != nil {
				return nil, err
			}
			for _, p := range page.Prefixes {
				dirs = append(dirs, entry{name: strings.TrimPrefix(p, prefix), key: p, dir: true})
			}
			for _, o := range page.Objects {
				files = append(files, entry{name: rowName(o.Key, prefix), key: o.Key, size: o.Size, etag: o.ETag, time: o.LastModified})
			}
			if page.NextToken == "" {
				return listedMsg{bucket: bucket, prefix: prefix, entries: append(dirs, files...)}, nil
			}
			in.Token = page.NextToken
		}
	})
}

// rowName is key without the prefix of its folder; a key that is the prefix itself keeps its full name.
func rowName(key, prefix string) string { return cmp.Or(strings.TrimPrefix(key, prefix), key) }

// versionsCmd lists all versions and delete markers of one folder.
func versionsCmd(ctx context.Context, c *client.Client, bucket, prefix string) tea.Cmd {
	return call(func() (tea.Msg, error) {
		// shortcut: it reads all pages of a folder at once, as listCmd does.
		var dirs, versions []entry
		in := client.VersionsInput{Prefix: prefix, Delimiter: "/"}
		for {
			page, err := c.ListObjectVersions(ctx, bucket, in)
			if err != nil {
				return nil, err
			}
			for _, p := range page.Prefixes {
				dirs = append(dirs, entry{name: strings.TrimPrefix(p, prefix), key: p, dir: true})
			}
			for _, v := range page.Versions {
				versions = append(versions, entry{name: rowName(v.Key, prefix), key: v.Key, size: v.Size, etag: v.ETag,
					time: v.LastModified, version: v.VersionID, marker: v.DeleteMarker, latest: v.Latest})
			}
			if !page.Truncated {
				return listedMsg{bucket: bucket, prefix: prefix, versions: true, entries: append(dirs, versions...)}, nil
			}
			in.KeyMarker, in.VersionIDMarker = page.NextKeyMarker, page.NextVersionIDMarker
		}
	})
}

func versioningCmd(ctx context.Context, c *client.Client, bucket string) tea.Cmd {
	return call(func() (tea.Msg, error) {
		status, err := c.GetBucketVersioning(ctx, bucket)
		return versioningMsg{bucket: bucket, status: status}, err
	})
}

func setVersioningCmd(ctx context.Context, c *client.Client, bucket, status string) tea.Cmd {
	return call(func() (tea.Msg, error) {
		return versioningMsg{bucket, status, true}, c.PutBucketVersioning(ctx, bucket, status)
	})
}

// putCmd uploads s.file with s.opts, and reports on s.progress.
func putCmd(ctx context.Context, c *client.Client, s submitMsg) tea.Cmd {
	bucket, key, file := s.bucket, s.key, s.file
	return call(func() (tea.Msg, error) {
		defer close(s.progress)
		f, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if fi.IsDir() {
			return nil, fmt.Errorf("%s is a folder: upload one file at a time", client.Printable(file))
		}
		opts := s.opts
		opts.Type = cmp.Or(opts.Type, mime.TypeByExtension(filepath.Ext(file)))
		if opts.IfNoneMatch && fi.Size() > client.PartSize {
			// s3d checks the condition at Complete, after all parts: ask before the parts go out.
			if o, err := c.HeadObject(ctx, bucket, key, ""); err == nil {
				return nil, existsErr{bucket + "/" + key, o.ETag}
			}
		}
		body := &progressReader{r: f, p: progress{target: bucket + "/" + key, total: fi.Size()}, ch: s.progress}
		res, err := c.Upload(ctx, bucket, key, body, fi.Size(), opts)
		text := fmt.Sprintf("uploaded %s (%s)", client.Printable(bucket+"/"+key), humanSize(fi.Size())) + versionNote(res.VersionID)
		return doneMsg{text, true, key}, exists(ctx, c, bucket, key, err)
	})
}

// copyCmd copies s.srcBucket/s.srcKey to s.bucket/s.key; s3d moves no bytes.
func copyCmd(ctx context.Context, c *client.Client, s submitMsg) tea.Cmd {
	return call(func() (tea.Msg, error) {
		s.opts.SourceVersion = s.srcVersion
		res, err := c.CopyObject(ctx, s.srcBucket, s.srcKey, s.bucket, s.key, s.replace, s.opts)
		text := "copied to " + client.Printable(s.bucket+"/"+s.key) + versionNote(res.VersionID)
		return doneMsg{text, true, s.key}, exists(ctx, c, s.bucket, s.key, err)
	})
}

// exists turns a 412 into existsErr, and returns any other err; the HEAD reads the ETag that the replace sends as If-Match.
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
	return call(func() (tea.Msg, error) {
		name := path.Base(e.key)
		if !filepath.IsLocal(name) || strings.ContainsAny(name, `/\`) {
			return nil, fmt.Errorf("%s is not a safe file name here", client.Printable(name))
		}
		dst := filepath.Join(dir, name)
		n, err := c.Download(ctx, bucket, e.key, dst, false, client.GetOptions{VersionID: e.version})
		return doneMsg{text: fmt.Sprintf("downloaded %s to %s (%s)", client.Printable(name), client.Printable(dst), humanSize(n))}, err
	})
}

// deleteCmd deletes an object or one of its versions, or a bucket when bucket is "" (the bucket list).
func deleteCmd(ctx context.Context, c *client.Client, bucket string, e entry) tea.Cmd {
	return call(func() (tea.Msg, error) {
		name := client.Printable(e.name)
		if bucket == "" {
			return doneMsg{text: "deleted " + name, reload: true}, c.DeleteBucket(ctx, e.key)
		}
		d, err := c.DeleteObject(ctx, bucket, e.key, e.version)
		switch {
		case e.version != "" && d.DeleteMarker:
			return doneMsg{text: "deleted delete marker " + client.Printable(e.version) + " of " + name, reload: true, focus: e.key}, err
		case e.version != "":
			return doneMsg{text: "deleted version " + client.Printable(e.version) + " of " + name, reload: true, focus: e.key}, err
		case d.DeleteMarker:
			return doneMsg{text: "added delete marker " + client.Printable(d.VersionID) + " to " + name + ": press v to see its versions", reload: true}, err
		}
		return doneMsg{text: "deleted " + name, reload: true}, err
	})
}
