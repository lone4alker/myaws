package tui

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"myaws/internal/client"
)

// versionIDs lists the versions of one key in photos, newest first, with " marker" after a delete marker.
func versionIDs(t *testing.T, c *client.Client, key string) []string {
	t.Helper()
	page, err := c.ListObjectVersions(t.Context(), "photos", client.VersionsInput{Prefix: key})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range page.Versions {
		if v.Key == key {
			ids = append(ids, v.VersionID+map[bool]string{true: " marker"}[v.DeleteMarker])
		}
	}
	return ids
}

func TestVersionsView(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if err := e.c.PutBucketVersioning(ctx, "photos", client.VersioningEnabled); err != nil {
		t.Fatal(err)
	}
	put, err := e.c.PutObject(ctx, "photos", "readme.txt", strings.NewReader("new readme"), 10, client.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.DeleteObject(ctx, "photos", "backup/x.txt", ""); err != nil {
		t.Fatal(err)
	}
	m := e.start(t)
	m = press(t, m, "enter", "down", "enter", "down") // photos, then readme.txt: backup/ holds only a marker, so it is not listed
	wantView(t, m, "versioning on   ")
	m = press(t, m, "enter", "esc") // the HEAD of the open names the latest version
	wantView(t, m, "Version  "+put.VersionID)

	m = press(t, m, "v")
	wantView(t, m, "Version", "null", "v hide versions · c restore", "backup/") // the list shows the IDs at 120 cells
	if s, _ := m.(app).browser.selected(); s.key != "readme.txt" || !s.latest {
		t.Fatalf("after v: selected %+v, want the latest readme.txt", s)
	}
	m = press(t, m, "down") // the null version from before versioning
	if s, _ := m.(app).browser.selected(); s.version != "null" || s.latest {
		t.Fatalf("selected %+v, want the null version of readme.txt", s)
	}
	wantView(t, m, "Latest   no", "Press c, then")
	m = press(t, m, "enter")
	wantView(t, m, "photos/readme.txt · version null", "readme.txt")
	m = press(t, m, "esc", "d")
	if got, err := os.ReadFile(filepath.Join(e.dir, "readme.txt")); err != nil || string(got) != "readme.txt" {
		t.Fatalf("download of the null version: got %q (%v)", got, err)
	}

	m = press(t, m, "c")
	wantView(t, m, "From", "photos/readme.txt · version null")
	m = press(t, m, "enter") // the key exists: the dialog asks first
	wantView(t, m, "photos/readme.txt exists. Press enter again to replace it.")
	m = press(t, m, "enter")
	wantView(t, m, "✓ copied to photos/readme.txt · version ")
	body, err := e.c.GetObject(ctx, "photos", "readme.txt", client.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(body)
	body.Close()
	if string(got) != "readme.txt" {
		t.Fatalf("after the restore: got %q", got)
	}
	ids := versionIDs(t, e.c, "readme.txt")
	if len(ids) != 3 || ids[2] != "null" {
		t.Fatalf("versions after the restore: %v", ids)
	}
	wantView(t, m, "✓ copied to photos/readme.txt · version "+ids[0])

	m = press(t, m, "down") // the version that the restore replaced
	m = press(t, m, "x")
	wantView(t, m, "Delete version "+ids[1]+" of readme.txt for good?", "y delete", "n keep")
	m = press(t, m, "y")
	wantView(t, m, "✓ deleted version "+ids[1]+" of readme.txt")
	if got := versionIDs(t, e.c, "readme.txt"); len(got) != 2 || got[0] != ids[0] || got[1] != "null" {
		t.Fatalf("versions after the delete: %v, want %v without %s", got, ids, ids[1])
	}

	m = press(t, m, "g", "down", "enter") // the folder backup/: a delete marker over x.txt
	mk, _ := m.(app).browser.selected()
	if !mk.marker || !mk.latest {
		t.Fatalf("in backup/: selected %+v, want the delete marker", mk)
	}
	wantView(t, m, "deleted", "Delete marker", "so the key looks")
	m = press(t, m, "enter")
	wantView(t, m, "a delete marker has no data to open")
	m = press(t, m, "c", "d")
	if m.(app).asking {
		t.Fatal("c on a delete marker opened the copy dialog")
	}
	m = press(t, m, "x")
	wantView(t, m, "Delete this delete marker of x.txt?")
	m = press(t, m, "y")
	wantView(t, m, "✓ deleted delete marker "+mk.version+" of x.txt")
	if _, err := e.c.HeadObject(ctx, "photos", "backup/x.txt", ""); err != nil {
		t.Fatalf("x.txt is not back after the marker went: %v", err)
	}

	m = press(t, m, "v")
	if strings.Contains(m.View(), "v hide versions") {
		t.Fatal("v did not go back to the latest objects")
	}
	m = press(t, m, "x", "y") // with versioning, a delete adds a marker
	xs := versionIDs(t, e.c, "backup/x.txt")
	if len(xs) != 2 || !strings.HasSuffix(xs[0], " marker") {
		t.Fatalf("versions of x.txt: %v", xs)
	}
	wantView(t, m, "added delete marker "+strings.TrimSuffix(xs[0], " marker")+" to x.txt")
}

func TestVersioningKey(t *testing.T) {
	m, e := newTestApp(t)
	m = press(t, m, "enter", "V")
	wantView(t, m, "open a bucket to turn its versioning on or off")
	m = press(t, m, "v")
	wantView(t, m, "open a bucket to see the versions of its objects")

	m = press(t, m, "down", "enter", "V") // photos
	wantView(t, m, "Turn on versioning of photos?", "y turn on", "n cancel")
	m = press(t, m, "n")
	wantView(t, m, "versioning of photos stays off")
	m = press(t, m, "V", "y")
	wantView(t, m, "✓ versioning of photos is on")
	m = press(t, m, "r")
	wantView(t, m, "versioning on   ") // the footer shows the state when no status replaces it
	if s, err := e.c.GetBucketVersioning(t.Context(), "photos"); err != nil || s != client.VersioningEnabled {
		t.Fatalf("versioning: got %q (%v)", s, err)
	}
	m = press(t, m, "V")
	wantView(t, m, "Suspend versioning of photos?", "y suspend")
	m = press(t, m, "y")
	wantView(t, m, "✓ versioning of photos is suspended")
	if s, _ := e.c.GetBucketVersioning(t.Context(), "photos"); s != client.VersioningSuspended {
		t.Fatalf("versioning: got %q", s)
	}
	if err := e.c.PutBucketVersioning(t.Context(), "photos", client.VersioningEnabled); err != nil { // as the CLI does
		t.Fatal(err)
	}
	m = press(t, m, "r")
	wantView(t, m, "versioning on   ")
	m = press(t, m, "backspace", "g", "enter") // archive: the footer has no versioning of photos
	if v := m.View(); strings.Contains(v, "versioning") {
		t.Fatalf("archive shows a versioning state:\n%s", v)
	}
}
