// Package dutytest runs a woken loop (duty.WokenLoop) as duty.RunWoken runs it, under a test that
// takes each wait the loop is about to make and holds the loop there until the test lets it go on,
// and takes a hold as a build from before holds named builds does (TakeHoldAsAnEarlierBuild).
// It is an ordinary package rather than a _test.go file because Go cannot share test-only code
// across packages.
package dutytest

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Wait is one report of a woken loop's Waiting (duty.WokenLoop.Waiting): the moment its one timer
// is armed for, with OK true, or OK false for a rest, in which it holds no timer and waits for a
// wake alone; and how many passes the loop had run before it.
type Wait struct {
	At     time.Time
	OK     bool
	Passes int64
}

// Loop is a woken loop a test runs (RunWoken), and the parts of the run that differ between tests.
type Loop struct {
	// Name is the loop as the run's failures name it, such as "the loop".
	Name string
	// Build makes the loop, of the run's own context.
	Build func(ctx context.Context) duty.WokenLoop
	// Within is the context duty.RunWoken runs the loop under, made of the run's own; nil runs it
	// under the run's own.
	Within func(ctx context.Context) context.Context
	// Register registers the end of the run, which stops the loop and waits for it to return, to
	// run when the test ends: testcleanup.Add in a package whose tests register every cleanup
	// through it (testcleanup's guard), so the harness itself names no Cleanup method.
	Register func(end func())
}

// Run is a run of a woken loop that counts its passes and reports each wait it is about to make,
// where the loop stays until the test lets it go on (Release, Next): so the test reads what the
// loop did after each pass, and the loop does nothing while the test reads.
type Run struct {
	name   string
	waits  chan Wait
	resume chan struct{}
	held   bool
	passes atomic.Int64
}

// RunWoken runs the loop loop.Build makes, of the run's own context, as duty.RunWoken runs every
// loop, with its passes counted and each wait reported (Run), until the test ends, and waits for
// it to return before the test's own cleanups go on.
func RunWoken(t testing.TB, loop Loop) *Run {
	t.Helper()
	run := &Run{name: loop.Name, waits: make(chan Wait), resume: make(chan struct{})}
	ctx, stop := context.WithCancel(context.Background())
	woken := loop.Build(ctx)
	pass := woken.Pass
	woken.Pass = func(ctx context.Context) time.Time {
		run.passes.Add(1)
		return pass(ctx)
	}
	woken.Waiting = func(at time.Time, ok bool) {
		select {
		case run.waits <- Wait{At: at, OK: ok, Passes: run.passes.Load()}:
		case <-ctx.Done():
			return
		}
		select {
		case <-run.resume:
		case <-ctx.Done():
		}
	}
	within := loop.Within
	if within == nil {
		within = func(ctx context.Context) context.Context { return ctx }
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty.RunWoken(within(ctx), woken)
	}()
	loop.Register(func() {
		stop()
		testwait.Receive(t, run.name+" to return", done)
	})
	return run
}

// Release lets the loop go on from the wait the test took last, if the loop is held there.
func (r *Run) Release(t testing.TB) {
	t.Helper()
	if r.held {
		testwait.Returns(t, r.name+" to go on from its last wait", func() { r.resume <- struct{}{} })
		r.held = false
	}
}

// Next lets the loop go on from the wait the test took last, and is its next report: the loop
// stays at that wait until the test's next call, or the test's end.
func (r *Run) Next(t testing.TB, what string) Wait {
	t.Helper()
	r.Release(t)
	r.held = true
	return testwait.Receive(t, what, r.waits)
}
