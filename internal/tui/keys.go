package tui

import "github.com/charmbracelet/bubbles/key"

// keyMap holds the bindings of all panes. A disabled binding matches no key,
// and the Keys pane does not show it.
type keyMap struct {
	Up, Down, PageUp, PageDown, Top, Bottom key.Binding
	Open, Back, Switch, Refresh             key.Binding
	Upload, Download, Delete                key.Binding
	Help, Quit, ForceQuit, Yes, No, Cancel  key.Binding
}

func newKeys() keyMap {
	return keyMap{
		Up:        key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑ k", "up")),
		Down:      key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓ j", "down")),
		PageUp:    key.NewBinding(key.WithKeys("pgup", "ctrl+u"), key.WithHelp("pgup", "page up")),
		PageDown:  key.NewBinding(key.WithKeys("pgdown", "ctrl+d"), key.WithHelp("pgdn", "page down")),
		Top:       key.NewBinding(key.WithKeys("home", "g"), key.WithHelp("g", "first")),
		Bottom:    key.NewBinding(key.WithKeys("end", "G"), key.WithHelp("G", "last")),
		Open:      key.NewBinding(key.WithKeys("enter", "l", "right"), key.WithHelp("enter", "open, or load details")),
		Back:      key.NewBinding(key.WithKeys("backspace", "h", "left", "esc"), key.WithHelp("⌫ esc", "back")),
		Switch:    key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "services ↔ list")),
		Refresh:   key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh")),
		Upload:    key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "upload a file here")),
		Download:  key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "download")),
		Delete:    key.NewBinding(key.WithKeys("x", "delete"), key.WithHelp("x", "delete")),
		Help:      key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "keys")),
		Quit:      key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit")),
		ForceQuit: key.NewBinding(key.WithKeys("ctrl+c")),
		Yes:       key.NewBinding(key.WithKeys("y"), key.WithHelp("y", "delete")),
		No:        key.NewBinding(key.WithKeys("n", "esc"), key.WithHelp("n", "keep")),
		Cancel:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
	}
}

// help is the order of the Keys pane.
func (k keyMap) help() []key.Binding {
	return []key.Binding{k.Up, k.Down, k.PageUp, k.PageDown, k.Top, k.Bottom, k.Open, k.Back, k.Switch,
		k.Upload, k.Download, k.Delete, k.Refresh, k.Help, k.Quit}
}
