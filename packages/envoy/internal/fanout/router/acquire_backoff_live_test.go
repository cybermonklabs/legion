//go:build natslive

package router_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Replica A's arm takes the router and partition 0 and drains, and replica B's arm contends for
// both on a clock the test moves, waiting for each liveness round to end: a second at a time
// through the first 130 s and over the second before each attempt, ten seconds at a time otherwise.
// Right after each of B's writes of one slot's owner key, partition 0's in one row and the
// router's in the other, the operator writes the key again, as a competing writer would, so each
// attempt at that slot stores its copy-fence version and is then refused at its activation, while
// B takes the other slot at once. The attempts at the failing slot come only at 0, 1, 3, 7, 15, 25,
// … 115 and 125 s, then each 15 minutes: 16 copy-fence versions in the first 125 s, 19 in the first
// hour and 4 in the second, and B's connection reads the slot's liveness key at least once each
// round and once in each attempt. Once the key stays as B writes it, B takes the slot at its next
// attempt, at 7325 s, and the test moves the clock on until B runs both slots.
//
// Where B's liveness read finds another replica holding partition 0, B's next attempt starts at
// once rather than at its wait's end: after B fails at 0, 1, 3, 7 and 15 s, whose wait runs to 25
// s, replica C takes the partition, B's round at 16 s finds it held, C drains, and B's round at 17
// s takes the partition and copies the message stored after the drain. The row's liveness keys
// last an hour and C drains rather than crashes: B's router renews its key on the test's clock,
// which stands while C starts and drains.
//
// B's clock bounds the contexts it makes on the wall clock: an owner of the read-once arm
// subscribes to its routes with a request nats.go refuses without a deadline, which a context of
// the test's clock does not report.
func TestAFailingAcquisitionStoresCopyFenceVersionsOnlyAsItsBackoffAllows(t *testing.T) {
	for _, row := range []struct {
		name string
		slot uint32
	}{
		{"each attempt at a partition stores its copy fence and fails", 0},
		{"each attempt at the router stores its copy fence and fails", listenerwire.RouterSlot},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := startFailingAcquisitions(t, row.slot, fanouttest.Options{})
			want := []int{0, 1, 3, 7, 15, 25, 35, 45, 55, 65, 75, 85, 95, 105, 115, 125, 1025, 1925, 2825, 3725, 4625, 5525, 6425}
			rounds, reads := 0, 0
			for _, s := range roundsThrough(7325, slices.Concat(want, []int{7325})...) {
				f.round(t, s)
				rounds++
				if s > 7200 {
					if s < 7325 && len(f.attempts()) != len(want) {
						t.Fatalf("replica B attempted the slot at %v s, want no attempt before 7325 s", f.attempts())
					}
					continue
				}
				if slices.Contains(want, s) {
					f.awaitFailures(t, slices.Index(want, s)+1)
				}
				wantSoFar := slices.DeleteFunc(slices.Clone(want), func(at int) bool { return at > s })
				if got := f.failures(); !slices.Equal(got, wantSoFar) {
					t.Fatalf("by %d s replica B's failed attempts started at %v s, want %v s", s, got, wantSoFar)
				}
				switch s {
				case 125, 3600, 7200:
					stored := f.copyFenceVersions(t)
					t.Logf("by %d s replica B stored %d copy-fence versions", s, stored)
					if stored != len(wantSoFar) {
						t.Fatalf("by %d s replica B stored %d copy-fence versions, want %d", s, stored, len(wantSoFar))
					}
					reads += f.livenessReads(t)
					if reads < rounds+len(wantSoFar) {
						t.Fatalf("by %d s replica B read the slot's liveness key %d times in %d rounds, want at least %d: one each round and one in each attempt", s, reads, rounds, rounds+len(wantSoFar))
					}
				}
				if s == 7200 {
					f.failing.Store(false)
				}
			}
			f.awaitTaken(t, len(want), 7325, "replica B to take the slot at its next attempt")
			f.requireTakenAt(t, want, 7325)
			if stored := f.copyFenceVersions(t); stored != len(want)+1 {
				t.Fatalf("replica B stored %d copy-fence versions, want %d", stored, len(want)+1)
			}
		})
	}

	t.Run("another holder seen begins a new streak", func(t *testing.T) {
		t.Parallel()
		f := startFailingAcquisitions(t, 0, fanouttest.Options{LivenessAge: time.Hour})
		want := []int{0, 1, 3, 7, 15}
		for s := 0; s <= 15; s++ {
			f.round(t, s)
			if slices.Contains(want, s) {
				f.awaitFailures(t, slices.Index(want, s)+1)
			}
		}
		c, running := f.w.startArm(t, 2, f.w.config("replica-c"))
		testwait.Until(t, "replica C to take the partition", func() ([]uint32, bool) {
			owned := c.Owned()
			return owned, slices.Equal(owned, []uint32{0})
		})
		f.round(t, 16)
		f.failing.Store(false)
		running.drained(t)
		f.awaitLivenessGone(t, "replica C's liveness key to go", 0)
		src := f.w.directMail(t, f.sid)
		f.round(t, 17)
		f.awaitTaken(t, len(want), 17, "replica B to take the partition at its first round after C drained")
		f.stepUntil(t, "replica B to copy the message stored after the drain", func() bool {
			return slices.Contains(f.w.copiedSources(t, f.sid, ctxN(1)), src)
		})
		f.w.awaitCopies(t, "after replica B's takeover", f.sid, ctxN(1), src)
		f.requireTakenAt(t, want, 17)
	})
}

