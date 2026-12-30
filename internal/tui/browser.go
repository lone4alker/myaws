package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"myaws/internal/client"
)

// entry is one row: a bucket, a folder (a common prefix), or an object.
type entry struct {
	name string // the text shown, relative to the folder
	key  string // the bucket name, the folder prefix, or the object key
	dir  bool   // enter opens it as a list
	size int64
	etag string
	time time.Time

	version string // in the versions view: the version ID; else ""
	marker  bool   // a delete marker: it has no data, and it hides the older versions of its key
	latest  bool   // the latest version of its key
}

// confirmation is a question in the footer that waits for y or n: a delete of e, or a new versioning state.
type confirmation struct {
	e          entry
	versioning string // Enabled or Suspended; "" asks about the delete
}

// versioningText is a versioning state in words.
func versioningText(status string) string {
	switch status {
	case client.VersioningEnabled:
		return "on"
	case client.VersioningSuspended:
		return "suspended"
	}
	return "off"
}

type statusKind int

const (
	info statusKind = iota
	ok
	bad
)

// browser is the s3 pane: the buckets or one folder of a bucket, with the Details pane and the status line.
type browser struct {
	ctx        context.Context
	c          *client.Client
	keys       keyMap
	dir        string // downloads, and relative upload paths, start here: the folder the TUI started in
	bucket     string // "" shows the bucket list
	prefix     string // the folder in the bucket: "" or a prefix that ends in "/"
	focus      string // the key to select after the next list, so back returns to the folder you left
	entries    []entry
	cur        cursor
	rows       int  // list rows on screen
	loading    bool // a list is on its way
	listed     bool // entries came from a list that worked
	offline    bool // the last request did not reach the gateway
	retrying   bool // a retryMsg is on its way
	retryAfter time.Duration
	head       headMsg // the type and metadata of the object that enter loaded
	status     string
	kind       statusKind
	confirm    *confirmation
	versions   bool               // the list shows all versions and delete markers, not only the latest objects
	versioning string             // the versioning state of the open bucket
	cancel     context.CancelFunc // stops the running upload; the client then aborts it, so s3d frees its parts
}

func newBrowser(ctx context.Context, c *client.Client, dir string, keys keyMap) browser {
	return browser{ctx: ctx, c: c, dir: dir, keys: keys, loading: true, retryAfter: 3 * time.Second}
}

func (b browser) Init() tea.Cmd { return b.load() }

func (b browser) load() tea.Cmd {
	switch {
	case b.bucket == "":
		return bucketsCmd(b.ctx, b.c)
	case b.versions:
		return versionsCmd(b.ctx, b.c, b.bucket, b.prefix)
	}
	return listCmd(b.ctx, b.c, b.bucket, b.prefix)
}

func (b browser) resize(rows int) browser {
	b.rows = max(rows-1, 1) // one row shows the column names
	b.cur = b.cur.fit(len(b.entries), rows)
	return b
}

