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
// with a footer line and, at times, a dialog on top. Keys go to the top screen;
// other messages always go to the browser.
type app struct {
	services services
	browser  browser
	dialog   dialog
	upload   upload
	viewer   viewer
	opened   bool // the user opened s3
	asking   bool // the dialog is on screen
	picking  bool // the file picker fills the File field of the dialog
	viewing  bool // the viewer replaces the list
	help     bool
	focus    focus
	keys     keyMap

	width, height int
}

func newApp(ctx context.Context, c *client.Client, dir string) app {
	keys := newKeys()
	return app{services: services{keys: keys, endpoint: c.Endpoint()}, browser: newBrowser(ctx, c, dir, keys), keys: keys}
}

// Init lists the buckets at once: it tells whether the gateway runs, and s3 opens with its list ready.
func (a app) Init() tea.Cmd { return a.browser.Init() }

// rows is the number of list rows in a pane.
func (a app) rows() int { return max(a.height-1-paneTop, 1) }

func (a app) dialogWidth() int { return min(a.width-8, 76) }

func (a app) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return a.key(msg)
	case tea.WindowSizeMsg:
		a.width, a.height = msg.Width, msg.Height
		a.browser = a.browser.resize(a.rows())
		a.upload = a.upload.resize(a.rows())
		a.viewer = a.viewer.resize(a.rows())
		a.dialog = a.dialog.resize(a.dialogWidth())
		return a, nil
	case closeDialogMsg:
		a.asking = false
		return a, nil
	case openPickerMsg:
		a.picking, a.upload = true, newUpload(a.browser.dir, a.keys, a.rows())
		return a, a.upload.Init()
	case pickedMsg:
		a.picking = false
		if msg.path != "" {
			a.dialog = a.dialog.setFile(msg.path)
		}
		return a, nil
	case viewMsg:
		a.viewing, a.viewer = true, newViewer(msg, a.keys, a.rows())
	case submitMsg:
		var cmd tea.Cmd
		a.browser, cmd = a.browser.Update(msg)
		return a, func() tea.Msg { return replyMsg{cmd()} }
	case replyMsg:
		a.dialog.busy = false
		if e, failed := msg.msg.(errMsg); failed {
			a.dialog.err = client.Printable(e.err.Error())
		} else {
			a.asking = false
		}
		return a.Update(msg.msg)
	}
	var cmd, bcmd tea.Cmd
	if a.picking {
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
	case a.picking:
		a.upload, cmd = a.upload.Update(msg)
	case a.asking:
		a.dialog, cmd = a.dialog.Update(msg)
	case a.browser.confirm != nil:
		a.browser, cmd = a.browser.Update(msg)
	case key.Matches(msg, a.keys.Quit):
		return a, tea.Quit
	case key.Matches(msg, a.keys.Help):
		a.help = !a.help
	case a.viewing:
		switch {
		case key.Matches(msg, a.keys.Back):
			a.viewing = false
		case key.Matches(msg, a.keys.Download):
			a.browser, cmd = a.browser.Update(msg)
		default:
			a.viewer = a.viewer.Update(msg)
		}
	case key.Matches(msg, a.keys.Refresh):
		a.browser, cmd = a.browser.Update(msg)
	case key.Matches(msg, a.keys.Switch):
		if a.opened && a.focus == onServices {
			a.focus = onList
		} else {
			a.focus = onServices
		}
	case a.dialog.busy && key.Matches(msg, a.keys.Upload, a.keys.NewBucket):
		a.asking = true // its request still runs: show that dialog again, not a new one
	case key.Matches(msg, a.keys.Upload) && a.browser.bucket == "":
		a.browser.setStatus(info, "open a bucket to upload a file into it") // an object lives in a bucket
	case key.Matches(msg, a.keys.Upload):
		a.focus = onList
		a.asking, a.dialog = true, newUploadDialog(a.browser.bucket+"/"+a.browser.prefix, a.browser.dir, a.keys, a.dialogWidth())
	case key.Matches(msg, a.keys.NewBucket):
		a.opened, a.focus = true, onList
		a.asking, a.dialog = true, newBucketDialog(a.keys, a.dialogWidth())
	case a.focus == onServices && key.Matches(msg, a.keys.Open):
		a.opened, a.focus = true, onList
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
	details := rest * 3 / 8
	if rest < 80 {
		details = 0
	}
	return servicesWidth, rest - details, details
}