type failingAcquisitions struct {
	w          *world
	sid        string
	slot       uint32
	b          *router.Arm
	proxy      *testnats.Proxy
	clk        *roundClock
	start      time.Time
	logs       *logtest.Recorder
	liveness   jetstream.KeyValue
	copyFences int
	now        int
	failing    atomic.Bool

	mu      sync.Mutex
	started []int
}

func startFailingAcquisitions(t *testing.T, slot uint32, options fanouttest.Options) *failingAcquisitions {
	t.Helper()
	w := startWorld(t, 1, options)
	sid := w.sessionIn(t, "ses_backoff", 0)
	w.register(t, sid, ctxN(1), alpha)
	a, running := w.startArm(t, 0, w.config("replica-a"))
	w.awaitAll(t, a, "replica A to run the router and own the partition")
	w.awaitMarker(t, sid, ctxN(1))
	running.drained(t)
	ctx := testnats.Context(t)
	liveness, err := w.ops.JetStream(fanouttest.LivenessStream).KeyValue(ctx, topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatal(err)
	}
	state, err := w.ops.JetStream(fanouttest.StateStream).KeyValue(ctx, topology.FanoutStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	f := &failingAcquisitions{
		w: w, sid: sid, slot: slot, start: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
		logs: &logtest.Recorder{}, liveness: liveness,
	}
	f.copyFences = len(fanouttest.FenceVersions(t, w.ops.Leader(bus.Stream), bus.Stream, f.copyFence()))
	f.failing.Store(true)
	f.awaitLivenessGone(t, "replica A's liveness keys to go", 0, listenerwire.RouterSlot)
	f.clk = &roundClock{Fake: clocktest.New(f.start)}
	cfg := w.config("replica-b")
	cfg.Clock, cfg.ContendEvery, cfg.Logger = f.clk, time.Second, slog.New(f.logs)
	cfg.AfterOwnerKey = func(ctx context.Context, partition uint32) error {
		if partition != slot {
			return nil
		}
		f.mu.Lock()
		f.started = append(f.started, int(f.clk.Now().Sub(f.start)/time.Second))
		f.mu.Unlock()
		if !f.failing.Load() {
			return nil
		}
		written, err := w.ops.Leader(fanouttest.StateStream).LastBySubject(ctx, fanouttest.StateStream, fanouttest.StateSubject(store.OwnerKey(partition)))
		if err != nil {
			return fmt.Errorf("read the owner key B wrote: %w", err)
		}
		_, err = state.Put(ctx, store.OwnerKey(partition), written.Data)
		return err
	}
	conn, proxy := w.rig.ConnectFanout(t, 1)
	f.b, _ = w.startArmOn(t, conn, proxy, cfg)
	f.proxy = proxy
	return f
}

func (f *failingAcquisitions) copyFence() string {
	if f.slot == listenerwire.RouterSlot {
		return native.CopyFencePrefix + listenerwire.PartitionToken(listenerwire.RouterSlot)
	}
	return native.CopyFenceSubject(uint64(f.slot))
}

func (f *failingAcquisitions) round(t *testing.T, s int) {
	t.Helper()
	at := f.start.Add(time.Duration(s) * time.Second)
	if s > 0 {
		f.clk.Set(at)
	}
	testwait.Next(t, fmt.Sprintf("replica B's liveness round at %d s", s), &f.clk.rounds, func(round time.Time) bool { return round.Equal(at) })
}

func (f *failingAcquisitions) attempts() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.started)
}

