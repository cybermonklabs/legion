package dutytest

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

type Wait struct {
	At     time.Time
	OK     bool
	Passes int64
}

type Loop struct {
	Name     string
	Build    func(ctx context.Context) duty.WokenLoop
	Within   func(ctx context.Context) context.Context
	Register func(end func())
}

type Run struct {
	name   string
	waits  chan Wait
	resume chan struct{}
	held   bool
	passes atomic.Int64
}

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

func (r *Run) Release(t testing.TB) {
	t.Helper()
	if r.held {
		testwait.Returns(t, r.name+" to go on from its last wait", func() { r.resume <- struct{}{} })
		r.held = false
	}
}

func (r *Run) Next(t testing.TB, what string) Wait {
	t.Helper()
	r.Release(t)
	r.held = true
	return testwait.Receive(t, what, r.waits)
}
