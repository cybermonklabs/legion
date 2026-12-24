//go:build natslive

package service_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/testwait"
)

// errOwedRefused is the stored-time seam's refusal of every owed read on the replica that sets it.
var errOwedRefused = errors.New("the test refuses every owed read of this replica")

// Each test hook a replica's options carry reaches its partition through service.Run: the end
// reader's (MarksTestHooks.Ends), the marks store's writes' (MarksTestHooks.Writes), the wrap of the
// retire-end hook (MarksTestHooks.WrapRetireEnd), and through LagReadHooks both INFRA-8633's
// stored-time seam and a mark seam: that replica's ReadOwedNow is refused from its acquisition on,
// and its BeforeMarkDecision fires for the owner's mark, while the next replica, whose options set
// none, answers ReadOwedNow.
func TestMarksTestHooksReachEachPartition(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, 1, fanouttest.Options{})
	marked, retiring := w.sessionIn(t, "ses_testhooks_marked", 0), w.sessionIn(t, "ses_testhooks_retiring", 0)
	c := w.owned(t, marked, ctxN(1), 1)
	r := w.owned(t, retiring, ctxN(1), 1)

	var pulls, decided, wrapped atomic.Int64
	writes := fanouttest.NewMarkHooks()
	hold := writes.HoldRecordWrite(marked)
	caller := newTurnCaller()
	opts := w.marksOptions("replica-a")
	opts.HoldHooks.Turn = caller.turn
	opts.LagReadHooks = scan.MarksHooks{
		BeforeOwedInfo:     func(context.Context, uint32) (*bus.StreamStatus, error) { return nil, errOwedRefused },
		BeforeMarkDecision: func(sid string) { decided.Add(1) },
	}
	opts.Marks.TestHooks = &service.MarksTestHooks{
		Writes: writes.Hooks(),
		WrapRetireEnd: func(next service.RetireEndFunc) service.RetireEndFunc {
			return func(ctx context.Context, sid string) (bool, error) {
				wrapped.Add(1)
				return next(ctx, sid)
			}
		},
	}
	opts.Marks.TestHooks.Ends.BeforePull = func(uint32) { pulls.Add(1) }
	first := w.run(t, 0, opts, nil)
	w.awaitGate(t, first, caller)
	w.awaitRegistered(t, c)
	w.awaitRegistered(t, r)

	if read, ok := caller.current().LastOwedRead(); ok {
		t.Errorf("the hooked replica's owed read answered %+v from its acquisition, want every read refused", read)
	}
	caller.call(t, func(ctx context.Context, p *scan.Partition) {
		if _, err := p.ReadOwedNow(ctx); !errors.Is(err, errOwedRefused) {
			t.Errorf("the hooked replica's ReadOwedNow answered %v, want the stored-time seam's refusal", err)
		}
	})
	testwait.Until(t, "the end reader's hook to run before a pull", func() (int64, bool) {
		n := pulls.Load()
		return n, n > 0
	})
	w.mark(t, marked, 1, 1)
	testwait.Receive(t, "the marks store's write hook to hold the mark's record put", hold.Held())
	if n := decided.Load(); n == 0 {
		t.Errorf("BeforeMarkDecision ran %d times before the mark's record put, want the mark's decision", n)
	}
	hold.Release()
	w.awaitRecord(t, marked, 1)

	r.Retire()
	testwait.Until(t, "the wrapped retire-end hook to run once the heads view holds the retirement", func() (int64, bool) {
		caller.call(t, func(ctx context.Context, p *scan.Partition) {
			if _, err := p.Retire(ctx, retiring); err != nil {
				t.Fatalf("the retire step of %s: %v", retiring, err)
			}
		})
		n := wrapped.Load()
		return n, n > 0
	})
	first.drain(t)

	next := newTurnCaller()
	plain := w.marksOptions("replica-b")
	plain.HoldHooks.Turn = next.turn
	second := w.run(t, 0, plain, nil)
	w.awaitGate(t, second, next)
	next.call(t, func(ctx context.Context, p *scan.Partition) {
		if _, err := p.ReadOwedNow(ctx); err != nil {
			t.Errorf("the replica with no hook set answered ReadOwedNow %v, want an answer", err)
		}
	})
}
