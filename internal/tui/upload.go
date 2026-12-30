package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/filepicker"
	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"myaws/internal/client"
)

// upload picks a local file with bubbles/filepicker, for the File field of the upload dialog.
type upload struct {
	picker filepicker.Model
	keys   keyMap
}

func newUpload(dir string, keys keyMap, rows int) upload {
	fp := filepicker.New()
	fp.CurrentDirectory = dir
	fp.AutoHeight = false
	fp.ShowPermissions = false
	fp.Styles = pickerStyles()
	fp.KeyMap.Back = key.NewBinding(key.WithKeys("backspace", "h", "left"), key.WithHelp("backspace h", "parent folder"))
	fp.KeyMap.Open.SetHelp("enter", "open folder")
	fp.KeyMap.Select.SetHelp("enter", "pick the file")
	return upload{picker: fp, keys: keys}.resize(rows)
}

func (u upload) Init() tea.Cmd { return u.picker.Init() }

func (u upload) resize(rows int) upload {
	u.picker.SetHeight(max(rows-2, 1)) // two rows show the current folder and the column names
	return u
}

func (u upload) Update(msg tea.Msg) (upload, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok && key.Matches(k, u.keys.Cancel) {
		return u, pick("")
	}
	var cmd tea.Cmd
	u.picker, cmd = u.picker.Update(msg)
	if ok, path := u.picker.DidSelectFile(msg); ok {
		return u, pick(path)
	}
	return u, cmd
}

func pick(path string) tea.Cmd { return func() tea.Msg { return pickedMsg{path} } }

// lines is the list pane while a file is picked: the current folder, the column names, then its files.
func (u upload) lines() []string {
	names := headStyle.Render(fmt.Sprintf(" %*s %s", u.picker.Styles.FileSize.GetWidth(), "Size", "Name")) // in the cells of the picker
	return append([]string{mutedStyle.Render(client.Printable(u.picker.CurrentDirectory)), names}, strings.Split(u.picker.View(), "\n")...)
}

// details is the details pane: the keys of the picker.
func (u upload) details() (string, []string) {
	k := u.picker.KeyMap
	return "Pick a file", keyLines([]key.Binding{k.Up, k.Down, k.Open, k.Select, k.Back, u.keys.Cancel})
}
