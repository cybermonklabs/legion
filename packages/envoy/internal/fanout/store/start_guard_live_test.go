//go:build natslive

package store_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The start guard probes the mark rows' grants by fan-out's leader STREAM.INFO of
// KV_envoy_session_marks, which only those rows import, and sends it only while
// ENVOY_FANOUT_MARKS is on: off, its run ends at once having sent nothing, and its series reads 0.
// On, with only that import withheld (each probe refused at the proxy as the server refuses a
// request no import carries), the probe is refused, marks stay off and the series reads 1; once the
// import is granted, the guard's retry, backed off from one second up to one minute, turns marks on
// within a minute and the series reads 0.
func TestTheStartGuardRefusesUntilItsProbeAnswers(t *testing.T) {
	w := startWorldOf(t, fanouttest.Options{Marks: true})
	conn, _, proxy := w.fanout(t, 0)
	client := &bus.Client{Conn: conn}
	probe := "$JS.API.STREAM.INFO.KV_" + native.MarksBucket
	proxy.TakeSubjects(t)
	run := func(t *testing.T, guard *store.StartGuard) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { guard.Run(ctx); close(done) }()
		t.Cleanup(func() {
			cancel()
			testwait.Receive(t, "the start guard's run to end", done)
		})
	}

	off := store.NewStartGuard(client, false, clock.Real(), slog.Default())
	off.Run(testnats.Context(t))
	if slices.Contains(proxy.TakeSubjects(t), probe) {
		t.Errorf("with ENVOY_FANOUT_MARKS off the guard sent its probe %s", probe)
	}
	if off.Answered() || off.Refusing() != 0 {
		t.Errorf("with ENVOY_FANOUT_MARKS off the guard reads answered %t, series %d; want false and 0", off.Answered(), off.Refusing())
	}

	refused := proxy.RefuseRequests(probe, "")
	on := store.NewStartGuard(client, true, clock.Real(), slog.Default())
	run(t, on)
	testwait.Until(t, "the guard's probe, refused", func() (int, bool) {
		n := refused.Requests()
		return n, n >= 2
	})
	if on.Answered() || on.Refusing() != 1 {
		t.Errorf("with the probe's import withheld the guard reads answered %t, series %d; want false and 1", on.Answered(), on.Refusing())
	}
	refused.Release()
	granted := time.Now()
	testwait.Until(t, "the guard's retry once the import is granted", func() (bool, bool) {
		answered := on.Answered()
		return answered, answered
	})
	if took := time.Since(granted); took > time.Minute {
		t.Errorf("the guard's retry turned marks on %s after the grant, want within a minute", took)
	}
	if on.Refusing() != 0 {
		t.Errorf("once the probe answered the guard's series reads %d, want 0", on.Refusing())
	}
}
