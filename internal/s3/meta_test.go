package s3

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestUpdatesTakeTurns(t *testing.T) {
	m := meta{path: filepath.Join(t.TempDir(), "meta.db"), timeout: 5 * time.Second}
	const n = 10
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			errs <- m.update(t.Context(), func(tx *bolt.Tx) error {
				return tx.Bucket(tableBuckets).Put([]byte{byte(i)}, []byte("x"))
			})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var got int
	if err := m.view(t.Context(), func(tx *bolt.Tx) error {
		got = tx.Bucket(tableBuckets).Stats().KeyN
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got != n {
		t.Fatalf("got %d rows, want %d", got, n)
	}
}

func TestLockTimeoutIsSlowDown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meta.db")
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := meta{path: path, timeout: 50 * time.Millisecond}
	if err := m.view(t.Context(), func(*bolt.Tx) error { return nil }); err != errSlowDown {
		t.Fatalf("got %v, want SlowDown", err)
	}
}

func TestPanicReleasesLock(t *testing.T) {
	m := meta{path: filepath.Join(t.TempDir(), "meta.db"), timeout: 50 * time.Millisecond}
	for name, run := range map[string]func(context.Context, func(*bolt.Tx) error) error{"view": m.view, "update": m.update} {
		t.Run(name, func(t *testing.T) {
			func() {
				defer func() { _ = recover() }() // as net/http does for each request
				_ = run(t.Context(), func(*bolt.Tx) error { panic("test") })
			}()
			if err := m.update(t.Context(), func(*bolt.Tx) error { return nil }); err != nil {
				t.Fatalf("after the panic: %v", err)
			}
		})
	}
}