func (f *failingAcquisitions) failures() []int {
	var started []int
	for _, record := range f.logs.Records() {
		var attempted time.Time
		partition, ofPartition := uint64(0), false
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "attempted":
				attempted = attr.Value.Time()
			case "partition":
				partition, ofPartition = attr.Value.Uint64(), true
			}
			return true
		})
		if attempted.IsZero() || ofPartition != (f.slot != listenerwire.RouterSlot) || ofPartition && partition != uint64(f.slot) {
			continue
		}
		started = append(started, int(attempted.Sub(f.start)/time.Second))
	}
	return started
}

func (f *failingAcquisitions) awaitFailures(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("replica B's attempt %d to fail after storing its copy fence", n), func() ([]int, bool) {
		failed := f.failures()
		return failed, len(failed) >= n
	})
}

func (f *failingAcquisitions) awaitTaken(t *testing.T, failed, at int, what string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("replica B's attempt at %d s", at), func() ([]int, bool) {
		started := f.attempts()
		return started, len(started) > failed
	})
	f.now = at
	f.stepUntil(t, what, func() bool { return f.b.Routing() && slices.Equal(f.b.Owned(), []uint32{0}) })
}

func (f *failingAcquisitions) stepUntil(t *testing.T, what string, holds func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		if holds() {
			return "", true
		}
		f.now++
		f.clk.Set(f.start.Add(time.Duration(f.now) * time.Second))
		return fmt.Sprintf("routing %t, partitions %v at %d s", f.b.Routing(), f.b.Owned(), f.now), false
	})
}

func (f *failingAcquisitions) requireTakenAt(t *testing.T, failed []int, at int) {
	t.Helper()
	if got := f.failures(); !slices.Equal(got, failed) {
		t.Fatalf("replica B's failed attempts started at %v s, want %v s", got, failed)
	}
	if got := f.attempts(); len(got) != len(failed)+1 || got[len(got)-1] != at {
		t.Fatalf("replica B attempted the slot at %v s, want its %d failed attempts and then one at %d s", got, len(failed), at)
	}
}

func (f *failingAcquisitions) copyFenceVersions(t *testing.T) int {
	t.Helper()
	return len(fanouttest.FenceVersions(t, f.w.ops.Leader(bus.Stream), bus.Stream, f.copyFence())) - f.copyFences
}

func (f *failingAcquisitions) livenessReads(t *testing.T) int {
	t.Helper()
	read := fanouttest.DirectLastGet(fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(f.slot)))
	n := 0
	for _, subject := range f.proxy.TakeSubjects(t) {
		if subject == read {
			n++
		}
	}
	return n
}

func (f *failingAcquisitions) awaitLivenessGone(t *testing.T, what string, slots ...uint32) {
	t.Helper()
	testwait.Until(t, what, func() (error, bool) {
		for _, slot := range slots {
			if _, err := f.liveness.Get(testnats.Context(t), store.LivenessKey(slot)); !errors.Is(err, jetstream.ErrKeyNotFound) {
				return err, false
			}
		}
		return nil, true
	})
}

func roundsThrough(until int, attempts ...int) []int {
	var rounds []int
	for s := 0; s <= until; s++ {
		if s <= 130 || s%10 == 0 || slices.Contains(attempts, s) || slices.Contains(attempts, s+1) {
			rounds = append(rounds, s)
		}
	}
	return rounds
}

type roundClock struct {
	*clocktest.Fake
	rounds testwait.Stream[time.Time]

	mu    sync.Mutex
	timed bool
}

func (c *roundClock) NewTimer(d time.Duration) clock.Timer {
	timer := c.Fake.NewTimer(d)
	c.mu.Lock()
	first := !c.timed
	c.timed = true
	c.mu.Unlock()
	if !first {
		return timer
	}
	return roundTimer{Timer: timer, clock: c}
}

func (c *roundClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

func (c *roundClock) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, d, cause)
}

func (c *roundClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, at.Sub(c.Now()))
}

func (c *roundClock) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, at.Sub(c.Now()), cause)
}

type roundTimer struct {
	clock.Timer
	clock *roundClock
}

func (t roundTimer) C() <-chan time.Time {
	next := t.Timer.C()
	t.clock.rounds.Add(t.clock.Now())
	return next
}
