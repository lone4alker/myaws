package tui

import (
	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
)

// cursor is the selected row of a list and the first row on screen.
type cursor struct{ i, top int }

// move handles a movement key in a list of n rows, with h rows on screen.
func (c cursor) move(k keyMap, msg tea.KeyMsg, n, h int) (cursor, bool) {
	switch {
	case key.Matches(msg, k.Up):
		c.i--
	case key.Matches(msg, k.Down):
		c.i++
	case key.Matches(msg, k.PageUp):
		c.i -= h
	case key.Matches(msg, k.PageDown):
		c.i += h
	case key.Matches(msg, k.Top):
		c.i = 0
	case key.Matches(msg, k.Bottom):
		c.i = n - 1
	default:
		return c, false
	}
	return c.fit(n, h), true
}

// fit keeps the selected row in the list and on screen, with no blank rows under the list.
func (c cursor) fit(n, h int) cursor {
	h = max(h, 1)
	c.i = max(min(c.i, n-1), 0)
	c.top = max(min(c.top, c.i, n-h), c.i-h+1, 0)
	return c
}
