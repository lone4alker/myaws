package tui

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"

	"myaws/internal/client"
)

// service is one myaws service that the TUI can open.
type service struct{ name, title, about string }

// serviceList holds the services that the gateway runs. Only s3 exists so far.
var serviceList = []service{{
	name:  "s3",
	title: "Simple Storage Service",
	about: `Stores objects in buckets. An object is bytes and metadata under a key. A "/" in a key makes folders.`,
}}

// services is the left pane: the list of services.
type services struct {
	keys     keyMap
	endpoint string
	cur      cursor
}

func (s services) Update(msg tea.KeyMsg) services {
	s.cur, _ = s.cur.move(s.keys, msg, len(serviceList), len(serviceList))
	return s
}

func (s services) selected() service { return serviceList[s.cur.i] }

func (s services) lines(w int, active bool) []string {
	out := make([]string, len(serviceList))
	for i, sv := range serviceList {
		out[i] = row(sv.name, "", w, i == s.cur.i, active)
	}
	return out
}

// where is the footer text: the position and the name of the selected service.
func (s services) where() (string, string) {
	return fmt.Sprintf("%d/%d", s.cur.i+1, len(serviceList)), s.selected().name
}

func (s services) details(w int) (string, []string) {
	sv := s.selected()
	lines := append([]string{boldStyle.Render(sv.title), ""}, note(sv.about, w)...)
	lines = append(append(lines, ""), wrap(field("Endpoint", client.Printable(s.endpoint)), w)...)
	return sv.name, append(append(lines, ""), note("Press enter to open it.", w)...)
}
