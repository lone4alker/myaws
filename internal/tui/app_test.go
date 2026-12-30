package tui

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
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
	down  bool
	parts int           // UploadPart requests
	stall chan struct{} // if set, part 2 sends on it, then waits until its request is canceled
	next  http.RoundTripper
}

func (f *flaky) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.down {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}
	if q := r.URL.Query(); q.Has("partNumber") {
		f.parts++
		if f.stall != nil && q.Get("partNumber") == "2" {
			f.stall <- struct{}{}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
	}
	return f.next.RoundTrip(r)
}

type env struct {
	dir  string // the folder the TUI starts in
	data string // the data folder of s3d
	gw   *flaky
	c    *client.Client
}

// newEnv starts a real s3 handler: archive holds data that is not plain text, photos holds folders and objects.
func newEnv(t *testing.T) *env {
	t.Helper()
	data := t.TempDir()
	srv := httptest.NewServer(s3.New(data, slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	gw := &flaky{next: srv.Client().Transport}
	c := client.New(srv.URL, &http.Client{Transport: gw})
	for _, b := range []string{"archive", "photos"} {
		if err := c.CreateBucket(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	e := &env{dir: t.TempDir(), data: data, gw: gw, c: c}
	e.put(t, "archive", "bin.dat", "\x00\x01\x02", client.PutOptions{})
	e.put(t, "archive", "esc.txt", "\x1b[2Jboom\n", client.PutOptions{})
	for _, k := range []string{"2024/cat.txt", "2024/trip/a.txt", "backup/x.txt", "rtl\u202e.txt"} {
		e.put(t, "photos", k, k, client.PutOptions{})
	}
	e.put(t, "photos", "readme.txt", "readme.txt", client.PutOptions{Type: "text/plain", Meta: map[string]string{"team": "docs"}})
	return e
}

func (e *env) put(t *testing.T, bucket, key, body string, opts client.PutOptions) {
	t.Helper()
	if _, err := e.c.PutObject(t.Context(), bucket, key, strings.NewReader(body), int64(len(body)), opts); err != nil {
		t.Fatal(err)
	}
}

// start returns the TUI app after its first list.
func (e *env) start(t *testing.T) tea.Model {
	a := newApp(t.Context(), e.c, e.dir)
	a.browser.retryAfter = 0
	m := tea.Model(a)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return settle(t, m, m.Init())
}

// writeFile writes data to name in the folder that the TUI starts in, and returns its path.
func (e *env) writeFile(t *testing.T, name, data string) string {
	t.Helper()
	path := filepath.Join(e.dir, name)
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func newTestApp(t *testing.T) (tea.Model, *env) {
	e := newEnv(t)
	return e.start(t), e
}

// settle runs cmd as the Bubble Tea loop does: each message goes back into Update until no command is left.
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

// TestLateViewerReply moves on before the object arrives: d and c in the viewer act on the selected row.
func TestLateViewerReply(t *testing.T) {
	for _, away := range []string{"down", "backspace"} {
		m, _ := newTestApp(t)
		m = press(t, m, "enter", "down", "enter", "down", "down") // photos/readme.txt
		m, open := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m = settle(t, press(t, m, away), open)
		if m.(app).viewing {
			t.Errorf("after %s, the viewer shows %s, but %s is selected", away, m.(app).viewer.name, selected(m))
		}
	}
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
	m, _ = m.Update(listedMsg{bucket: "photos", prefix: "2024/", entries: []entry{{name: "old/", key: "2024/old/", dir: true}}})
	m, _ = m.Update(listedMsg{bucket: "photos", versions: true, entries: []entry{{name: "old.txt", key: "old.txt"}}})
	if got := names(m); got != "2024/ backup/ readme.txt rtl\u202e.txt" {
		t.Fatalf("a reply for another folder or view changed the rows: %q", got)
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
	wantView(t, m, "readme.txt exists")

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
	wantView(t, m, "✗ the bucket still has objects or old versions")
	if v := press(t, m, "down").View(); strings.Contains(v, "✗") {
		t.Fatalf("the next key did not drop the error:\n%s", v)
	}
}

// stalled sends the start of readme.txt, then waits for done and fails.
type stalled struct {
	next       http.RoundTripper
	sent, done chan struct{}
}

func (s *stalled) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.next.RoundTrip(r)
	if err == nil && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "readme.txt") {
		resp.Body = io.NopCloser(io.MultiReader(strings.NewReader("read"), s))
	}
	return resp, err
}

func (s *stalled) Read([]byte) (int, error) {
	close(s.sent)
	<-s.done
	return 0, io.ErrUnexpectedEOF
}

func TestPartOfDownloadHasNoFullName(t *testing.T) {
	e := newEnv(t)
	s := &stalled{next: e.gw.next, sent: make(chan struct{}), done: make(chan struct{})}
	e.gw.next = s
	_, get := press(t, e.start(t), "enter", "down", "enter", "down", "down").Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
	over := make(chan struct{})
	go func() { run(get); close(over) }()
	<-s.sent // q ends the process here
	if got, err := os.ReadFile(filepath.Join(e.dir, "readme.txt")); err == nil {
		t.Errorf("a part of the object looks like all of it: %q", got)
	}
	close(s.done)
	<-over
	if left, _ := os.ReadDir(e.dir); len(left) != 0 {
		t.Errorf("files after the failed download: %v", left)
	}
}

// TestReplyEndsTheQuestion gets a reply while the footer asks about an object: y must not delete what the reply shows.
func TestReplyEndsTheQuestion(t *testing.T) {
	e := newEnv(t)
	e.put(t, "photos", "logs", "x", client.PutOptions{})
	if err := e.c.CreateBucket(t.Context(), "logs"); err != nil {
		t.Fatal(err)
	}
	m := press(t, e.start(t), "enter", "down", "down", "enter", "n", "new-bucket")
	m, submit := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m, create := m.Update(submit())
	m = press(t, m, "esc", "down", "down", "x")
	wantView(t, m, "Delete object logs?")
	m = press(t, settle(t, m, create), "y")
	if err := e.c.HeadBucket(t.Context(), "logs"); err != nil {
		t.Errorf("y deleted the bucket logs, but the question was about the object: %v", err)
	}
	wantView(t, press(t, m, "x"), "Delete bucket new-bucket?")
}

func TestFolderObjectHasAName(t *testing.T) {
	e := newEnv(t)
	e.put(t, "photos", "2024/", "", client.PutOptions{})
	if got := names(press(t, e.start(t), "enter", "down", "enter", "enter")); got != "trip/ 2024/ cat.txt" {
		t.Fatalf("got %q", got)
	}
}

func TestFieldKeys(t *testing.T) {
	d := newUploadDialog("photos/", t.TempDir(), newKeys(), 76)
	for _, st := range []struct {
		key  tea.KeyType
		want string
	}{{tea.KeyShiftTab, "Meta"}, {tea.KeyUp, "Type"}, {tea.KeyDown, "Meta"}, {tea.KeyTab, "File"}} {
		if d, _ = d.Update(tea.KeyMsg{Type: st.key}); d.labels[d.focus] != st.want {
			t.Fatalf("%v goes to %s, want %s", st.key, d.labels[d.focus], st.want)
		}
	}
}

func TestUploadDialog(t *testing.T) {
	m, e := newTestApp(t)
	file := e.writeFile(t, "new.txt", "new bytes")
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
	if o, err := e.c.HeadObject(t.Context(), "archive", "docs/renamed.txt", ""); err != nil || o.Size != 9 {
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
	file := e.writeFile(t, "new.txt", "new bytes")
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
	if a := m.(app); !a.asking || !strings.Contains(a.dialog.err, "lowercase letters") {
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

func TestCopyAndReplace(t *testing.T) {
	m, e := newTestApp(t)
	m = press(t, m, "enter", "down", "enter", "down", "down", "c")
	wantView(t, m, "Copy an object", "From", "photos/readme.txt")
	m = press(t, m, "enter") // To starts at the source
	wantView(t, m, "✗ to copy an object onto itself, change its type or metadata")
	if v := m.View(); strings.Contains(v, "request ID") || strings.Contains(v, "PUT /") {
		t.Fatalf("the error is not short:\n%s", v)
	}
	if v := press(t, m, "esc").View(); strings.Contains(v, "✗") {
		t.Fatalf("the error stays after the dialog closed:\n%s", v)
	}
	m = press(t, m, "ctrl+u", "photos/backup/x.txt", "enter")
	wantView(t, m, "photos/backup/x.txt exists. Press enter again to replace it.")
	e.put(t, "photos", "backup/x.txt", "changed", client.PutOptions{})
	m = press(t, m, "enter") // If-Match fails: the object is not the one that the user agreed to replace
	if o, _ := e.c.HeadObject(t.Context(), "photos", "backup/x.txt", ""); o.Size != 7 || !m.(app).asking {
		t.Fatalf("a changed object was replaced: size %d, dialog %v", o.Size, m.(app).asking)
	}
	wantView(t, m, "photos/backup/x.txt exists")
	if m = press(t, m, "enter"); m.(app).asking {
		t.Fatal("the dialog is still open after the copy")
	}
	wantView(t, m, "✓ copied to photos/backup/x.txt")
	if o, err := e.c.HeadObject(t.Context(), "photos", "backup/x.txt", ""); err != nil || o.Type != "text/plain" || o.Meta["team"] != "docs" {
		t.Fatalf("the copy: %+v, %v", o, err)
	}

	m = press(t, m, "c", "ctrl+u", "archive/docs/", "enter")
	if _, err := e.c.HeadObject(t.Context(), "archive", "docs/readme.txt", ""); err != nil || m.(app).asking {
		t.Fatalf("a To that ends in / does not get the name of the source: %v", err)
	}

	file := e.writeFile(t, "readme.txt", "new")
	m = press(t, m, "u", file, "enter")
	wantView(t, m, "photos/readme.txt exists")
	if o, _ := e.c.HeadObject(t.Context(), "photos", "readme.txt", ""); o.Size != 10 {
		t.Fatalf("the upload replaced the object before the user agreed: size %d", o.Size)
	}
	if m = press(t, m, "enter"); m.(app).asking {
		t.Fatal("the dialog is still open after the second enter")
	}
	if o, err := e.c.HeadObject(t.Context(), "photos", "readme.txt", ""); err != nil || o.Size != 3 {
		t.Fatalf("the upload did not replace the object: %+v, %v", o, err)
	}
}

func TestCopyNewMetadata(t *testing.T) {
	m, e := newTestApp(t)
	m = press(t, m, "enter", "down", "enter", "down", "down", "enter") // the viewer of photos/readme.txt
	wantView(t, m, "c copy")
	m = press(t, m, "c", "ctrl+u", "photos/page.html", "tab", "text/html", "tab", "color", "enter")
	wantView(t, m, "Copy an object", "type the metadata as name=value")
	m = press(t, m, "=red, size = big", "enter")
	o, err := e.c.HeadObject(t.Context(), "photos", "page.html", "")
	if err != nil || o.Type != "text/html" || !maps.Equal(o.Meta, map[string]string{"color": "red", "size": "big"}) {
		t.Fatalf("the copy with a new type and metadata: %+v, %v", o, err)
	}
	if !m.(app).viewing {
		t.Fatal("the copy closed the viewer")
	}

	m = press(t, m, "c", "tab", "text/markdown", "enter", "enter") // a copy onto itself changes the type
	if o, err := e.c.HeadObject(t.Context(), "photos", "readme.txt", ""); err != nil || o.Type != "text/markdown" || len(o.Meta) != 0 {
		t.Fatalf("the copy onto itself: %+v, %v", o, err)
	}
}

func TestBigUploadAsksFirst(t *testing.T) {
	m, e := newTestApp(t)
	file := e.writeFile(t, "big.bin", strings.Repeat("x", client.PartSize+1))
	m = press(t, m, "enter", "down", "enter", "u", file, "enter")
	m = press(t, m, "u", file, "enter")
	wantView(t, m, "photos/big.bin exists")
	if e.gw.parts != 2 {
		t.Fatalf("the upload sent parts before it asked: %d parts, want 2", e.gw.parts)
	}
	if m = press(t, m, "enter"); m.(app).asking || e.gw.parts != 4 {
		t.Fatalf("the replace: dialog %v, %d parts, want 4", m.(app).asking, e.gw.parts)
	}
}

func TestUploadTypeAndMeta(t *testing.T) {
	m, e := newTestApp(t)
	file := e.writeFile(t, "notes.md", "# hi")
	m = press(t, m, "enter", "down", "enter", "u", file, "tab", "tab", "text/x-notes", "tab", "team", "enter")
	wantView(t, m, "Upload a file", "type the metadata as name=value")
	if m = press(t, m, "=docs", "enter"); m.(app).asking {
		t.Fatal("the dialog is still open after the upload")
	}
	o, err := e.c.HeadObject(t.Context(), "photos", "notes.md", "")
	if err != nil || o.Type != "text/x-notes" || !maps.Equal(o.Meta, map[string]string{"team": "docs"}) {
		t.Fatalf("the upload with a type and metadata: %+v, %v", o, err)
	}
}

func TestUploadProgress(t *testing.T) {
	m, e := newTestApp(t)
	file := e.writeFile(t, "big.bin", strings.Repeat("x", 3<<20))
	m = press(t, m, "enter", "down", "enter", "u", file)
	m, submit := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m, put := m.Update(submit())
	batch := put().(tea.BatchMsg)         // the reply of the upload, and the wait for its reports
	reply, last := batch[0](), batch[1]() // the upload ends; its last report waits in the channel
	if p, ok := last.(progressMsg); !ok || p.sent != 3<<20 || p.target != "photos/big.bin" {
		t.Fatalf("the last report: %+v, want all 3 MiB of photos/big.bin", last)
	}
	m, next := m.Update(progressMsg{progress{"photos/big.bin", 1 << 20, 3 << 20}, last.(progressMsg).ch})
	wantView(t, m, "Sending… 33% · 1.0 MiB of 3.0 MiB", "uploading photos/big.bin… 33%")
	if next == nil {
		t.Fatal("the TUI does not wait for the next report")
	}
	asked, _ := press(t, m, "esc", "down", "down", "x").Update(progressMsg{progress{"photos/big.bin", 2 << 20, 3 << 20}, last.(progressMsg).ch})
	wantView(t, asked, "Delete object readme.txt?") // a report does not hide the question
	m = settle(t, m, func() tea.Msg { return reply })
	m, next = m.Update(last)
	if next != nil {
		t.Fatal("the TUI waits for reports after the upload ended")
	}
	wantView(t, m, "✓ uploaded photos/big.bin (3.0 MiB)") // a late report does not hide the result
}

func TestQuitStopsUpload(t *testing.T) {
	m, e := newTestApp(t)
	file := e.writeFile(t, "big.bin", strings.Repeat("x", client.PartSize+1))
	blobs := func() (n int) {
		_ = filepath.WalkDir(filepath.Join(e.data, "blobs"), func(_ string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return err
		})
		return n
	}
	before := blobs()
	e.gw.stall = make(chan struct{})
	m = press(t, m, "enter", "down", "enter", "u", file)
	m, submit := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m, put := m.Update(submit())
	reply := make(chan tea.Msg, 1)
	go func() { reply <- put().(tea.BatchMsg)[0]() }()
	<-e.gw.stall // s3d has stored part 1, and part 2 waits
	m, quit := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if quit != nil {
		t.Fatal("ctrl+c quit at once: the process ends before the client aborts the upload")
	}
	wantView(t, m, "stopping the upload")
	m, quit = m.Update(<-reply)
	if quit == nil {
		t.Fatal("no quit after the upload stopped")
	}
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatalf("after the upload stopped: got %T, want tea.QuitMsg", quit())
	}
	if got := blobs(); got != before {
		t.Fatalf("blobs: %d before the upload, %d after the quit: the abort did not free part 1", before, got)
	}
	if _, err := e.c.HeadObject(t.Context(), "photos", "big.bin", ""); err == nil {
		t.Fatal("the stopped upload made an object")
	}
}

// TestQuitBeforeUpload presses ctrl+c after enter, before the submitMsg comes: no upload runs yet, so it quits.
func TestQuitBeforeUpload(t *testing.T) {
	m, e := newTestApp(t)
	file := e.writeFile(t, "a.txt", "a")
	m = press(t, m, "enter", "down", "enter", "u", file)
	m, submit := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m, quit := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC}) // the cancel func is still nil
	if quit != nil {
		t.Fatal("ctrl+c quit while the upload dialog is busy")
	}
	if _, quit = m.Update(submit()); quit == nil {
		t.Fatal("the submitMsg after the quit started an upload")
	}
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatalf("got %T, want tea.QuitMsg", quit())
	}
}

func TestProgressReader(t *testing.T) {
	ch := make(chan progress, 1)
	pr := &progressReader{r: strings.NewReader("hello world"), p: progress{total: 11}, ch: ch}
	if _, err := io.Copy(io.Discard, io.LimitReader(pr, 4)); err != nil { // nobody takes the reports: a send must not block
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, pr); err != nil {
		t.Fatal(err)
	}
	if p := <-ch; p.sent != 11 || p.percent() != 100 || len(ch) != 0 {
		t.Fatalf("got %+v and %d more reports, want only the latest: 11 bytes, 100%%", p, len(ch))
	}
}

func TestActions(t *testing.T) {
	m, _ := newTestApp(t)
	wantView(t, m, "enter open", "r refresh", "? keys", "q quit")
	m = press(t, m, "enter")
	wantView(t, m, "n new bucket · x delete", "esc back")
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

// TestLayout checks that the view fills the window, with and without a dialog, and that a narrow one has no Details.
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
	if top, _, _ := strings.Cut(m.View(), "\n"); strings.Count(top, "╮") != 2 {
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
		msg := downloadCmd(t.Context(), nil, "photos", entry{key: key}, dir)()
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
	}{{0, "0 B"}, {1023, "1023 B"}, {1024, "1.0 KiB"}, {1536, "1.5 KiB"}, {1<<20 - 1, "1.0 MiB"}, {5 << 30, "5.0 GiB"}}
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