func (b browser) Update(msg tea.Msg) (browser, tea.Cmd) {
	switch msg.(type) {
	case bucketsMsg, listedMsg, listedVersionsMsg, versioningMsg, headMsg, viewMsg, doneMsg, createdMsg:
		if b.offline {
			b.setStatus(ok, "✓ the gateway answers again")
		}
		b.offline = false
	}
	switch msg := msg.(type) {
	case bucketsMsg:
		if b.bucket != "" {
			break // the user opened a bucket before the reply came
		}
		es := make([]entry, len(msg.buckets))
		for i, bk := range msg.buckets {
			es[i] = entry{name: bk.Name, key: bk.Name, dir: true, time: bk.Created}
		}
		b.setEntries(es)
	case listedMsg:
		if msg.bucket != b.bucket || msg.prefix != b.prefix || b.versions {
			break // a reply for a folder or a view that the user has left
		}
		var es []entry
		for _, p := range msg.page.Prefixes {
			es = append(es, entry{name: strings.TrimPrefix(p, b.prefix), key: p, dir: true})
		}
		for _, o := range msg.page.Objects {
			es = append(es, entry{name: strings.TrimPrefix(o.Key, b.prefix), key: o.Key, size: o.Size, etag: o.ETag, time: o.LastModified})
		}
		b.setEntries(es)
	case listedVersionsMsg:
		if msg.bucket != b.bucket || msg.prefix != b.prefix || !b.versions {
			break
		}
		var es []entry
		for _, p := range msg.page.Prefixes {
			es = append(es, entry{name: strings.TrimPrefix(p, b.prefix), key: p, dir: true})
		}
		for _, v := range msg.page.Versions {
			es = append(es, entry{name: strings.TrimPrefix(v.Key, b.prefix), key: v.Key, size: v.Size, etag: v.ETag,
				time: v.LastModified, version: v.VersionID, marker: v.DeleteMarker, latest: v.Latest})
		}
		b.setEntries(es)
	case versioningMsg:
		if msg.bucket != b.bucket {
			break
		}
		b.versioning = msg.status
		if msg.changed {
			b.setStatus(ok, "✓ versioning of "+client.Printable(msg.bucket)+" is "+versioningText(msg.status))
		}
	case headMsg:
		b.head = msg
	case viewMsg:
		b.setStatus(info, "")
	case doneMsg:
		b.setStatus(ok, "✓ "+msg.text)
		if msg.reload {
			b.focus, b.loading = msg.focus, true
			return b, b.load()
		}
	case createdMsg:
		var cmd tea.Cmd
		b, cmd = b.open("", "", msg.bucket)
		b.setStatus(ok, "✓ created bucket "+client.Printable(msg.bucket))
		return b, cmd
	case submitMsg:
		if msg.kind == bucketDialog {
			b.setStatus(info, "creating bucket "+client.Printable(msg.bucket)+"…")
			return b, createBucketCmd(b.ctx, b.c, msg.bucket)
		}
		if msg.kind == copyDialog {
			b.setStatus(info, "copying to "+client.Printable(msg.bucket+"/"+msg.key)+"…")
			return b, copyCmd(b.ctx, b.c, msg)
		}
		b.setStatus(info, "uploading "+client.Printable(msg.bucket+"/"+msg.key)+"…")
		ctx, cancel := context.WithCancel(b.ctx)
		b.cancel = cancel
		put := putCmd(ctx, b.c, msg)
		return b, func() tea.Msg { defer cancel(); return put() }
	case errMsg:
		b.loading = false
		if !errors.Is(msg.err, client.ErrUnreachable) {
			b.setStatus(bad, "✗ "+brief(msg.err))
			break
		}
		b.offline = true
		b.setStatus(info, "") // the footer says it once, on the left
		if !b.retrying {
			b.retrying = true
			return b, tea.Tick(b.retryAfter, func(time.Time) tea.Msg { return retryMsg{} })
		}
	case retryMsg:
		b.retrying, b.loading = false, true
		return b, b.load()
	case tea.KeyMsg:
		return b.key(msg)
	}
	return b, nil
}

