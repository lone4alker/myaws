package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Builds compiles each myaws/cmd/<name>d, and compiles it again when its source changes. A kill of "go run"
// leaves its child alive, so Start runs the binary itself. Each build gets a new folder: Windows cannot
// overwrite an exe that runs.
type Builds struct {
	dir string // holds one folder for each build
	log *slog.Logger

	mu   sync.Mutex // Builds owns it: it guards last, and a request waits while its service builds
	last map[string]build
}

type build struct {
	folder string   // holds <name>d
	dirs   []string // the module folder, and the source folders of the service in this module
	stamp  string   // the source files in dirs when the build started
}

// NewBuilds puts the builds in dir.
func NewBuilds(dir string, log *slog.Logger) *Builds {
	return &Builds{dir: dir, log: log, last: map[string]build{}}
}

// Build compiles <name>d if its source changed after the last build.
func (b *Builds) Build(ctx context.Context, name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, err := b.current(ctx, name)
	return err
}

// Start is a StartFunc: it runs the current build of <name>d on a free loopback port.
func (b *Builds) Start(ctx context.Context, name string) (string, func(), error) {
	addr, err := freeAddr()
	if err != nil {
		return "", nil, err
	}
	b.mu.Lock() // until the process runs, so a new build cannot remove its folder first
	folder, err := b.current(ctx, name)
	var cmd *exec.Cmd
	if err == nil {
		cmd = exec.Command(filepath.Join(folder, name+"d"), "-addr", addr)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err = cmd.Start(); err != nil {
			err = fmt.Errorf("starting %sd: %w", name, err)
		}
	}
	b.mu.Unlock()
	if err != nil {
		return "", nil, err
	}
	stop := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	if err := waitListen(ctx, addr); err != nil {
		stop()
		return "", nil, fmt.Errorf("waiting for %sd on %s: %w", name, addr, err)
	}
	return addr, stop, nil
}

// current returns the folder of an up-to-date build of <name>d. A failed build is an error, not the old binary,
// so a request never reaches code that the source no longer has. The caller holds mu.
func (b *Builds) current(ctx context.Context, name string) (string, error) {
	old, built := b.last[name]
	if built {
		if s, err := stamp(old.dirs); err == nil && s == old.stamp {
			return old.folder, nil
		}
	}
	b.log.Info("building service", "service", name)
	next, err := b.compile(ctx, name)
	if err != nil {
		return "", err
	}
	if built {
		// A process of the old build can still run, and Windows keeps its exe; main removes b.dir at the end.
		if err := os.RemoveAll(old.folder); err != nil {
			b.log.Warn("removing an old build failed", "service", name, "err", err)
		}
	}
	b.last[name] = next
	return next.folder, nil
}

// compile stamps the source before go build, so an edit during the build causes one more build.
func (b *Builds) compile(ctx context.Context, name string) (build, error) {
	pkg := "myaws/cmd/" + name + "d"
	// -e lists the folders also when a file has an error; go build then reports it.
	list := exec.CommandContext(ctx, "go", "list", "-e", "-deps", "-f", "{{with .Module}}{{if .Main}}{{println $.Dir}}{{.Dir}}{{end}}{{end}}", pkg)
	out, err := list.Output()
	if err != nil {
		return build{}, fmt.Errorf("listing the source of service %s: %w", name, err)
	}
	dirs := strings.FieldsFunc(string(out), func(r rune) bool { return r == '\n' }) // not strings.Fields: a path can have spaces
	slices.Sort(dirs)
	next := build{dirs: slices.Compact(dirs)}
	if next.stamp, err = stamp(next.dirs); err != nil {
		return build{}, fmt.Errorf("reading the source of service %s: %w", name, err)
	}
	if next.folder, err = os.MkdirTemp(b.dir, name+"d-"); err != nil {
		return build{}, fmt.Errorf("making a build folder for service %s: %w", name, err)
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-o", next.folder, pkg)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(next.folder)
		return build{}, fmt.Errorf("building service %s: %w\n%s", name, err, out)
	}
	return next, nil
}

// stamp lists the name, size and time of each source file in dirs, so an edit, a new file or a removed file changes it.
func stamp(dirs []string) (string, error) {
	var sb strings.Builder
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			return "", err
		}
		for _, e := range entries {
			name := e.Name()
			code := strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
			if e.IsDir() || !code && name != "go.mod" && name != "go.sum" {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&sb, "%s %d %d\n", filepath.Join(d, name), fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return sb.String(), nil
}

// freeAddr returns a loopback address where nothing listens now.
func freeAddr() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("finding a free port: %w", err)
	}
	// shortcut: another program can take the port before the service binds it; hand the listener over if that happens.
	return ln.Addr().String(), ln.Close()
}

// waitListen returns when addr accepts a TCP connection.
func waitListen(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var d net.Dialer
	for {
		if c, err := d.DialContext(ctx, "tcp", addr); err == nil {
			return c.Close()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
