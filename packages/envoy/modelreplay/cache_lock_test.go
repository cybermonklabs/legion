package modelreplay

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

type lockWaitTB struct {
	*failingTB
	ctx     context.Context
	waiting chan struct{}
}

func (t *lockWaitTB) Context() context.Context { return t.ctx }
func (t *lockWaitTB) Logf(format string, args ...any) {
	if strings.Contains(fmt.Sprintf(format, args...), "waiting for trace cache lock") {
		select {
		case t.waiting <- struct{}{}:
		default:
		}
	}
}

// Not parallel: the cache location is a process-wide test input.
func TestCacheLockWaitHonoursCancellation(t *testing.T) {
	binary, count, _ := fakeQuint(t)
	q := QuintRunner{root: cacheRoot(t), binary: binary, home: t.TempDir()}
	cache := t.TempDir()
	t.Setenv(TraceCacheEnv, cache)
	key, err := q.traceKey(t, cacheOpts)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cache, key+".lock")
	holder, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	original, err := holder.Stat()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		_ = syscall.Flock(int(holder.Fd()), syscall.LOCK_UN)
		_ = holder.Close()
		// A negative-control failure has spent Receive's margin. Finish the released
		// worker inside that cleanup margin, before TempDir removes its files.
		testwait.Eventually(t, "cache waiter exits after cleanup releases its holder", func() bool { return completed(done) })
	})
	tb := &lockWaitTB{failingTB: &failingTB{t: t}, ctx: ctx, waiting: make(chan struct{}, 1)}
	go func() {
		defer close(done)
		q.Run(tb, cacheOpts)
	}()
	testwait.Receive(t, "cache waiter reaches held lock", tb.waiting)
	cancel()
	testwait.Receive(t, "cancelled cache waiter returns while its holder remains locked", done)
	if !strings.Contains(tb.failed, context.Canceled.Error()) {
		t.Fatalf("cancelled lock wait reported %q", tb.failed)
	}
	probe, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != syscall.EWOULDBLOCK {
		_ = syscall.Flock(int(probe.Fd()), syscall.LOCK_UN)
		t.Fatalf("the original holder no longer owns the lock: %v", err)
	}
	if runs(t, count) != 0 {
		t.Fatal("a cancelled waiter ran the generator")
	}
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	q.Run(t, cacheOpts)
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(original, after) || runs(t, count) != 1 {
		t.Fatalf("lock file changed or the next caller failed: stat=%v runs=%d", err, runs(t, count))
	}
}

func completed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}
