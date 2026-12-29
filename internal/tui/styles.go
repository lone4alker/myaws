package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/filepicker"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Text keeps the terminal's own colors, and no background is painted.
// The one accent marks the active pane, the selection and the keys.
var (
	accent = lipgloss.Color("#F2572B")
	danger = lipgloss.Color("1") // ANSI red, so the terminal theme sets it
	rule   = lipgloss.Color("8") // ANSI gray, for the borders of inactive panes

	accentStyle = lipgloss.NewStyle().Foreground(accent)
	strongStyle = accentStyle.Bold(true)
	boldStyle   = lipgloss.NewStyle().Bold(true)
	faintStyle  = lipgloss.NewStyle().Faint(true)
	errStyle    = lipgloss.NewStyle().Foreground(danger)
)

const (
	servicesWidth       = 20
	minWidth, minHeight = 60, 12
	paneChrome          = 4 // the two borders and one cell of padding on each side
	paneTop             = 4 // the two borders, the title and the blank line under it
)

// pane draws a w×h box with rounded borders: a bold title, a blank line, then lines.
// The active pane has its border and title in the accent.
func pane(title string, lines []string, w, h int, active bool) string {
	inner := max(w-paneChrome, 0)
	border, head := rule, boldStyle
	if active {
		border, head = accent, strongStyle
	}
	body := append([]string{head.Render(ansi.Truncate(title, inner, "…")), ""}, lines...)
	body = body[:min(len(body), max(h-2, 0))]
	for i, l := range body {
		body[i] = ansi.Truncate(l, inner, "…")
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(border).
		Padding(0, 1).Width(max(w-2, 0)).Height(max(h-2, 0)).Render(strings.Join(body, "\n"))
}

// row is one list line of width w: a marker, the text, then meta on the right.
// The marker ▌ is in the accent when the row is selected and its pane is active.
func row(text, meta string, w int, selected, active bool) string {
	width := max(w-2-lipgloss.Width(meta), 1)
	text = ansi.Truncate(text, width, "…")
	pad := strings.Repeat(" ", width-lipgloss.Width(text))
	marker, style := "  ", lipgloss.NewStyle()
	switch {
	case selected && active:
		marker, style = accentStyle.Render("▌ "), strongStyle
	case selected:
		marker, style = faintStyle.Render("▌ "), boldStyle
	}
	return marker + style.Render(text) + pad + faintStyle.Render(meta)
}

// field is one "name  value" line of a details pane.
func field(name, value string) string {
	return faintStyle.Render(fmt.Sprintf("%-8s", name)) + " " + value
}

// note is faint text, wrapped to w cells.
func note(s string, w int) []string {
	lines := wrap(s, w)
	for i, l := range lines {
		lines[i] = faintStyle.Render(l)
	}
	return lines
}

func wrap(s string, w int) []string { return strings.Split(ansi.Wrap(s, max(w, 1), ""), "\n") }

// keyLines is the Keys pane: one binding on each line.
func keyLines(bs []key.Binding) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = accentStyle.Render(fmt.Sprintf("%-7s", b.Help().Key)) + " " + b.Help().Desc
	}
	return out
}

func pickerStyles() filepicker.Styles {
	s := filepicker.DefaultStyles()
	s.Cursor = accentStyle
	s.Selected = strongStyle
	s.Directory = boldStyle
	s.Symlink = lipgloss.NewStyle().Italic(true)
	s.DisabledCursor, s.DisabledFile, s.DisabledSelected = faintStyle, faintStyle, faintStyle
	s.Permission = faintStyle
	s.FileSize = s.FileSize.UnsetForeground().Faint(true)
	s.EmptyDirectory = s.EmptyDirectory.UnsetForeground().Faint(true).SetString("No files in this folder.")
	return s
}
