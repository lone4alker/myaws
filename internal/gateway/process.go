package gateway

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Build compiles myaws/cmd/<name>d into dir. Exec runs that binary, not
// "go run", because killing "go run" leaves its child running.
func Build(ctx context.Context, dir, name string) error {
	out, err := exec.CommandContext(ctx, "go", "build", "-o", dir, "myaws/cmd/"+name+"d").CombinedOutput()
	if err != nil {
		return fmt.Errorf("building service %s: %w\n%s", name, err, out)
	}
	return nil
}

// Exec returns a StartFunc that runs dir/<name>d, as Build made it, on a free
// loopback port.
func Exec(dir string) StartFunc {
	return func(ctx context.Context, name string) (string, func(), error) {
		addr, err := freeAddr()
		if err != nil {
			return "", nil, err
		}
		cmd := exec.Command(filepath.Join(dir, name+"d"), "-addr", addr)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			return "", nil, fmt.Errorf("starting %sd: %w", name, err)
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
}

// freeAddr returns a loopback address where nothing listens now.
// shortcut: another program can take the port before the service binds it; hand the listener to the service if that happens.
func freeAddr() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("finding a free port: %w", err)
	}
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
