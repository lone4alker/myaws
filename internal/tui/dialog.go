package tui

import (
	"errors"
	"fmt"
	"path"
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
	copyDialog
)

// dialog is a popup that asks for text: where a file or a copy goes, or the name of a new bucket.
type dialog struct {
	kind       dialogKind
	dir        string // a relative file path starts here
	srcBucket  string // the object that a copy dialog copies
	srcKey     string
	srcVersion string    // its version; "" is the latest
	exists     existsErr // after a 412: the next enter replaces this object, if it is still the same
	labels     []string
	inputs     []textinput.Model
	focus      int
	err        string
	busy       bool     // the request is on its way
	progress   progress // how far the upload is, while busy
	width      int
	keys       keyMap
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
	d := dialog{kind: uploadDialog, dir: dir, keys: keys, labels: []string{"File", "To", "Type", "Meta"},
		inputs: []textinput.Model{newInput("", filepath.Join(dir, "file.txt")), newInput(dest, "bucket/folder/"),
			newInput("", "from the file extension"), newInput("", "color=blue, team=docs")}}
	return d.focusOn(0).resize(width)
}

// newCopyDialog asks where a copy of bucket/key goes, and for a new type and metadata; To starts at the source.
func newCopyDialog(bucket, key, version string, keys keyMap, width int) dialog {
	d := dialog{kind: copyDialog, srcBucket: bucket, srcKey: key, srcVersion: version, keys: keys, labels: []string{"To", "Type", "Meta"},
		inputs: []textinput.Model{newInput(bucket+"/"+key, "bucket/folder/"),
			newInput("", "the type of the source"), newInput("", "color=blue, team=docs")}}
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
		case key.Matches(k, d.keys.PrevField):
			return d.focusOn((d.focus + len(d.inputs) - 1) % len(d.inputs)), nil
		case key.Matches(k, d.keys.Browse) && d.kind == uploadDialog:
			return d, func() tea.Msg { return openPickerMsg{} }
		case key.Matches(k, d.keys.Submit):
			s, err := d.submit()
			if err != nil {
				d.err = err.Error()
				return d, nil
			}
			d.busy, d.err, d.progress = true, "", progress{}
			return d, func() tea.Msg { return s }
		}
	}
	var cmd tea.Cmd
	d.inputs[d.focus], cmd = d.inputs[d.focus].Update(msg)
	return d, cmd
}

// submit turns the fields into a request; a "To" that ends in "/" gets the file or source name, as cp does.
func (d dialog) submit() (submitMsg, error) {
	if d.kind == bucketDialog {
		name := strings.TrimSpace(d.inputs[0].Value())
		if name == "" {
			return submitMsg{}, errors.New("type a name for the bucket")
		}
		return submitMsg{kind: bucketDialog, bucket: name}, nil
	}
	s := submitMsg{kind: d.kind, srcBucket: d.srcBucket, srcKey: d.srcKey, srcVersion: d.srcVersion}
	to, name := d.inputs[0].Value(), path.Base(d.srcKey)
	if d.kind == uploadDialog {
		s.file = strings.Trim(strings.TrimSpace(d.inputs[0].Value()), `"'`) // a dropped file comes in quotes
		if s.file == "" {
			return submitMsg{}, errors.New("type the path of a file, or press ctrl+o to pick one")
		}
		if !filepath.IsAbs(s.file) {
			s.file = filepath.Join(d.dir, s.file)
		}
		to, name = d.inputs[1].Value(), filepath.Base(s.file)
	}
	s.bucket, s.key, _ = strings.Cut(strings.TrimSpace(to), "/")
	if s.bucket == "" {
		return submitMsg{}, errors.New("type where it goes, such as photos/2024/")
	}
	if s.key == "" || strings.HasSuffix(s.key, "/") {
		s.key += name
	}
	typ, meta := d.inputs[len(d.inputs)-2], d.inputs[len(d.inputs)-1] // the last two fields of upload and copy
	var err error
	if s.opts.Meta, err = parseMeta(meta.Value()); err != nil {
		return submitMsg{}, err
	}
	s.opts.Type = strings.TrimSpace(typ.Value())
	s.replace = s.opts.Type != "" || len(s.opts.Meta) > 0
	if d.exists.target == s.bucket+"/"+s.key {
		s.opts.IfMatch = d.exists.etag
	} else {
		s.opts.IfNoneMatch = true
	}
	return s, nil
}

// failed shows err in the dialog; only a 412 lets the next enter replace the object.
func (d dialog) failed(err error) dialog {
	d.exists, _ = errors.AsType[existsErr](err)
	d.err = brief(err)
	return d
}

// parseMeta reads "name=value, name=value", as the --meta flag of the CLI does.
func parseMeta(s string) (map[string]string, error) {
	meta := map[string]string{}
	for kv := range strings.SplitSeq(s, ",") {
		if strings.TrimSpace(kv) == "" {
			continue
		}
		name, v, ok := strings.Cut(kv, "=")
		if name = strings.TrimSpace(name); !ok || name == "" {
			return nil, errors.New("type the metadata as name=value, such as color=blue")
		}
		meta[name] = strings.TrimSpace(v)
	}
	return meta, nil
}

func (d dialog) View() string {
	inner := max(d.width-4, 1)
	title, hints := "Upload a file", hint("enter", "upload", "tab", "next field", "ctrl+o", "pick a file", "esc", "cancel")
	switch d.kind {
	case bucketDialog:
		title, hints = "New bucket", hint("enter", "create", "esc", "cancel")
	case copyDialog:
		title, hints = "Copy an object", hint("enter", "copy", "esc", "cancel")
	}
	lines := []string{strongStyle.Render(title), ""}
	if d.kind == copyDialog {
		src := d.srcBucket + "/" + d.srcKey
		if d.srcVersion != "" {
			src += " · version " + d.srcVersion // a copy onto its own key restores this version
		}
		from := mutedStyle.Render(fmt.Sprintf("%-5s  ", "From")) + textStyle.Render(client.Printable(src))
		lines = append(lines, ansi.Truncate(from, inner, "…"))
	}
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
	if d.kind == copyDialog {
		lines = append(append(lines, ""), note("Empty Type and Meta keep those of the source. A value in either one replaces both.", inner)...)
	}
	switch {
	case d.busy && d.progress.total > 0:
		p := d.progress
		lines = append(lines, "", bar(p.sent, p.total, inner),
			mutedStyle.Render(fmt.Sprintf("Sending… %d%% · %s of %s", p.percent(), humanSize(p.sent), humanSize(p.total))))
	case d.busy:
		lines = append(lines, "", mutedStyle.Render("Sending…"))
	case d.err != "":
		lines = append(append(lines, ""), para(errStyle, "✗ "+d.err, inner)...)
	}
	lines = append(lines, "", hints)
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).
		Padding(0, 1).Width(max(d.width-2, 0)).Render(strings.Join(lines, "\n"))
}
