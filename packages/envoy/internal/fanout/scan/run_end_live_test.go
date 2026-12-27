//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A read after a possible writer hold that has no answer decides nothing: the owner reads again a
// retry interval later, and its run goes on. Partition 1's owner runs, and the proxy loses the
// answers to two of its STREAM.INFO requests of ENVOY_CONTROL, which each turn's reads after a hold
// make (readControl), each past the storage connection's request wait. The run has not ended, and
// the owner copies a source stored once the answers come back.
func TestAReadAfterAHoldWithNoAnswerIsReadAgainAndTheRunGoesOn(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unanswered", 1)
	w.register(t, sid, ctxN(1), alpha)
	conn, proxy := w.rig.ConnectFanout(t, 0)
	p, err := activatePartition(testnats.Context(t), conn, w.pinnedThrough(t, proxy, w.config("replica-a")), 1)
	if err != nil {
		t.Fatalf("activate partition 1: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		p.Close()
	})
	w.awaitMarker(t, sid, ctxN(1))

	lost := proxy.LoseAnswers(fanouttest.StreamInfo(topology.ControlStream), "", 2, 0)
	testwait.Until(t, "two answers to the owner's reads of "+topology.ControlStream+" to be lost", func() (int, bool) {
		select {
		case <-lost.Lost():
			return lost.Requests(), true
		case err := <-done:
			done <- err
			t.Fatalf("partition 1's run ended with %v while its reads of %s had no answer", err, topology.ControlStream)
		default:
		}
		return lost.Requests(), false
	})
	src := w.directMail(t, sid)
	testwait.Until(t, "partition 1 to copy the source stored once the answers came back", func() ([]uint64, bool) {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("partition 1's run ended with %v after its reads of %s had no answer", err, topology.ControlStream)
		default:
		}
		got := w.copiedSources(t, sid, ctxN(1))
		return got, slices.Contains(got, src)
	})
}

// An owner whose run ends with an error that stopped nothing stops (scan.Partition.Abandon): it
// renews its liveness no more, so the key ages out and another replica takes the partition within
// 15 s of the run's end. Replica A acquires and activates partition 0 and runs it before its Start,
// so the run ends at once, and A's partition is not closed, as a caller that leaves an ended run
// behind leaves it; replica B's arm runs beside it.
func TestAnOwnerWhoseRunEndsWithAnErrorStopsAndAnotherReplicaTakesThePartition(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	conn, proxy := w.rig.ConnectFanout(t, 0)
	acquisition, err := scan.Contend(testnats.Context(t), conn, w.pinnedThrough(t, proxy, w.config("replica-a")), 0)
	if err != nil {
		t.Fatalf("contend for partition 0 as replica-a: %v", err)
	}
	for _, step := range []func(context.Context) error{acquisition.TakeOwnerKey, acquisition.InstallCopyFence, acquisition.InstallMailboxFence, acquisition.InstallControlFence} {
		if err := step(testnats.Context(t)); err != nil {
			t.Fatalf("acquire partition 0 as replica-a: %v", err)
		}
	}
	a, err := acquisition.Activate(testnats.Context(t))
	if err != nil {
		t.Fatalf("activate partition 0 as replica-a: %v", err)
	}
	t.Cleanup(a.Close)
	b := w.startArm(t, 1, w.config("replica-b"))

	err = a.Run(context.Background())
	ended := time.Now()
	if err == nil || errors.Is(err, store.ErrAbandoned) {
		t.Fatalf("A's run before its Start ended with %v, want an error that stopped nothing", err)
	}
	if !errors.Is(a.Err(), store.ErrAbandoned) {
		t.Errorf("A's owner after its run ended with %v: %v, want its stop with store.ErrAbandoned", err, a.Err())
	}
	taken := testwait.Holds(time.Until(ended.Add(15*time.Second)), 100*time.Millisecond, func() bool {
		return slices.Contains(b.Owned(), 0)
	})
	if !taken {
		t.Fatalf("replica B did not take partition 0 within 15 s of A's run's end")
	}
	t.Logf("replica B took partition 0 %v after A's run ended", time.Since(ended))
}

// A pass of partition 0 that outlives its run touches none of the state of the partition's steps:
// its own goroutine runs the authority writer's pass alone, and the partition's goroutine takes the
// pass's answer (scan.Partition.Run). The first pass is held at its read of the project's
// visibility, which a read bound of an hour keeps from ending by itself. The owner stops, and then
// the run's ctx ends, so the run hands back its deliveries at its end, and the pass, once Close cuts
// it, takes nothing. The run's wait for the held pass can end only with its ctx, and the pass is
// cut only once the run has returned. The test reads both goroutines from their stacks, which
// orders neither after the other, so the race detector reports any state both touch. It needs the
// detector, which the target scan_pass_race_test gives it.
func TestAPassThatOutlivesItsRunTouchesNoStateOfThePartition(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	conn, proxy := w.rig.ConnectFanout(t, 0)
	visibility := newHeldVisibility()
	cfg := w.config("replica-a")
	cfg.Authority.ReadTimeout, cfg.Authority.Visibility = time.Hour, visibility
	p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0: %v", err)
	}
	t.Cleanup(p.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ids, done := make(chan uint64, 1), make(chan error, 1)
	go func() {
		ids <- goroutinetest.ID()
		done <- p.Run(ctx)
	}()
	run := <-ids
	testwait.Receive(t, "the first pass's read of the project's visibility to be held", visibility.held)
	p.Abandon(testnats.Context(t), errors.New("the test stops the owner"))
	cancel()
	testwait.Until(t, "the run to return", func() (string, bool) {
		trace, live := goroutinetest.Trace(run)
		return trace, !live
	})
	p.Close()
	pass := fmt.Sprintf("scan.(*Partition).runPass in goroutine %d\n", run)
	testwait.Until(t, "the cut pass to end", func() ([]uint64, bool) {
		live := goroutinetest.Running(pass)
		return live, len(live) == 0
	})
	if err := <-done; !errors.Is(err, store.ErrAbandoned) {
		t.Fatalf("the run ended with %v, want the owner's stop for store.ErrAbandoned", err)
	}
}

