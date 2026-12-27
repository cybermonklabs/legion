//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
