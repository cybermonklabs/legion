package serviceboot

import (
	"context"
	"os"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"syscall"
	"testing"
)

// TestServiceBootQueuedSignalsChild is the program of
// TestTwoQueuedSignalsEndTheProcessBeforeItsContextIsCancelled: it sends itself SIGTERM and then
// SIGINT while SignalContext's goroutine cannot run, so both are queued before it reads the first.
// It exits 3 the moment its context is cancelled, so a cancellation before the process ends shows
// in its exit status. It prints nothing.
func TestServiceBootQueuedSignalsChild(t *testing.T) {
	// Not parallel: this process's SignalContext owns SIGINT and SIGTERM, and it sets GOMAXPROCS
	// (runtime.GOMAXPROCS) for the whole process.
	if os.Getenv(signalChild) != "queued" {
		t.Skip("subprocess helper")
	}
	// A collection's stop of the world between the two signals could hand a processor to
	// os/signal's delivery or to SignalContext's goroutine.
	debug.SetGCPercent(-1)
	runtime.GOMAXPROCS(2)
	// tgkill sends each signal to this thread, which runs Go's handler for it before the call
	// returns, and the thread is the only one this goroutine runs on.
	runtime.LockOSThread()
	ctx, stop := SignalContext(context.Background())
	defer stop()
	// This goroutine holds one processor and the spinner the other, so no other goroutine runs
	// until this one blocks: os/signal hands neither signal on, and SignalContext's goroutine reads
	// neither, before both have been sent. The spinner also sees a cancellation as it happens, and
	// exits before the helper could.
	var spinning atomic.Bool
	go func() {
		spinning.Store(true)
		for {
			select {
			case <-ctx.Done():
				syscall.Exit(3)
			default:
			}
		}
	}()
	for !spinning.Load() {
	}
	pid, tid := syscall.Getpid(), syscall.Gettid()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		if err := syscall.Tgkill(pid, tid, sig); err != nil {
			t.Fatalf("send this thread %v: %v", sig, err)
		}
	}
	<-make(chan struct{})
}

// Two signals queued before SignalContext reads the first end the process with exit status 1
// before its context is cancelled: the program never sees a cancellation it would start a drain
// on, and the second signal is not swallowed.
func TestTwoQueuedSignalsEndTheProcessBeforeItsContextIsCancelled(t *testing.T) {
	t.Parallel()
	child := startSignalChild(t, "TestServiceBootQueuedSignalsChild", "queued")
	status, err := child.exit(t, "the queued signals to end the child")
	var printed []string
	for line := range child.lines {
		printed = append(printed, line)
	}
	if status.Signaled() || status.ExitStatus() != 1 || len(printed) != 0 {
		t.Fatalf("the child ended with %v and printed %q; want exit status 1 (3 is a cancelled context) and no line; stderr: %s", err, printed, child.stderr)
	}
}
