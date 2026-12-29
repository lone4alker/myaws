package tui

import (
	"strings"

	"github.com/charmbracelet/bubbles/filepicker"
	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"myaws/internal/client"
)

// upload picks a local file with bubbles/filepicker; the browser sends it.
type upload struct {
	picker filepicker.Model
	target string // where the file goes, such as photos/2024/
	keys   keyMap
}

func newUpload(dir, target string, keys keyMap, rows int) upload {
	fp := filepicker.New()
	fp.CurrentDirectory = dir
	fp.AutoHeight = false
	fp.ShowPermissions = false
	fp.Styles = pickerStyles()
	fp.KeyMap.Back = key.NewBinding(key.WithKeys("backspace", "h", "left"), key.WithHelp("⌫ h", "parent folder"))
	fp.KeyMap.Open.SetHelp("enter", "open folder")
	fp.KeyMap.Select.SetHelp("enter", "upload the file")
	return upload{picker: fp, target: target, keys: keys}.resize(rows)
}

func (u upload) Init() tea.Cmd { return u.picker.Init() }

func (u upload) resize(rows int) upload {
	u.picker.SetHeight(max(rows-1, 1)) // one row shows the current folder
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

// lines is the list pane while a file is picked: the current folder, then its files.
func (u upload) lines() []string {
	return append([]string{faintStyle.Render(client.Printable(u.picker.CurrentDirectory))}, strings.Split(u.picker.View(), "\n")...)
}

// details is the details pane: where the file goes, and the keys of the picker.
func (u upload) details() (string, []string) {
	k := u.picker.KeyMap
	return "Upload", append([]string{field("To", u.target), ""}, keyLines([]key.Binding{k.Up, k.Down, k.Open, k.Select, k.Back, u.keys.Cancel})...)
}
