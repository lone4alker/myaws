package tui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	textcursor "github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"myaws/internal/client"
)

type dialogKind int

const (
	uploadDialog dialogKind = iota
	bucketDialog
)

// dialog is a popup that asks for text: a file and where it goes, or the name of a new bucket.
type dialog struct {
	kind   dialogKind
	dir    string // a relative file path starts here
	labels []string
	inputs []textinput.Model
	focus  int
	err    string
	busy   bool // the request is on its way
	width  int
	keys   keyMap
}

func newInput(value, placeholder string) textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = placeholder
	in.TextStyle = textStyle
	in.PlaceholderStyle = lipgloss.NewStyle().Foreground(gray)
	in.Cursor.Style = accentStyle
	in.Cursor.SetMode(textcursor.CursorStatic) // no blink, so no timer messages
	in.SetValue(value)
	return in
}

// newUploadDialog asks for a file, and for the bucket and key that it goes to, starting at dest.
func newUploadDialog(dest, dir string, keys keyMap, width int) dialog {
	d := dialog{kind: uploadDialog, dir: dir, keys: keys, labels: []string{"File", "To"},
		inputs: []textinput.Model{newInput("", filepath.Join(dir, "file.txt")), newInput(dest, "bucket/folder/")}}
	return d.focusOn(0).resize(width)
}

func newBucketDialog(keys keyMap, width int) dialog {
	d := dialog{kind: bucketDialog, keys: keys, labels: []string{"Name"}, inputs: []textinput.Model{newInput("", "my-bucket")}}
	return d.focusOn(0).resize(width)
}

func (d dialog) focusOn(i int) dialog {
	d.inputs[d.focus].Blur()
	d.focus = i
	d.inputs[i].Focus()
	return d
}

func (d dialog) resize(width int) dialog {
	d.width = width
	for i := range d.inputs {
		d.inputs[i].Width = max(width-12, 1) // the border, the padding, the label and the cursor
	}
	return d
}

func (d dialog) setFile(path string) dialog {
	d.inputs[0].SetValue(path)
	d.inputs[0].CursorEnd()
	return d
}

func (d dialog) Update(msg tea.Msg) (dialog, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		switch {
		case key.Matches(k, d.keys.Cancel):
			return d, func() tea.Msg { return closeDialogMsg{} }
		case d.busy:
			return d, nil // wait for the reply
		case key.Matches(k, d.keys.NextField):
			return d.focusOn((d.focus + 1) % len(d.inputs)), nil
		case key.Matches(k, d.keys.Browse) && d.kind == uploadDialog:
			return d, func() tea.Msg { return openPickerMsg{} }
		case key.Matches(k, d.keys.Submit):
			s, err := d.submit()
			if err != nil {
				d.err = err.Error()
				return d, nil
			}
			d.busy, d.err = true, ""
			return d, func() tea.Msg { return s }
		}
	}
	var cmd tea.Cmd
	d.inputs[d.focus], cmd = d.inputs[d.focus].Update(msg)
	return d, cmd
}

// submit checks the fields and turns them into a request.
// A "To" that ends in "/" gets the name of the file, as cp does.
func (d dialog) submit() (submitMsg, error) {
	if d.kind == bucketDialog {
		name := strings.TrimSpace(d.inputs[0].Value())
		if name == "" {
			return submitMsg{}, errors.New("type a name for the bucket")
		}
		return submitMsg{kind: bucketDialog, bucket: name}, nil
	}
	file := strings.Trim(strings.TrimSpace(d.inputs[0].Value()), `"'`) // a dropped file comes in quotes
	if file == "" {
		return submitMsg{}, errors.New("type the path of a file, or press ctrl+o to pick one")
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(d.dir, file)
	}
	bucket, key, _ := strings.Cut(strings.TrimSpace(d.inputs[1].Value()), "/")
	if bucket == "" {
		return submitMsg{}, errors.New("type where the file goes, such as photos/2024/")
	}
	if key == "" || strings.HasSuffix(key, "/") {
		key += filepath.Base(file)
	}
	return submitMsg{uploadDialog, file, bucket, key}, nil
}

func (d dialog) View() string {
	inner := max(d.width-4, 1)
	title, hints := "Upload a file", hint("enter", "upload", "tab", "next field", "ctrl+o", "pick a file", "esc", "cancel")
	if d.kind == bucketDialog {
		title, hints = "New bucket", hint("enter", "create", "esc", "cancel")
	}
	lines := []string{strongStyle.Render(title), ""}
	for i, in := range d.inputs {
		label := mutedStyle
		if i == d.focus {
			label = accentStyle
		}
		lines = append(lines, label.Render(fmt.Sprintf("%-5s", d.labels[i]))+"  "+in.View())
	}
	if d.kind == bucketDialog {
		lines = append(append(lines, ""), note("Use 3 to 63 lowercase letters, digits, dots and hyphens.", inner)...)
	} else if s, err := d.submit(); err == nil {
		lines = append(lines, "", ansi.Truncate(mutedStyle.Render("→ ")+textStyle.Render(client.Printable(s.bucket+"/"+s.key)), inner, "…"))
	}
	switch {
	case d.busy:
		lines = append(lines, "", mutedStyle.Render("Sending…"))
	case d.err != "":
		lines = append(append(lines, ""), para(errStyle, "✗ "+d.err, inner)...)
	}
	lines = append(lines, "", hints)
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).
		Padding(0, 1).Width(max(d.width-2, 0)).Render(strings.Join(lines, "\n"))
}
