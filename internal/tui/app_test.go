package tui

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"myaws/internal/client"
	"myaws/internal/s3"
)

// flaky is a gateway that can stop: while down, a request fails as if nothing listens.
type flaky struct {
	down bool
	next http.RoundTripper
}

func (f *flaky) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.down {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}
	return f.next.RoundTrip(r)
}

type env struct {
	dir string // the folder the TUI starts in
	gw  *flaky
	c   *client.Client
}

// newEnv starts a real s3 handler with two buckets: archive holds data that is not plain
// text, and photos holds folders and objects.
func newEnv(t *testing.T) *env {
	t.Helper()
	srv := httptest.NewServer(s3.New(t.TempDir(), slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	gw := &flaky{next: srv.Client().Transport}
	c := client.New(srv.URL, &http.Client{Transport: gw})
	for _, b := range []string{"archive", "photos"} {
		if err := c.CreateBucket(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	put := func(bucket, key, body string, opts client.PutOptions) {
		if _, err := c.PutObject(t.Context(), bucket, key, strings.NewReader(body), int64(len(body)), opts); err != nil {
			t.Fatal(err)
		}
	}
	put("archive", "bin.dat", "\x00\x01\x02", client.PutOptions{})
	put("archive", "esc.txt", "\x1b[2Jboom\n", client.PutOptions{})
	for _, k := range []string{"2024/cat.txt", "2024/trip/a.txt", "backup/x.txt", "rtl\u202e.txt"} {
		put("photos", k, k, client.PutOptions{})
	}
	put("photos", "readme.txt", "readme.txt", client.PutOptions{Type: "text/plain", Meta: map[string]string{"team": "docs"}})
	return &env{dir: t.TempDir(), gw: gw, c: c}
}

// start returns the TUI app after its first list.
func (e *env) start(t *testing.T) tea.Model {
	a := newApp(t.Context(), e.c, e.dir)
	a.browser.retryAfter = 0
	m := tea.Model(a)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return settle(t, m, m.Init())
}

func newTestApp(t *testing.T) (tea.Model, *env) {
	e := newEnv(t)
	return e.start(t), e
}

// settle runs cmd like the Bubble Tea loop does: each message goes back into Update,
// until no command is left.
func settle(t *testing.T, m tea.Model, cmd tea.Cmd) tea.Model {
	t.Helper()
	queue := run(cmd)
	for n := 0; len(queue) > 0; n++ {
		if n > 50 {
			t.Fatal("more than 50 messages")
		}
		m, cmd = m.Update(queue[0])
		queue = append(queue[1:], run(cmd)...)
	}
	return m
}

// run returns the messages of cmd. It drops retryMsg, so a test sends it when it wants a retry.
func run(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case nil, tea.QuitMsg, retryMsg:
		return nil
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range msg {
			out = append(out, run(c)...)
		}
		return out
	default:
		return []tea.Msg{msg}
	}
}

// press sends keys; a string that is not a key name is typed as text.
func press(t *testing.T, m tea.Model, keys ...string) tea.Model {
	t.Helper()
	special := map[string]tea.KeyType{"enter": tea.KeyEnter, "backspace": tea.KeyBackspace, "esc": tea.KeyEsc,
		"down": tea.KeyDown, "tab": tea.KeyTab, "ctrl+u": tea.KeyCtrlU, "ctrl+o": tea.KeyCtrlO}
	for _, k := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		if kt, ok := special[k]; ok {
			msg = tea.KeyMsg{Type: kt}
		}
		var cmd tea.Cmd
		m, cmd = m.Update(msg)
		m = settle(t, m, cmd)
	}
	return m
}

func names(m tea.Model) string {
	var out []string
	for _, e := range m.(app).browser.entries {
		out = append(out, e.name)
	}
	return strings.Join(out, " ")
}

func selected(m tea.Model) string {
	e, _ := m.(app).browser.selected()
	return e.key
}

func wantView(t *testing.T, m tea.Model, parts ...string) {
	t.Helper()
	v := m.View()
	for _, p := range parts {
		if !strings.Contains(v, p) {
			t.Fatalf("the view has no %q:\n%s", p, v)
		}
	}
}

func TestServices(t *testing.T) {
	m, _ := newTestApp(t)
	wantView(t, m, "Services", "▌ s3", "Simple Storage Service", "Endpoint", "Keys", "1/1  s3", "Ready")
	if m = press(t, m, "tab"); m.(app).focus != onServices {
		t.Fatal("tab left the services before s3 was open")
	}
	m = press(t, m, "enter")
	wantView(t, m, "s3 · buckets", "archive", "photos", "1/2  archive", "Bucket", "Created")
	if m = press(t, m, "tab"); m.(app).focus != onServices {
		t.Fatal("tab did not go back to the services")
	}
	wantView(t, m, "Simple Storage Service", "archive") // the list stays on screen
	if m = press(t, m, "tab", "esc"); m.(app).focus != onServices {
		t.Fatal("esc in the bucket list did not go back to the services")
	}
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")}); cmd == nil {
		t.Fatal("q does not quit")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("q does not quit")
	}
}

func TestGatewayDown(t *testing.T) {
	e := newEnv(t)
	e.gw.down = true
	m := e.start(t)
	m = press(t, m, "enter")
	wantView(t, m, "s3 · buckets", "Not listed")
	v := m.View()
	lines := strings.Split(v, "\n")
	if !strings.HasPrefix(lines[len(lines)-1], " ✗ no connection · go run ./cmd/gateway") || strings.Count(v, "no connection") != 1 {
		t.Fatalf("want one \"no connection\", at the bottom left:\n%s", v)
	}

	e.gw.down = false
	m, cmd := m.Update(retryMsg{})
	m = settle(t, m, cmd)
	wantView(t, m, "archive", "photos", "✓ the gateway answers again")
	if strings.Contains(m.View(), "no connection") {
		t.Fatal("no connection is still on screen")
	}
}

func TestBrowse(t *testing.T) {
	m, _ := newTestApp(t)
	m = press(t, m, "enter", "down", "enter")
	if got := names(m); got != "2024/ backup/ readme.txt rtl\u202e.txt" {
		t.Fatalf("photos: got %q", got)
	}
	wantView(t, m, "s3 · photos/", "folder", `"rtl\u202e.txt"`)
	if strings.Contains(m.View(), "\u202e") {
		t.Fatal("the view prints a right-to-left mark raw")
	}

	m = press(t, m, "down", "enter")
	if got := names(m); got != "x.txt" {
		t.Fatalf("photos/backup/: got %q", got)
	}
	if m = press(t, m, "backspace"); selected(m) != "backup/" {
		t.Fatalf("back selects %q, want the folder you left", selected(m))
	}
	m = press(t, m, "g", "enter")
	if got := names(m); got != "trip/ cat.txt" {
		t.Fatalf("photos/2024/: got %q", got)
	}
	if m = press(t, m, "backspace"); selected(m) != "2024/" {
		t.Fatalf("back selects %q, want the folder you left", selected(m))
	}
	if m = press(t, m, "backspace"); selected(m) != "photos" {
		t.Fatalf("back to the buckets selects %q", selected(m))
	}
}

func TestOpenObject(t *testing.T) {
	m, _ := newTestApp(t)
	m = press(t, m, "enter", "down", "enter", "down", "down") // photos/readme.txt
	wantView(t, m, "Object", "Key      readme.txt", "10 B (10 bytes)", "ETag", "Press enter to open it", "3/4  photos/readme.txt")
	m = press(t, m, "enter")
	wantView(t, m, "photos/readme.txt", "line 1/1", "Type     text/plain", "Metadata", "team     docs")
	if m = press(t, m, "esc"); m.(app).viewing {
		t.Fatal("esc did not close the viewer")
	}
	m = press(t, m, "g")
	wantView(t, m, "Folder", "Prefix   2024/")
	m = press(t, m, "?")
	wantView(t, m, "Keys", "new bucket", "upload a file")
}

func TestViewUntrusted(t *testing.T) {
	m, _ := newTestApp(t)
	m = press(t, m, "enter", "enter", "enter") // archive/bin.dat
	wantView(t, m, "This object is not text (3 B)")
	m = press(t, m, "esc", "down", "enter") // archive/esc.txt
	wantView(t, m, `"\x1b[2Jboom"`)
	if strings.Contains(m.View(), "\x1b[2J") {
		t.Fatal("the viewer prints an escape sequence from the object raw")
	}
}

func TestStaleListIsIgnored(t *testing.T) {
	m, _ := newTestApp(t)
	m = press(t, m, "enter", "down", "enter")
	m, _ = m.Update(listedMsg{bucket: "photos", prefix: "2024/", page: client.ListPage{Prefixes: []string{"2024/old/"}}})
	if got := names(m); got != "2024/ backup/ readme.txt rtl\u202e.txt" {
		t.Fatalf("a reply for another folder changed the rows: %q", got)
	}
}

func TestDownloadAndDelete(t *testing.T) {
	m, e := newTestApp(t)
	m = press(t, m, "enter", "down", "enter", "down", "down", "d")
	if got, err := os.ReadFile(filepath.Join(e.dir, "readme.txt")); err != nil || string(got) != "readme.txt" {
		t.Fatalf("downloaded file: got %q (%v)", got, err)
	}
	wantView(t, m, "✓ downloaded readme.txt")
	m = press(t, m, "d")
	wantView(t, m, "✗ open") // the file exists, and it is not overwritten

	m = press(t, m, "x")
	wantView(t, m, "Delete object readme.txt?", "y delete", "n keep")
	m = press(t, m, "n")
	wantView(t, m, "kept readme.txt", "readme.txt")
	m = press(t, m, "x", "y")
	if got := names(m); got != "2024/ backup/ rtl\u202e.txt" {
		t.Fatalf("after delete: got %q", got)
	}
	wantView(t, m, "✓ deleted readme.txt")

	m = press(t, m, "g", "x") // g: the first row, the folder 2024/
	wantView(t, m, "a folder is only a key prefix")

	m = press(t, m, "backspace", "x", "y")
	wantView(t, m, "BucketNotEmpty")
}

func TestUploadDialog(t *testing.T) {
	m, e := newTestApp(t)
	file := filepath.Join(e.dir, "new.txt")
	if err := os.WriteFile(file, []byte("new bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	m = press(t, m, "enter", "down", "enter", "enter", "u") // into photos/2024/, then the dialog
	wantView(t, m, "Upload a file", "File", "To", "photos/2024/")
	m = press(t, m, "enter")
	wantView(t, m, "type the path of a file")

	m = press(t, m, filepath.Join(e.dir, "nope.txt"), "enter")
	if a := m.(app); !a.asking || !strings.HasPrefix(a.dialog.err, "open ") {
		t.Fatalf("the dialog does not show the error: open %v, error %q", a.asking, a.dialog.err)
	}

	m = press(t, m, "ctrl+u", `"`+file+`"`) // in quotes, as a dropped file comes
	wantView(t, m, "→ photos/2024/new.txt")
	if m = press(t, m, "enter"); m.(app).asking {
		t.Fatal("the dialog is still open after the upload")
	}
	if got := names(m); got != "trip/ cat.txt new.txt" || selected(m) != "2024/new.txt" {
		t.Fatalf("after upload: got %q, selected %q", got, selected(m))
	}
	wantView(t, m, "✓ uploaded photos/2024/new.txt (9 B)")

	m = press(t, m, "u", file, "tab", "ctrl+u", "archive/docs/renamed.txt", "enter")
	if o, err := e.c.HeadObject(t.Context(), "archive", "docs/renamed.txt"); err != nil || o.Size != 9 {
		t.Fatalf("upload to another bucket and key: %+v, %v", o, err)
	}

	m = press(t, m, "u", "ctrl+o")
	wantView(t, m, "Pick a file to upload", "   Size Name", "new.txt")
	m = press(t, m, "enter")
	if a := m.(app); a.picking || !a.asking {
		t.Fatal("the picked file did not go back to the dialog")
	}
	wantView(t, m, "→ photos/2024/new.txt")
	if m = press(t, m, "esc"); m.(app).asking {
		t.Fatal("esc did not close the dialog")
	}
}

func TestDialogWaitsForItsReply(t *testing.T) {
	m, e := newTestApp(t)
	file := filepath.Join(e.dir, "new.txt")
	if err := os.WriteFile(file, []byte("new bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	m = press(t, m, "enter", "down", "enter", "down", "down") // photos/readme.txt
	m, download := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
	m = press(t, m, "u", file)
	m, submit := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m, put := m.Update(submit()) // the upload starts; its reply waits
	m = settle(t, m, download)   // the download ends first
	if a := m.(app); !a.asking || !a.dialog.busy {
		t.Fatal("the reply to the download closed the upload dialog")
	}
	m = press(t, m, "esc", "u")
	if a := m.(app); !a.asking || !a.dialog.busy {
		t.Fatal("u during the upload did not show its dialog again")
	}
	if m = settle(t, m, put); m.(app).asking {
		t.Fatal("the reply to the upload did not close the dialog")
	}
	wantView(t, m, "✓ uploaded photos/new.txt (9 B)")
}

func TestNewBucket(t *testing.T) {
	m, _ := newTestApp(t)
	m = press(t, m, "enter", "n", "Bad_Name", "enter")
	if a := m.(app); !a.asking || !strings.Contains(a.dialog.err, "InvalidBucketName") {
		t.Fatalf("the dialog does not show the error: open %v, error %q", a.asking, a.dialog.err)
	}
	if m = press(t, m, "ctrl+u", "logs", "enter"); m.(app).asking {
		t.Fatal("the dialog is still open after the bucket was made")
	}
	if got := names(m); got != "archive logs photos" || selected(m) != "logs" {
		t.Fatalf("after create: got %q, selected %q", got, selected(m))
	}
	wantView(t, m, "✓ created bucket logs")
}

func TestActions(t *testing.T) {
	m, _ := newTestApp(t)
	wantView(t, m, "enter open", "r refresh", "? keys", "q quit")
	m = press(t, m, "enter")
	wantView(t, m, "n new bucket · x delete", "⌫ back")
	m = press(t, m, "u") // the bucket list: no bucket is open to upload into
	if title := strings.Split(m.View(), "\n")[1]; m.(app).asking || strings.Contains(title, "u upload") {
		t.Fatalf("upload is offered outside a bucket: dialog %v, title %q", m.(app).asking, title)
	}
	wantView(t, m, "open a bucket to upload a file into it")
	m = press(t, m, "down", "enter")
	if title := strings.Split(m.View(), "\n")[1]; !strings.Contains(title, "s3 · photos/") ||
		!strings.Contains(title, "u upload · d download · x delete") {
		t.Fatalf("the list title has no commands: %q", title)
	}

	m = press(t, m, "tab", "u") // u works from the Services pane while a bucket is open
	if a := m.(app); !a.asking || a.dialog.kind != uploadDialog || a.focus != onList {
		t.Fatal("u on the Services pane did not open the upload dialog")
	}
	wantView(t, m, "esc cancel")
	m = press(t, m, "esc", "tab", "n")
	if a := m.(app); !a.asking || a.dialog.kind != bucketDialog {
		t.Fatal("n on the Services pane did not open the bucket dialog")
	}
}

func TestListColumns(t *testing.T) {
	m, _ := newTestApp(t)
	m = press(t, m, "enter")
	wantView(t, m, "  Name", "Created", "archive")
	m = press(t, m, "down", "enter") // photos: 2 folders, then 2 objects
	wantView(t, m, "  Name", "Size", "Modified", "2024/", "—")

	b := m.(app).browser.resize(3) // the column names and 2 rows
	b, _ = b.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	if lines := b.lines(60, true); len(lines) != 3 || !strings.Contains(lines[0], "Modified") || !strings.Contains(lines[2], "rtl") {
		t.Fatalf("want the column names, then the last 2 rows: %q", lines)
	}
}

func TestRow(t *testing.T) {
	for _, tt := range []struct{ selected, active bool }{{true, true}, {true, false}, {false, false}} {
		r := ansi.Strip(row("cat.txt", "10 B", 20, tt.selected, tt.active))
		if lipgloss.Width(r) != 20 || !strings.HasSuffix(r, "10 B ") {
			t.Errorf("selected %v, active %v: %q, want 20 cells with one cell after the meta", tt.selected, tt.active, r)
		}
	}
	if h := ansi.Strip(header("Name", "Size", 20)); h != ansi.Strip(row("Name", "Size", 20, false, false)) {
		t.Errorf("the column names are not in the cells of a row: %q", h)
	}
}

// TestLayout checks that the view fills the window exactly, with and without the dialog,
// and that a narrow window has no details pane.
func TestLayout(t *testing.T) {
	m, _ := newTestApp(t)
	m = press(t, m, "enter")
	check := func(m tea.Model, size tea.WindowSizeMsg) {
		t.Helper()
		if v := m.View(); lipgloss.Width(v) != size.Width || lipgloss.Height(v) != size.Height {
			t.Errorf("%dx%d: the view is %dx%d", size.Width, size.Height, lipgloss.Width(v), lipgloss.Height(v))
		}
	}
	sizes := []tea.WindowSizeMsg{{Width: 120, Height: 30}, {Width: 100, Height: 20}, {Width: 60, Height: 12}, {Width: 59, Height: 20}}
	for _, size := range sizes {
		m, _ = m.Update(size)
		check(m, size)
	}
	wantView(t, m, "Make the terminal larger")

	m, _ = m.Update(sizes[0])
	m = press(t, m, "n")
	check(m, sizes[0])
	m = press(t, m, "esc")

	m, _ = m.Update(sizes[1])
	if top := strings.Split(m.View(), "\n")[0]; strings.Count(top, "╮") != 2 {
		t.Fatalf("want 2 panes at 100 columns, with no details pane: %q", top)
	}
	m = press(t, m, "?")
	wantView(t, m, "Keys", "upload a file")
}

func TestCursorFit(t *testing.T) {
	tests := []struct {
		name string
		in   cursor
		n, h int
		want cursor
	}{
		{"scroll down", cursor{5, 0}, 10, 3, cursor{5, 3}},
		{"scroll up", cursor{2, 5}, 10, 3, cursor{2, 2}},
		{"no move", cursor{4, 3}, 10, 3, cursor{4, 3}},
		{"the list got shorter", cursor{9, 8}, 4, 3, cursor{3, 1}},
		{"empty list", cursor{3, 2}, 0, 3, cursor{0, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.in.fit(tt.n, tt.h); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestTextLines(t *testing.T) {
	tests := []struct {
		name string
		data string
		cut  bool
		want []string // nil: not text
	}{
		{"tabs and CRLF", "a\tb\r\nc\n", false, []string{"a    b", "c"}},
		{"escape sequence", "\x1b[31mred", false, []string{`"\x1b[31mred"`}},
		{"NUL byte", "a\x00b", false, nil},
		{"not UTF-8", "\xff", false, nil},
		{"rune cut at the limit", "ab\xc3", true, []string{"ab"}},
		{"bad rune at the end", "ab\xc3", false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := textLines([]byte(tt.data), tt.cut)
			if ok != (tt.want != nil) || !slices.Equal(got, tt.want) {
				t.Errorf("got %q (%v), want %q", got, ok, tt.want)
			}
		})
	}
}

func TestUnsafeDownloadNames(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"..", "x/..", `a\..\..\evil`} {
		msg := downloadCmd(t.Context(), nil, "photos", key, dir)()
		if e, ok := msg.(errMsg); !ok || !strings.Contains(e.err.Error(), "not a safe file name") {
			t.Errorf("key %q: got %#v", key, msg)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("files written: %v", left)
	}
}

func TestFormat(t *testing.T) {
	sizes := []struct {
		n    int64
		want string
	}{{0, "0 B"}, {1023, "1023 B"}, {1024, "1.0 KiB"}, {1536, "1.5 KiB"}, {5 << 30, "5.0 GiB"}}
	for _, tt := range sizes {
		if got := humanSize(tt.n); got != tt.want {
			t.Errorf("humanSize(%d): got %s, want %s", tt.n, got, tt.want)
		}
	}
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ages := []struct {
		d    time.Duration
		want string
	}{{30 * time.Second, "just now"}, {5 * time.Minute, "5m ago"}, {3 * time.Hour, "3h ago"}, {48 * time.Hour, "2d ago"}, {400 * 24 * time.Hour, "1y ago"}}
	for _, tt := range ages {
		if got := ago(now.Add(-tt.d), now); got != tt.want {
			t.Errorf("ago(%v): got %s, want %s", tt.d, got, tt.want)
		}
	}
}
