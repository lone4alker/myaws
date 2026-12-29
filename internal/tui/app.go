// Package tui is the terminal UI of myaws: go run ./cmd/myaws tui
package tui

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"myaws/internal/client"
)

// Run shows the TUI until the user quits. Downloads go to the current folder.
func Run(ctx context.Context, c *client.Client) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(newApp(ctx, c, dir), tea.WithAltScreen(), tea.WithContext(ctx)).Run()
	return err
}

type focus int

const (
	onServices focus = iota
	onList
)

// app lays out the panes: Services, then the list of the open service, then Details,
// with a footer line. Keys go to the focused pane; other messages go to the browser.
type app struct {
	services  services
	browser   browser
	upload    upload
	opened    bool // the user opened s3, so the browser has a list
	uploading bool
	help      bool
	focus     focus
	keys      keyMap

	width, height int
}

func newApp(ctx context.Context, c *client.Client, dir string) app {
	keys := newKeys()
	return app{services: services{keys: keys, endpoint: c.Endpoint()}, browser: newBrowser(ctx, c, dir, keys), keys: keys}
}

func (a app) Init() tea.Cmd { return nil }

// rows is the number of list rows in a pane.
func (a app) rows() int { return max(a.height-1-paneTop, 1) }

func (a app) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return a.key(msg)
	case tea.WindowSizeMsg:
		a.width, a.height = msg.Width, msg.Height
		a.browser = a.browser.resize(a.rows())
		a.upload = a.upload.resize(a.rows())
		return a, nil
	case openUploadMsg:
		a.uploading = true
		a.upload = newUpload(a.browser.dir, client.Printable(a.browser.bucket+"/"+a.browser.prefix), a.keys, a.rows())
		return a, a.upload.Init()
	case pickedMsg:
		a.uploading = false
	}
	var cmd, bcmd tea.Cmd
	if a.uploading {
		a.upload, cmd = a.upload.Update(msg)
	}
	a.browser, bcmd = a.browser.Update(msg)
	return a, tea.Batch(cmd, bcmd)
}

func (a app) key(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch {
	case key.Matches(msg, a.keys.ForceQuit):
		return a, tea.Quit
	case a.uploading:
		a.upload, cmd = a.upload.Update(msg)
	case a.browser.confirm != nil:
		a.browser, cmd = a.browser.Update(msg)
	case key.Matches(msg, a.keys.Quit):
		return a, tea.Quit
	case key.Matches(msg, a.keys.Help):
		a.help = !a.help
	case key.Matches(msg, a.keys.Switch):
		if a.opened && a.focus == onServices {
			a.focus = onList
		} else {
			a.focus = onServices
		}
	case a.focus == onServices && key.Matches(msg, a.keys.Open):
		a.focus = onList
		if !a.opened {
			a.opened = true
			cmd = a.browser.Init()
		}
	case a.focus == onServices:
		a.services = a.services.Update(msg)
	case key.Matches(msg, a.keys.Back) && a.browser.bucket == "":
		a.focus = onServices
	default:
		a.browser, cmd = a.browser.Update(msg)
	}
	return a, cmd
}

// widths splits the window into the Services, list and Details panes.
// Details is 0 when the window is too narrow for it.
func (a app) widths() (int, int, int) {
	rest := a.width - servicesWidth
	details := rest * 2 / 5
	if rest < 70 {
		details = 0
	}
	return servicesWidth, rest - details, details
}

func (a app) View() string {
	if a.width < minWidth || a.height < minHeight {
		return lipgloss.Place(a.width, a.height, lipgloss.Center, lipgloss.Center,
			fmt.Sprintf("Make the terminal larger: %d×%d or more.", minWidth, minHeight))
	}
	h := a.height - 1
	sw, lw, dw := a.widths()
	onLeft := a.focus == onServices && !a.uploading
	keys := keyLines(a.keys.help())

	var title string
	var lines []string
	switch {
	case a.uploading:
		title, lines = "Upload to "+a.upload.target, a.upload.lines()
	case dw == 0 && a.help:
		title, lines = "Keys", keys
	case a.opened:
		title, lines = a.browser.title(), a.browser.lines(lw-paneChrome, !onLeft)
	default:
		title, lines = a.services.details(lw - paneChrome)
	}
	panes := []string{pane("Services", a.services.lines(sw-paneChrome, onLeft), sw, h, onLeft), pane(title, lines, lw, h, !onLeft)}

	if dw > 0 {
		switch {
		case a.uploading:
			title, lines = a.upload.details()
		case a.help || !a.opened:
			title, lines = "Keys", keys
		case onLeft:
			title, lines = a.services.details(dw - paneChrome)
		default:
			title, lines = a.browser.details(dw - paneChrome)
		}
		panes = append(panes, pane(title, lines, dw, h, false))
	}
	return lipgloss.JoinVertical(lipgloss.Left, lipgloss.JoinHorizontal(lipgloss.Top, panes...), a.footer())
}

// footer is one line: the selected row on the left, the status and the main keys on the right.
func (a app) footer() string {
	b := a.browser
	if b.confirm != nil {
		ask := errStyle.Bold(true).Render(" " + b.status)
		return ansi.Truncate(ask+"   "+accentStyle.Render("y")+" delete · "+accentStyle.Render("n")+" keep", a.width, "…")
	}
	pos, name := b.where()
	hint := "? keys · q quit"
	switch {
	case a.uploading:
		pos, name, hint = "upload", client.Printable(a.upload.picker.CurrentDirectory), "esc cancel"
	case a.focus == onServices:
		pos, name = a.services.where()
	}
	style := map[statusKind]lipgloss.Style{info: faintStyle, ok: accentStyle, bad: errStyle}[b.kind]
	right := style.Render(cmp.Or(b.status, "Ready")) + "  " + faintStyle.Render(hint) + " "
	left := strongStyle.Render(ansi.Truncate(" "+pos+"  "+name, max(a.width-lipgloss.Width(right)-1, 0), "…"))
	gap := max(a.width-lipgloss.Width(left)-lipgloss.Width(right), 0)
	return ansi.Truncate(left+strings.Repeat(" ", gap)+right, a.width, "…")
}