// The answer of a pass of partition 0 that outlives its run is taken on the partition's goroutine
// as the answer of a pass within the run is (scan.Partition.Run). Each row holds partition 0's first
// pass at its read of the project's visibility, which a read bound of an hour keeps from ending by
// itself, and ends the run's ctx while the read is held.
//
// Where the pass then stores nothing, ENVOY_NOTIFICATIONS refusing its index record once the run
// has ended, the next run takes that answer before its first step and holds control: it stores no
// marker of the registration it decides, nor commits a checkpoint past it, until a pass stores.
// Passes come an hour apart, so no pass of the next run's own takes the answer for it.
//
// Where a drain's bound has ended while the pass is under way, the owner having stopped, the drain
// cuts the pass and answers the owner's stop; without the cut it would wait for the held read.
func TestAPassThatOutlivesItsRunIsTakenOnThePartitionsGoroutine(t *testing.T) {
	t.Run("the next run holds control after a pass that stored nothing", func(t *testing.T) {
		w := startWorld(t, 1, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_held_control", 0)
		registration := w.register(t, sid, ctxN(1))
		conn, proxy := w.rig.ConnectFanout(t, 0)
		visibility := newHeldVisibility()
		cfg := w.config("replica-a")
		cfg.Authority.PassEvery, cfg.Authority.ReadTimeout, cfg.Authority.Visibility = time.Hour, time.Hour, visibility
		p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
		if err != nil {
			t.Fatalf("activate partition 0: %v", err)
		}
		t.Cleanup(p.Close)
		endFirst := runOwner(t, p, "the first run")
		testwait.Receive(t, "the first pass's read of the project's visibility to be held", visibility.held)
		endFirst()
		restore := fanouttest.LimitNotificationsMessageSize(t, w.ops, 1)
		visibility.release()

		endNext := runOwner(t, p, "the next run")
		w.awaitTaken(t, registration)
		if got := w.markers(t, sid, ctxN(1)); len(got) != 0 {
			t.Fatalf("the next run stored the markers %q after the pass that stored nothing, want none until a pass stores", got)
		}
		w.requireCheckpointBelow(t, "while the pass that stored nothing holds control", registration)
		endNext()

		restore()
		if err := p.Pass(testnats.Context(t)); err != nil {
			t.Fatalf("partition 0's pass once the limit is restored: %v", err)
		}
		endLast := runOwner(t, p, "the last run")
		w.awaitMarker(t, sid, ctxN(1))
		endLast()
	})

	t.Run("a drain whose bound has ended cuts the held pass", func(t *testing.T) {
		w := startWorld(t, 1, fanouttest.Options{})
		conn, proxy := w.rig.ConnectFanout(t, 0)
		visibility := newHeldVisibility()
		cfg := w.config("replica-a")
		cfg.Authority.ReadTimeout, cfg.Authority.Visibility = time.Hour, visibility
		p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
		if err != nil {
			t.Fatalf("activate partition 0: %v", err)
		}
		t.Cleanup(p.Close)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- p.Run(ctx) }()
		testwait.Receive(t, "the first pass's read of the project's visibility to be held", visibility.held)
		p.Abandon(testnats.Context(t), errors.New("the test stops the owner"))
		cancel()
		if err := testwait.Receive(t, "the run to end", done); !errors.Is(err, store.ErrAbandoned) {
			t.Fatalf("the run ended with %v, want the owner's stop for store.ErrAbandoned", err)
		}
		bound, end := context.WithCancel(context.Background())
		end()
		drained := make(chan error, 1)
		go func() { drained <- p.Drain(bound) }()
		if err := testwait.Receive(t, "the drain whose bound has ended to cut the held pass and return", drained); !errors.Is(err, store.ErrAbandoned) {
			t.Fatalf("the drain whose bound had ended answered %v, want the owner's stop for store.ErrAbandoned", err)
		}
	})
}

// runOwner runs p until the end it returns, which fails the test unless the run ends with its ctx.
func runOwner(t *testing.T, p *scan.Partition, what string) (end func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	return func() {
		t.Helper()
		cancel()
		if err := testwait.Receive(t, what+" to end", done); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s ended with %v, want its ctx's end", what, err)
		}
	}
}

// heldVisibility reads each project private, as privateProjects does, once released; until then it
// holds each read, as a Dispatch that does not answer, until the read's ctx ends. held is closed at
// the first read.
type heldVisibility struct {
	held, released chan struct{}
	heldOnce       sync.Once
}

func newHeldVisibility() *heldVisibility {
	return &heldVisibility{held: make(chan struct{}), released: make(chan struct{})}
}

func (v *heldVisibility) release() { close(v.released) }

func (v *heldVisibility) Visibility(ctx context.Context, _ string) (protocol.ProjectVisibility, error) {
	v.heldOnce.Do(func() { close(v.held) })
	select {
	case <-v.released:
		return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
	case <-ctx.Done():
		return protocol.ProjectVisibility{}, ctx.Err()
	}
}