func (b browser) key(msg tea.KeyMsg) (browser, tea.Cmd) {
	if b.confirm != nil {
		c := *b.confirm
		b.confirm = nil
		yes := key.Matches(msg, b.keys.Yes)
		switch {
		case yes && c.versioning != "":
			b.setStatus(info, "setting the versioning of "+client.Printable(b.bucket)+"…")
			return b, setVersioningCmd(b.ctx, b.c, b.bucket, c.versioning)
		case yes:
			b.setStatus(info, "deleting "+client.Printable(c.e.name)+"…")
			return b, deleteCmd(b.ctx, b.c, b.bucket, c.e)
		case c.versioning != "":
			b.setStatus(info, "versioning of "+client.Printable(b.bucket)+" stays "+versioningText(b.versioning))
		default:
			b.setStatus(info, "kept "+client.Printable(c.e.name))
		}
		return b, nil
	}
	if c, moved := b.cur.move(b.keys, msg, len(b.entries), b.rows); moved {
		b.cur = c
		return b, nil
	}
	e, selected := b.selected()
	switch {
	case key.Matches(msg, b.keys.Refresh):
		b.loading = true
		b.setStatus(info, "")
		if b.bucket != "" {
			return b, tea.Batch(b.load(), versioningCmd(b.ctx, b.c, b.bucket)) // the CLI can change it too
		}
		return b, b.load()
	case key.Matches(msg, b.keys.Open):
		switch {
		case !selected:
		case e.marker:
			b.setStatus(info, "a delete marker has no data to open")
		case !e.dir:
			b.setStatus(info, "opening "+client.Printable(e.name)+"…")
			return b, tea.Batch(headCmd(b.ctx, b.c, b.bucket, e), viewCmd(b.ctx, b.c, b.bucket, e))
		case b.bucket == "":
			return b.open(e.key, "", "")
		default:
			return b.open(b.bucket, e.key, "")
		}
	case key.Matches(msg, b.keys.Back):
		if b.prefix != "" {
			parent := b.prefix[:strings.LastIndex(strings.TrimSuffix(b.prefix, "/"), "/")+1]
			return b.open(b.bucket, parent, b.prefix)
		}
		if b.bucket != "" {
			return b.open("", "", b.bucket)
		}
	case key.Matches(msg, b.keys.Download):
		switch {
		case selected && e.marker:
			b.setStatus(info, "a delete marker has no data to download")
		case selected && !e.dir:
			b.setStatus(info, "downloading "+client.Printable(e.name)+"…")
			return b, downloadCmd(b.ctx, b.c, b.bucket, e, b.dir)
		}
	case key.Matches(msg, b.keys.Versions):
		if b.bucket == "" {
			b.setStatus(info, "open a bucket to see the versions of its objects")
			break
		}
		b.versions = !b.versions
		return b.open(b.bucket, b.prefix, e.key)
	case key.Matches(msg, b.keys.Versioning):
		if b.bucket == "" {
			b.setStatus(info, "open a bucket to turn its versioning on or off")
			break
		}
		b.confirm = &confirmation{versioning: client.VersioningEnabled}
		ask := "Turn on versioning of %s? Later you can only suspend it."
		if b.versioning == client.VersioningEnabled {
			b.confirm.versioning = client.VersioningSuspended
			ask = "Suspend versioning of %s? The old versions stay."
		}
		b.setStatus(bad, fmt.Sprintf(ask, client.Printable(b.bucket)))
	case key.Matches(msg, b.keys.Delete):
		switch {
		case !selected:
		case e.dir && b.bucket != "":
			b.setStatus(bad, "a folder is only a key prefix: delete the objects in it")
		default:
			b.confirm = &confirmation{e: e}
			ask := fmt.Sprintf("Delete object %s?", client.Printable(e.name))
			switch {
			case b.bucket == "":
				ask = fmt.Sprintf("Delete bucket %s?", client.Printable(e.name))
			case e.marker:
				ask = fmt.Sprintf("Delete this delete marker of %s?", client.Printable(e.name))
			case e.version != "":
				ask = fmt.Sprintf("Delete version %s of %s for good?", client.Printable(e.version), client.Printable(e.name))
			}
			b.setStatus(bad, ask)
		}
	}
	return b, nil
}

// open shows a bucket and folder; focus is the key to select when the list comes. A new bucket also loads its versioning.
func (b browser) open(bucket, prefix, focus string) (browser, tea.Cmd) {
	changed := bucket != b.bucket
	b.bucket, b.prefix, b.focus = bucket, prefix, focus
	b.entries, b.cur, b.loading, b.listed = nil, cursor{}, true, false
	b.setStatus(info, "")
	if !changed {
		return b, b.load()
	}
	b.versions, b.versioning = false, ""
	if bucket == "" {
		return b, b.load()
	}
	return b, tea.Batch(b.load(), versioningCmd(b.ctx, b.c, bucket))
}

func (b *browser) setEntries(es []entry) {
	b.entries, b.loading, b.listed = es, false, true
	if i := slices.IndexFunc(es, func(e entry) bool { return e.key == b.focus }); i >= 0 {
		b.cur.i = i
	}
	b.focus = ""
	b.cur = b.cur.fit(len(es), b.rows)
}

func (b *browser) setStatus(k statusKind, s string) { b.kind, b.status = k, s }

func (b browser) selected() (entry, bool) {
	if len(b.entries) == 0 {
		return entry{}, false
	}
	return b.entries[b.cur.i], true
}

func (b browser) title() string {
	if b.bucket == "" {
		return "s3 · buckets"
	}
	t := "s3 · " + client.Printable(b.bucket+"/"+b.prefix)
	if b.versions {
		t += " · all versions"
	}
	return t
}

// where is the footer text: the position of the selected row and its full name.
func (b browser) where() (string, string) {
	e, ok := b.selected()
	if !ok && b.bucket == "" {
		return "0/0", "buckets"
	}
	if !ok {
		return "0/0", client.Printable(b.bucket + "/" + b.prefix)
	}
	name := e.key
	if b.bucket != "" {
		name = b.bucket + "/" + e.key
	}
	return fmt.Sprintf("%d/%d", b.cur.i+1, len(b.entries)), client.Printable(name)
}

