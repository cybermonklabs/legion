package modelreplay

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type lockWaitTB struct {
	*failingTB
	ctx     context.Context
	waiting chan struct{}
}

func (t *lockWaitTB) Context() context.Context { return t.ctx }
func (t *lockWaitTB) Logf(format string, args ...any) {
	if strings.Contains(fmt.Sprintf(format, args...), lockWaitLog) {
		select {
		case t.waiting <- struct{}{}:
		default:
		}
	}
}

func TestCacheLockWaitHonoursCancellation(t *testing.T) {
	// Not parallel: the cache location is a process-wide test input (t.Setenv below).
	quint := fakeQuint(t)
	q := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: t.TempDir()}
	cache := t.TempDir()
	t.Setenv(TraceCacheEnv, cache)
	key, err := q.traceKey(t, cache, cacheOpts)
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
	tb := &lockWaitTB{failingTB: newFailingTB(t), ctx: ctx, waiting: make(chan struct{}, 1)}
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
	if runs(t, quint.count) != 0 {
		t.Fatal("a cancelled waiter ran the generator")
	}
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	cachedRun(t, q, cacheOpts, "the cache call after the holder released the lock")
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(original, after) || runs(t, quint.count) != 1 {
		t.Fatalf("lock file changed or the next caller failed: stat=%v runs=%d", err, runs(t, quint.count))
	}
}

// deadlineTB is a caller inside its own test: its context ends only once that test returns,
// which a call that waits keeps it from doing, and its test binary gives up at the moment it
// names.
type deadlineTB struct {
	*failingTB
	end time.Time
}

func (d *deadlineTB) Context() context.Context    { return context.Background() }
func (d *deadlineTB) Deadline() (time.Time, bool) { return d.end, true }

// testwaitMargin is how long before the test binary's deadline a wait gives up, read from
// testwait rather than written down a second time here.
func testwaitMargin() time.Duration {
	deadline := time.Now()
	giveUp, _ := testwait.GiveUpAt(&deadlineTB{end: deadline})
	return deadline.Sub(giveUp)
}

// A caller on the test goroutine holds a context that ends only after the test function returns,
// so its wait must end at testwait's give-up moment, naming the lock it waited for.
func TestCacheLockWaitEndsBeforeTheTestBinarysDeadline(t *testing.T) {
	// Not parallel: the cache location is a process-wide test input (t.Setenv below).
	quint := fakeQuint(t)
	q := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: t.TempDir()}
	cache := t.TempDir()
	t.Setenv(TraceCacheEnv, cache)
	key, err := q.traceKey(t, cache, cacheOpts)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cache, key+".lock")
	holder, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(holder.Fd()), syscall.LOCK_UN)
	// The holder keeps the lock for good, and this caller's own context never ends: the wait
	// ends half a second from now, where its binary's deadline stands.
	tb := &deadlineTB{failingTB: newFailingTB(t), end: time.Now().Add(testwaitMargin() + 500*time.Millisecond)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.Run(tb, cacheOpts)
	}()
	testwait.Receive(t, "the caller of a held lock whose own context cannot end", done)
	if !strings.Contains(tb.failed, "gave up waiting") || !strings.Contains(tb.failed, path) {
		t.Fatalf("a wait that reached the deadline reported %q, want it to name the held lock %s", tb.failed, path)
	}
	if runs(t, quint.count) != 0 {
		t.Fatal("a waiter that gave up ran the generator")
	}
}

// A free lock is taken even when the caller's give-up moment has passed: the bound ends a wait,
// and a call that never has to wait must not fail on it.
func TestCacheLockIsTakenWhenFreePastTheGiveUpMoment(t *testing.T) {
	t.Parallel()
	lock, err := os.OpenFile(filepath.Join(t.TempDir(), "key.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	tb := &deadlineTB{failingTB: newFailingTB(t), end: time.Now()}
	if err := lockTraceCache(tb, lock); err != nil {
		t.Fatalf("a free lock past the give-up moment was refused: %v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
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
