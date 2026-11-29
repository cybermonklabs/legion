package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A measured operation may stop its test: the docs package's runRigTransactionDoing calls
// t.Fatalf on a transaction's error, inside the window. That exit runs only Measure's deferred
// calls, so the capture must end on that path too: the poller stopped and the tracer no longer
// recording, so the next Measure in the process judges its own statements alone. The stopped
// operation runs on a goroutine of its own under a testing.TB whose Fatalf stops that goroutine as
// a test's does (stoppingTB), so this test watches the stop without failing. It reads no clock.
func TestAStoppedMeasureEndsItsCapture(t *testing.T) {
	// Not parallel: it measures with the xid window rig, which fails a test that called
	// t.Parallel (requireMeasuredAlone).
	database := Open(t)
	tracer := NewXidTracer()
	traced := &store.Store{Pool: Traced(t, database.Pool, tracer, nil)}
	const stopWord = "the operation stops its test inside its window"
	transaction := func(tb testing.TB, stop bool) {
		ctx := MarkXid(context.Background())
		tx, err := traced.Pool.Begin(ctx)
		if err != nil {
			tb.Fatalf("begin the transaction: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, "select pg_current_xact_id()"); err != nil {
			tb.Fatalf("take a transaction id: %v", err)
		}
		if stop {
			tb.Fatalf(stopWord)
		}
		if err := tx.Commit(ctx); err != nil {
			tb.Fatalf("commit the transaction: %v", err)
		}
	}

	stopping := &stoppingTB{TB: t}
	measured := make(chan struct{})
	go func() {
		defer close(measured)
		tracer.Measure(stopping, traced.Pool, func() { transaction(stopping, true) })
	}()
	<-measured
	if got := stopping.stop(); got != stopWord {
		t.Fatalf("the measured operation stopped with %q, want %q", got, stopWord)
	}
	if tracer.recording.Load() {
		t.Error("the tracer is still recording after its operation stopped Measure")
	}

	report := tracer.Measure(t, traced.Pool, func() { transaction(t, false) })
	AssertXidWindows(t, report, XidWindowOf(2, "the forced xid and its COMMIT"))
	if len(report.Windows) != 1 || len(report.Unjudged) != 0 {
		t.Fatalf("the next Measure judged %d windows and left %d transactions unjudged, want its own one transaction alone",
			len(report.Windows), len(report.Unjudged))
	}
}