func (a app) View() string {
	if a.width < minWidth || a.height < minHeight {
		return lipgloss.Place(a.width, a.height, lipgloss.Center, lipgloss.Center,
			textStyle.Render(fmt.Sprintf("Make the terminal larger: %d×%d or more.", minWidth, minHeight)))
	}
	view := lipgloss.JoinVertical(lipgloss.Left, lipgloss.JoinHorizontal(lipgloss.Top, a.panes()...), a.footer())
	if a.asking && !a.picking {
		return overlay(view, a.dialog.View(), a.width, a.height)
	}
	return view
}

func (a app) panes() []string {
	h := a.height - 1
	sw, lw, dw := a.widths()
	onLeft := a.focus == onServices
	keys := keyLines(a.keys.help())

	var title string
	var lines []string
	switch {
	case a.picking:
		title, lines = "Pick a file to upload", a.upload.lines()
	case dw == 0 && a.help:
		title, lines = "Keys", keys
	case a.viewing:
		title, lines = a.viewer.name, a.viewer.view()
	case a.opened:
		title, lines = a.browser.title(), a.browser.lines(lw-paneChrome, !onLeft)
	default:
		title, lines = a.services.details(lw - paneChrome)
	}
	panes := []string{pane("Services", "", a.services.lines(sw-paneChrome, onLeft), sw, h, onLeft),
		pane(title, a.commands(), lines, lw, h, !onLeft)}
	if dw == 0 {
		return panes
	}
	switch {
	case a.picking:
		title, lines = a.upload.details()
	case a.help || !a.opened:
		title, lines = "Keys", keys
	case onLeft:
		title, lines = a.services.details(dw - paneChrome)
	default:
		title, lines = a.browser.details(dw - paneChrome)
	}
	return append(panes, pane(title, "", lines, dw, h, false))
}

// commands are the keys for what the list pane shows, for its title line.
func (a app) commands() string {
	switch {
	case a.viewing:
		return hint("d", "download")
	case !a.opened || a.picking:
		return ""
	case a.browser.bucket == "":
		return hint("n", "new bucket", "x", "delete")
	}
	return hint("u", "upload", "d", "download", "x", "delete")
}

// footer is one line: the selected row, or "no connection", on the left; the status and the commands on the right.
func (a app) footer() string {
	b := a.browser
	if b.confirm != nil {
		ask := errStyle.Bold(true).Render(" " + b.status)
		return ansi.Truncate(ask+"   "+hint("y", "delete", "n", "keep"), a.width, "…")
	}
	pos, name := b.where()
	keys := hint("enter", "open", "⌫", "back", "r", "refresh", "?", "keys", "q", "quit")
	switch {
	case a.picking:
		pos, name, keys = "pick", client.Printable(a.upload.picker.CurrentDirectory), hint("esc", "back")
	case a.asking:
		keys = hint("esc", "cancel")
	case a.viewing:
		pos, name = a.viewer.where()
		keys = hint("esc", "back", "?", "keys", "q", "quit")
	case a.focus == onServices:
		pos, name = a.services.where()
		keys = hint("enter", "open", "r", "refresh", "?", "keys", "q", "quit")
	}
	style := map[statusKind]lipgloss.Style{info: mutedStyle, ok: accentStyle, bad: errStyle}[b.kind]
	status, left := cmp.Or(b.status, "Ready"), strongStyle.Render(" "+pos+"  "+name)
	if b.offline {
		status, left = b.status, errStyle.Bold(true).Render(" ✗ no connection")+mutedStyle.Render(" · go run ./cmd/gateway")
	}
	right := style.Render(status) + "   " + keys + " "
	left = ansi.Truncate(left, max(a.width-lipgloss.Width(right)-1, 0), "…")
	gap := max(a.width-lipgloss.Width(left)-lipgloss.Width(right), 0)
	return ansi.Truncate(left+strings.Repeat(" ", gap)+right, a.width, "…")
}
