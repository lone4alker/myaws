package tui

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"myaws/internal/client"
)

const viewLimit = 64 << 10 // the viewer reads at most this much of an object

// viewer shows the start of an object as text.
type viewer struct {
	keys  keyMap
	name  string   // bucket/key, printable
	note  string   // the size, or why there is no text
	lines []string // printable lines
	cur   cursor   // cur.i is the first line on screen
	rows  int
}

func newViewer(msg viewMsg, keys keyMap, rows int) viewer {
	return viewer{keys: keys, name: msg.name, note: msg.note, lines: msg.lines}.resize(rows)
}

// height is the number of text lines on screen, under the note and a blank line.
func (v viewer) height() int { return max(v.rows-2, 1) }

// tops is the number of first lines that keep the screen full.
func (v viewer) tops() int { return max(len(v.lines)-v.height()+1, 1) }

func (v viewer) resize(rows int) viewer {
	v.rows = rows
	v.cur = v.cur.fit(v.tops(), v.height())
	return v
}

func (v viewer) Update(msg tea.KeyMsg) viewer {
	v.cur, _ = v.cur.move(v.keys, msg, v.tops(), v.height())
	return v
}

func (v viewer) view() []string {
	out := []string{mutedStyle.Render(v.note), ""}
	for _, l := range v.lines[v.cur.i:min(v.cur.i+v.height(), len(v.lines))] {
		out = append(out, textStyle.Render(l))
	}
	return out
}

// where is the footer text: the first line on screen, and the object.
func (v viewer) where() (string, string) {
	return fmt.Sprintf("line %d/%d", min(v.cur.i+1, len(v.lines)), len(v.lines)), v.name
}

// textLines splits data into printable lines, or reports false when data is not UTF-8 text.
// Object data is untrusted, so a line with an escape sequence shows quoted.
// cut means data stops at viewLimit, so its last rune can be incomplete.
func textLines(data []byte, cut bool) ([]string, bool) {
	for i := 0; cut && i < utf8.UTFMax-1 && !utf8.Valid(data); i++ {
		data = data[:len(data)-1]
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, false
	}
	s := strings.ReplaceAll(strings.TrimSuffix(string(data), "\n"), "\t", "    ")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = client.Printable(strings.TrimSuffix(l, "\r"))
	}
	return lines, true
}
