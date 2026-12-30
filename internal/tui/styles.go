package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/filepicker"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// The palette: white text, gray borders and bar, one accent for the active pane and keys; the background stays.
var (
	accent = lipgloss.Color("#F2572B")
	white  = lipgloss.Color("#DEDEDE")
	mid    = lipgloss.Color("#959595")
	gray   = lipgloss.Color("#4D4D4D")
	danger = lipgloss.Color("1") // ANSI red, so the terminal theme sets it

	textStyle   = lipgloss.NewStyle().Foreground(white)
	boldStyle   = textStyle.Bold(true)
	mutedStyle  = lipgloss.NewStyle().Foreground(mid)
	accentStyle = lipgloss.NewStyle().Foreground(accent)
	strongStyle = accentStyle.Bold(true)
	errStyle    = lipgloss.NewStyle().Foreground(danger)
	barStyle    = lipgloss.NewStyle().Background(gray).Foreground(white) // the selected row
	headStyle   = mutedStyle.Bold(true)                                  // the column names over a list
)

const (
	servicesWidth       = 34
	minWidth, minHeight = 60, 12
	paneChrome          = 4 // the two borders and one cell of padding on each side
	paneTop             = 4 // the two borders, the title and the blank line under it
)

// pane draws a w×h box: the title with commands on its right, a blank line, then lines; the accent marks it active.
func pane(title, commands string, lines []string, w, h int, active bool) string {
	inner := max(w-paneChrome, 0)
	border, head := gray, boldStyle
	if active {
		border, head = accent, strongStyle
	}
	if lipgloss.Width(commands)+14 > inner {
		commands = "" // too narrow: the keys still work, and the Keys pane lists them
	}
	top := head.Render(ansi.Truncate(title, max(inner-lipgloss.Width(commands)-3, 0), "…")) // 3 cells apart
	if commands != "" {
		top += strings.Repeat(" ", inner-lipgloss.Width(top)-lipgloss.Width(commands)) + commands
	}
	body := append([]string{top, ""}, lines...)
	body = body[:min(len(body), max(h-2, 0))]
	for i, l := range body {
		body[i] = ansi.Truncate(l, inner, "…")
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).
		Padding(0, 1).Width(max(w-2, 0)).Height(max(h-2, 0)).Render(strings.Join(body, "\n"))
}

// row is one list line w cells wide: a marker, the text, then meta on the right; a selected row gets the gray bar.
func row(text, meta string, w int, selected, active bool) string {
	text, rest := cells(text, meta, w)
	switch {
	case selected && active:
		return barStyle.Foreground(accent).Render("▌ ") + barStyle.Bold(true).Render(text) + barStyle.Render(rest)
	case selected:
		return mutedStyle.Render("▌ ") + boldStyle.Render(text) + mutedStyle.Render(rest)
	}
	return "  " + textStyle.Render(text) + mutedStyle.Render(rest)
}

// header is the column names over a list, in the same cells as row.
func header(text, meta string, w int) string {
	text, rest := cells(text, meta, w)
	return headStyle.Render("  " + text + rest)
}

// cells fits text after the marker, and gives the padding, then meta, then one cell before the edge.
func cells(text, meta string, w int) (string, string) {
	width := max(w-3-lipgloss.Width(meta), 1)
	text = ansi.Truncate(text, width, "…")
	return text, strings.Repeat(" ", width-lipgloss.Width(text)) + meta + " "
}

// field is one "name  value" line of a details pane.
func field(name, value string) string {
	return mutedStyle.Render(fmt.Sprintf("%-8s", name)) + " " + textStyle.Render(value)
}

// longField is a field whose value can be long with no spaces, such as a key: it breaks at w cells.
func longField(name, value string, w int) []string {
	return strings.Split(ansi.Hardwrap(field(name, value), max(w, 1), true), "\n")
}

// bar is a progress bar w cells wide: done of total in the accent, the rest in gray.
func bar(done, total int64, w int) string {
	n := int(int64(w) * min(done, total) / max(total, 1))
	return accentStyle.Render(strings.Repeat("━", n)) + lipgloss.NewStyle().Foreground(gray).Render(strings.Repeat("━", w-n))
}

// para is s wrapped to w cells, each line in style st.
func para(st lipgloss.Style, s string, w int) []string {
	lines := strings.Split(ansi.Wrap(s, max(w, 1), ""), "\n")
	for i, l := range lines {
		lines[i] = st.Render(l)
	}
	return lines
}

func note(s string, w int) []string { return para(mutedStyle, s, w) }

// keyLines is the Keys pane: one binding on each line.
func keyLines(bs []key.Binding) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = accentStyle.Render(fmt.Sprintf("%-7s", b.Help().Key)) + " " + textStyle.Render(b.Help().Desc)
	}
	return out
}

// hint renders pairs of a key and what it does, such as "enter upload · esc cancel".
func hint(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, accentStyle.Render(pairs[i])+" "+mutedStyle.Render(pairs[i+1]))
	}
	return strings.Join(parts, mutedStyle.Render(" · "))
}

// overlay draws box over the middle of base, a view w cells wide and h lines high.
func overlay(base, box string, w, h int) string {
	lines, boxLines := strings.Split(base, "\n"), strings.Split(box, "\n")
	bw := lipgloss.Width(box)
	x, y := max((w-bw)/2, 0), max((h-len(boxLines))/2, 0)
	for i, bl := range boxLines {
		if j := y + i; j < len(lines) {
			lines[j] = ansi.Truncate(lines[j], x, "") + ansi.ResetStyle + bl + ansi.TruncateLeft(lines[j], x+bw, "")
		}
	}
	return strings.Join(lines, "\n")
}

func pickerStyles() filepicker.Styles {
	s := filepicker.DefaultStyles()
	s.Cursor = accentStyle
	s.Selected = strongStyle
	s.File = textStyle
	s.Directory = boldStyle
	s.Symlink = textStyle.Italic(true)
	s.DisabledCursor, s.DisabledFile, s.DisabledSelected = mutedStyle, mutedStyle, mutedStyle
	s.Permission = mutedStyle
	s.FileSize = s.FileSize.Foreground(mid)
	s.EmptyDirectory = s.EmptyDirectory.Foreground(mid).SetString("No files in this folder.")
	return s
}