// lines is the list pane, w cells wide.
func (b browser) lines(w int, active bool) []string {
	switch {
	case len(b.entries) > 0:
	case b.offline || !b.loading && !b.listed:
		return note("Not listed. Press r to try again.", w)
	case b.loading:
		return note("Loading…", w)
	case b.bucket == "":
		return note("No buckets yet. Press n to make one.", w)
	default:
		return note("No objects here. Press u to upload a file.", w)
	}
	// cols gives the columns after the name: Created for a bucket; Size and Modified for an object, and Version.
	cols := func(vs ...any) string {
		switch {
		case w < 34:
			return "" // too narrow: names only
		case b.bucket == "":
			return fmt.Sprintf("%8s", vs...)
		case b.versions && w >= 50:
			return fmt.Sprintf("  %-8s  %10s  %8s", vs...) // the leading gap: a left-aligned ID must not touch a long name
		case b.versions:
			return fmt.Sprintf("  %-8s  %10s", vs[:2]...) // no room for Modified: the ID tells the versions apart
		}
		return fmt.Sprintf("%10s  %8s", vs...)
	}
	out := []string{header("Name", cols("Size", "Modified"), w)}
	switch {
	case b.bucket == "":
		out[0] = header("Name", cols("Created"), w)
	case b.versions:
		out[0] = header("Name", cols("Version", "Size", "Modified"), w)
	}
	now := time.Now()
	for i := b.cur.top; i < min(b.cur.top+b.rows, len(b.entries)); i++ {
		e := b.entries[i]
		var meta string
		name := client.Printable(e.name)
		switch {
		case b.bucket == "":
			meta = cols(ago(e.time, now))
		case e.dir && b.versions:
			meta = cols("", "—", "—")
		case e.dir:
			meta = cols("—", "—")
		case b.versions:
			size := humanSize(e.size)
			if e.marker {
				size = "deleted"
			}
			if !e.latest {
				name = "  " + name // an older version sits under the latest one
			}
			meta = cols(client.Printable(e.version), size, ago(e.time, now))
		default:
			meta = cols(humanSize(e.size), ago(e.time, now))
		}
		out = append(out, row(name, meta, w, i == b.cur.i, active))
	}
	return out
}

// details is the title and the lines of the details pane for the selected row.
func (b browser) details(w int) (string, []string) {
	e, selected := b.selected()
	if !selected {
		return "Details", nil
	}
	when := func(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05") }
	p := client.Printable
	switch {
	case b.bucket == "":
		return "Bucket", append([]string{field("Name", p(e.key)), field("Created", when(e.time)), ""},
			note("Press enter to open it. Press x to delete it when it is empty.", w)...)
	case e.dir:
		return "Folder", append(longField("Prefix", p(e.key), w), append([]string{""},
			note(`S3 stores no folders. A folder is the part of a key before a "/", and it groups the keys under it.`, w)...)...)
	}
	lines := append(longField("Key", p(e.key), w), field("Bucket", p(b.bucket)))
	title := "Object"
	if e.version != "" {
		title = "Version"
		lines = append(lines, field("Version", p(e.version)), field("Latest", map[bool]string{true: "yes", false: "no"}[e.latest]))
	}
	if e.marker {
		text := "This marker is not the latest version, so it hides nothing. Press x to delete it."
		if e.latest {
			text = "The latest version is this marker, so the key looks deleted. Press x to delete it; then the version under it is the latest again."
		}
		return "Delete marker", append(append(lines, field("Created", when(e.time)), ""), note(text, w)...)
	}
	lines = append(lines,
		field("Size", fmt.Sprintf("%s (%d bytes)", humanSize(e.size), e.size)),
		field("Modified", when(e.time)),
	)
	lines = append(append(lines, longField("ETag", p(e.etag), w)...), "")
	o := b.head.obj
	if b.head.bucket != b.bucket || b.head.key != e.key || b.head.version != e.version {
		if e.version != "" && !e.latest {
			return title, append(lines, note("Press enter to open this version. Press c, then enter, to make it the latest again.", w)...)
		}
		return title, append(lines, note("Press enter to open it and load its type and metadata.", w)...)
	}
	if e.version == "" && o.VersionID != "" {
		lines = append(lines, field("Version", p(o.VersionID))) // without v, only the HEAD names the latest version
	}
	lines = append(lines, field("Type", p(cmp.Or(o.Type, "—"))), "", boldStyle.Render("Metadata"))
	if len(o.Meta) == 0 {
		lines = append(lines, mutedStyle.Render("none"))
	}
	for _, k := range slices.Sorted(maps.Keys(o.Meta)) {
		lines = append(lines, field(p(k), p(o.Meta[k])))
	}
	return title, lines
}
