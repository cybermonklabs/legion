//go:build !race

package xidwindowtest

import (
	"context"
	"io"
	"runtime/trace"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoppedMeasureLeavesTheNextItsOwnTrace(t *testing.T) {
	RequireXidGapJudgment(t)
	testcleanup.Add(t, trace.Stop)
	database := openEmpty(t)
	tracer := NewXidTracer()
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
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
	testwait.Receive(t, "Measure to stop with its operation", measured)
	if got := stopping.stop(); got != stopWord {
		t.Fatalf("the measured operation stopped with %q, want %q", got, stopWord)
	}
	if tracer.recording.Load() {
		t.Error("the tracer is still recording after its operation stopped Measure")
	}

	report := tracer.Measure(t, traced.Pool, func() { transaction(t, false) })
	AssertXidWindows(t, report, XidWindowOf(2, "the forced xid and its COMMIT"))
	for i, gap := range report.Windows[0].Gaps {
		if !gap.Traced {
			t.Errorf("the gap after statement %d of the next Measure's window was not read off its own execution trace", i)
		}
	}
}

func TestAMeasureUnderGoTestTraceSaysSo(t *testing.T) {
	RequireXidGapJudgment(t)
	tracer := NewXidTracer()
	if err := trace.Start(io.Discard); err != nil {
		t.Fatalf("start a trace as go test -trace does: %v", err)
	}
	testcleanup.Add(t, trace.Stop)
	ran := false
	stopping := &stoppingTB{TB: t}
	measured := make(chan struct{})
	go func() {
		defer close(measured)
		tracer.Measure(stopping, nil, func() { ran = true })
	}()
	testwait.Receive(t, "Measure to stop before its operation", measured)
	if got := stopping.stop(); !strings.Contains(got, "go test -trace") {
		t.Fatalf("Measure under a running trace stopped with %q, want a stop that names go test -trace", got)
	}
	if ran {
		t.Error("Measure ran its operation under a trace it could not take its own beside")
	}
}
