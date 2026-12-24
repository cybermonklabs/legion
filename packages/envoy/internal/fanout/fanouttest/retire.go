package fanouttest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testwait"
)

// RetireStep stands in for the partition side of the move back's retire step on one owner: each
// Retire takes scan.Partition.Retire on the owner's goroutine at its next turn, which publishes the
// session's retirement requests and, once the heads view holds them retired, calls the retire-end
// hook, which RetireStep routes to that owner's scan.Partition.RetireEnd. Its Retire is
// service.MoveOps' Retire for a session of that partition.
type RetireStep struct {
	calls chan func(context.Context, *scan.Partition)

	mu    sync.Mutex
	owner *scan.Partition
}

// NewRetireStep is the retire step of the owner cfg configures: it sets cfg's turn hook, beside
// one cfg already holds, and its retire-end hook.
func NewRetireStep(cfg *scan.Config) *RetireStep {
	r := &RetireStep{calls: make(chan func(context.Context, *scan.Partition))}
	turn := cfg.HoldHooks.Turn
	cfg.HoldHooks.Turn = func(ctx context.Context, partition uint32, p *scan.Partition) {
		if turn != nil {
			turn(ctx, partition, p)
		}
		r.turn(ctx, p)
	}
	cfg.RetireEnd = r.end
	return r
}

func (r *RetireStep) turn(ctx context.Context, p *scan.Partition) {
	r.mu.Lock()
	r.owner = p
	r.mu.Unlock()
	for {
		select {
		case call := <-r.calls:
			call(ctx, p)
		default:
			return
		}
	}
}

// end is the retire-end hook: the hook's body on the owner whose turn calls it.
func (r *RetireStep) end(ctx context.Context, sid string) (bool, error) {
	r.mu.Lock()
	owner := r.owner
	r.mu.Unlock()
	return owner.RetireEnd(ctx, sid)
}

// Call runs f on the owner's goroutine at its next turn and waits until it returns.
func (r *RetireStep) Call(t testing.TB, f func(ctx context.Context, p *scan.Partition)) {
	t.Helper()
	done := make(chan struct{})
	select {
	case r.calls <- func(ctx context.Context, p *scan.Partition) { defer close(done); f(ctx, p) }:
	case <-testwait.Context(t).Done():
		t.Fatalf("no turn of the owner took the test's call")
	}
	testwait.Receive(t, "the owner's goroutine to take the test's call", done)
}

// Retire takes one retire step of session sid at the owner's next turn and answers what
// scan.Partition.Retire answers, or ctx's error where ctx ends first.
func (r *RetireStep) Retire(ctx context.Context, sid string) (bool, error) {
	type result struct {
		done bool
		err  error
	}
	out := make(chan result, 1)
	call := func(ctx context.Context, p *scan.Partition) {
		done, err := p.Retire(ctx, sid)
		out <- result{done, err}
	}
	select {
	case r.calls <- call:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	select {
	case res := <-out:
		return res.done, res.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// AwaitDone takes retire steps of session sid until one answers done, as the move tool sends retire
// again after each not_done.
func (r *RetireStep) AwaitDone(t testing.TB, what, sid string) {
	t.Helper()
	testwait.Until(t, what+": retire of "+sid+" to answer done", func() (bool, bool) {
		done, err := r.Retire(testwait.Context(t), sid)
		if err != nil {
			t.Fatalf("%s: the retire step of %s: %v", what, sid, err)
		}
		return done, done
	})
}

// RequireNotDone takes retire steps of session sid for d and fails the test where one answers done.
func (r *RetireStep) RequireNotDone(t testing.TB, what, sid string, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		done, err := r.Retire(testwait.Context(t), sid)
		if err != nil {
			t.Fatalf("%s: the retire step of %s: %v", what, sid, err)
		}
		if done {
			t.Fatalf("%s: retire of %s answered done, want not done", what, sid)
		}
	}
}
