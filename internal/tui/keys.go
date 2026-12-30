package tui

import "github.com/charmbracelet/bubbles/key"

// keyMap holds the bindings of all panes and dialogs.
type keyMap struct {
	Up, Down, PageUp, PageDown, Top, Bottom key.Binding
	Open, Back, Switch, Refresh             key.Binding
	Upload, Download, Copy, Delete          key.Binding
	NewBucket, Versions, Versioning         key.Binding
	Help, Quit, ForceQuit, Yes, Cancel      key.Binding
	Submit, NextField, PrevField, Browse    key.Binding
}

func newKeys() keyMap {
	return keyMap{
		Up:         key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑ k", "up")),
		Down:       key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓ j", "down")),
		PageUp:     key.NewBinding(key.WithKeys("pgup", "ctrl+u"), key.WithHelp("pgup", "page up")),
		PageDown:   key.NewBinding(key.WithKeys("pgdown", "ctrl+d"), key.WithHelp("pgdn", "page down")),
		Top:        key.NewBinding(key.WithKeys("home", "g"), key.WithHelp("g", "first")),
		Bottom:     key.NewBinding(key.WithKeys("end", "G"), key.WithHelp("G", "last")),
		Open:       key.NewBinding(key.WithKeys("enter", "l", "right"), key.WithHelp("enter", "open")),
		Back:       key.NewBinding(key.WithKeys("backspace", "h", "left", "esc"), key.WithHelp("esc backspace", "back")),
		Switch:     key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "services ↔ list")),
		Refresh:    key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh")),
		Upload:     key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "upload a file")),
		Download:   key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "download")),
		Copy:       key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "copy")),
		Delete:     key.NewBinding(key.WithKeys("x", "delete"), key.WithHelp("x", "delete")),
		NewBucket:  key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "new bucket")),
		Versions:   key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "show versions")),
		Versioning: key.NewBinding(key.WithKeys("V"), key.WithHelp("V", "versioning on/off")),
		Help:       key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "keys")),
		Quit:       key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit")),
		ForceQuit:  key.NewBinding(key.WithKeys("ctrl+c")),
		Yes:        key.NewBinding(key.WithKeys("y")),
		Cancel:     key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
		Submit:     key.NewBinding(key.WithKeys("enter")),
		NextField:  key.NewBinding(key.WithKeys("tab", "down")),
		PrevField:  key.NewBinding(key.WithKeys("shift+tab", "up")),
		Browse:     key.NewBinding(key.WithKeys("ctrl+o")),
	}
}

// help is the order of the Keys pane.
func (k keyMap) help() []key.Binding {
	return []key.Binding{k.Up, k.Down, k.PageUp, k.PageDown, k.Top, k.Bottom, k.Open, k.Back, k.Switch,
		k.Upload, k.Download, k.Copy, k.NewBucket, k.Delete, k.Versions, k.Versioning, k.Refresh, k.Help, k.Quit}
}
