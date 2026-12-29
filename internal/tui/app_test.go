package tui

import (
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"myaws/internal/client"
	"myaws/internal/s3"
)

// newTestApp returns the TUI app for a real s3 handler with the buckets archive and photos.
func newTestApp(t *testing.T) (tea.Model, string) {
	t.Helper()
	srv := httptest.NewServer(s3.New(t.TempDir(), slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	c := client.New(srv.URL, srv.Client())
	for _, b := range []string{"archive", "photos"} {
		if err := c.CreateBucket(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"2024/cat.txt", "2024/trip/a.txt", "backup/x.txt", "readme.txt", "rtl\u202e.txt"} {
		opts := client.PutOptions{}
		if k == "readme.txt" {
			opts = client.PutOptions{Type: "text/plain", Meta: map[string]string{"team": "docs"}}
		}
		if _, err := c.PutObject(t.Context(), "photos", k, strings.NewReader(k), int64(len(k)), opts); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	m := tea.Model(newApp(t.Context(), c, dir))
	m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	return settle(t, m, m.Init()), dir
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

func run(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case nil, tea.QuitMsg:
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

func press(t *testing.T, m tea.Model, keys ...string) tea.Model {
	t.Helper()
	special := map[string]tea.KeyType{"enter": tea.KeyEnter, "backspace": tea.KeyBackspace, "esc": tea.KeyEsc, "down": tea.KeyDown, "tab": tea.KeyTab}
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
	wantView(t, m, "Services", "▌ s3", "Simple Storage Service", "Endpoint", "http://127.0.0.1:", "Keys", "1/1  s3", "Ready")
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

func TestDetails(t *testing.T) {
	m, _ := newTestApp(t)
	m = press(t, m, "enter", "down", "enter", "down", "down") // photos/readme.txt
	wantView(t, m, "Object", "Key      readme.txt", "10 B (10 bytes)", "ETag", "Press enter to load", "3/4  photos/readme.txt")
	m = press(t, m, "enter")
	wantView(t, m, "Type     text/plain", "Metadata", "team     docs")
	m = press(t, m, "g")
	wantView(t, m, "Folder", "Prefix   2024/")
	m = press(t, m, "?")
	wantView(t, m, "Keys", "upload a file here")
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
	m, dir := newTestApp(t)
	m = press(t, m, "enter", "down", "enter", "down", "down", "d")
	if got, err := os.ReadFile(filepath.Join(dir, "readme.txt")); err != nil || string(got) != "readme.txt" {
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

func TestUpload(t *testing.T) {
	m, dir := newTestApp(t)
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	m = press(t, m, "enter", "down", "enter", "enter", "u") // into photos/2024/, then open the file picker
	wantView(t, m, "Upload to photos/2024/", "new.txt", "upload the file")
	m = press(t, m, "esc")
	wantView(t, m, "upload canceled", "trip/")

	m = press(t, m, "u", "enter")
	if got := names(m); got != "trip/ cat.txt new.txt" {
		t.Fatalf("after upload: got %q", got)
	}
	wantView(t, m, "✓ uploaded 2024/new.txt (9 B)")
}

// TestLayout checks that the view fills the window exactly, and drops the details pane when narrow.
func TestLayout(t *testing.T) {
	m, _ := newTestApp(t)
	m = press(t, m, "enter")
	for _, size := range []tea.WindowSizeMsg{{Width: 100, Height: 30}, {Width: 80, Height: 20}, {Width: 60, Height: 12}, {Width: 59, Height: 20}} {
		m, _ = m.Update(size)
		v := m.View()
		if w, h := lipgloss.Width(v), lipgloss.Height(v); w != size.Width || h != size.Height {
			t.Errorf("%dx%d: the view is %dx%d", size.Width, size.Height, w, h)
		}
	}
	wantView(t, m, "Make the terminal larger")

	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	if strings.Contains(m.View(), "Created") {
		t.Fatal("the details pane is on screen at 80 columns")
	}
	m = press(t, m, "?")
	wantView(t, m, "Keys", "upload a file here")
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
