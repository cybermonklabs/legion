//go:build natslive

package scan_test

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
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Replica A takes partition 0 and drains, and replica B's arm contends for the partition on a
// clock the test moves, waiting for each liveness round to end: a second at a time through the
// first 130 s and over the second before each attempt, ten seconds at a time otherwise. Right after
// each of B's writes of the owner key, the operator writes the key again, as a competing writer
// would, so each attempt stores its copy-fence version and is then refused at its activation. The
// attempts come only at 0, 1, 3, 7, 15, 25, … 115 and 125 s, then each 15 minutes: 16 copy-fence
// versions in the first 125 s, 19 in the first hour and 4 in the second, and B reads the
// partition's liveness key once each round and once in each attempt. Once the key stays as B
// writes it, B takes the partition at its next attempt, at 7325 s.
//
// Where B's liveness read finds another replica holding the partition, B's next attempt starts at
// once rather than at its wait's end: after B fails at 0, 1, 3, 7 and 15 s, whose wait runs to 25
// s, replica C takes the partition, B's round at 16 s finds it held, C crashes, and B's round at 17
// s, once C's key has aged out, takes the partition and copies the message stored after the crash
// within fanouttest.ReplicaLossBound of C's last renewal.
func TestAFailingAcquisitionStoresCopyFenceVersionsOnlyAsItsBackoffAllows(t *testing.T) {
	t.Run("each attempt stores its copy fence and fails", func(t *testing.T) {
		t.Parallel()
		f := startFailingAcquisitions(t, fanouttest.Options{})
		want := []int{0, 1, 3, 7, 15, 25, 35, 45, 55, 65, 75, 85, 95, 105, 115, 125, 1025, 1925, 2825, 3725, 4625, 5525, 6425}
		rounds, reads := 0, 0
		for _, s := range roundsThrough(7325, slices.Concat(want, []int{7325})...) {
			f.round(t, s)
			rounds++
			if s > 7200 {
				if s < 7325 && len(f.attempts()) != len(want) {
					t.Fatalf("replica B attempted the partition at %v s, want no attempt before 7325 s", f.attempts())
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
				if reads != rounds+len(wantSoFar) {
					t.Fatalf("by %d s replica B read the partition's liveness key %d times in %d rounds, want %d: one each round and one in each attempt", s, reads, rounds, rounds+len(wantSoFar))
				}
			}
			if s == 7200 {
				f.failing.Store(false)
			}
		}
		f.w.awaitOwned(t, f.b.Arm, "replica B to take the partition at its next attempt")
		f.requireTakenAt(t, want, 7325)
		if stored := f.copyFenceVersions(t); stored != len(want)+1 {
			t.Fatalf("replica B stored %d copy-fence versions, want %d", stored, len(want)+1)
		}
	})

	t.Run("another holder seen begins a new streak", func(t *testing.T) {
		t.Parallel()
		options := fanouttest.Options{LivenessAge: 4 * time.Second}
		f := startFailingAcquisitions(t, options)
		want := []int{0, 1, 3, 7, 15}
		for s := 0; s <= 15; s++ {
			f.round(t, s)
			if slices.Contains(want, s) {
				f.awaitFailures(t, slices.Index(want, s)+1)
			}
		}
		cfg := f.w.config("replica-c")
		cfg.LivenessEvery = options.LivenessEvery()
		c := f.w.startArm(t, 2, cfg)
		f.w.awaitOwned(t, c.Arm, "replica C to take the partition")
		f.round(t, 16)
		f.failing.Store(false)
		fanouttest.AwaitRenewal(t, f.w.ops, 0)
		c.crash(t)
		renewed := fanouttest.LastRenewal(t, f.w.ops, 0)
		src := f.w.directMail(t, f.sid)
		f.awaitLivenessGone(t, "replica C's liveness key to age out")
		f.round(t, 17)
		f.w.awaitOwned(t, f.b.Arm, "replica B to take the partition at its first round after C's loss")
		f.w.awaitCopies(t, "after replica B's takeover", f.sid, ctxN(1), src)
		f.requireTakenAt(t, want, 17)
		took := fanouttest.CopiedAt(t, f.w.ops.Leader(native.MailboxStream), mailboxOf(t, f.sid, ctxN(1)), src).Sub(renewed)
		t.Logf("the partition resumed %v after replica C's last renewal", took)
		if took > fanouttest.ReplicaLossBound {
			t.Fatalf("the partition resumed %v after replica C's last renewal, past %v", took, fanouttest.ReplicaLossBound)
		}
	})
}

type failingAcquisitions struct {
	w          *world
	sid        string
	b          *replica
	clk        *roundClock
	start      time.Time
	logs       *logtest.Recorder
	liveness   jetstream.KeyValue
	copyFences int
	failing    atomic.Bool

	mu      sync.Mutex
	started []int
}

func startFailingAcquisitions(t *testing.T, options fanouttest.Options) *failingAcquisitions {
	t.Helper()
	w := startWorld(t, 1, options)
	sid := w.sessionIn(t, "ses_backoff", 0)
	w.register(t, sid, ctxN(1), alpha)
	cfgA := w.config("replica-a")
	cfgA.LivenessEvery = options.LivenessEvery()
	a := w.startArm(t, 0, cfgA)
	w.awaitOwned(t, a.Arm, "replica A to own the partition")
	w.awaitMarker(t, sid, ctxN(1))
	a.drain(t)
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
		w: w, sid: sid, start: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
		logs: &logtest.Recorder{}, liveness: liveness,
		copyFences: len(fanouttest.FenceVersions(t, w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(0))),
	}
	f.failing.Store(true)
	f.awaitLivenessGone(t, "replica A's liveness key to go")
	f.clk = &roundClock{Fake: clocktest.New(f.start)}
	cfg := w.config("replica-b")
	cfg.LivenessEvery = options.LivenessEvery()
	cfg.Clock, cfg.ContendEvery, cfg.Logger = f.clk, time.Second, slog.New(f.logs)
	cfg.AfterOwnerKey = func(ctx context.Context, partition uint32) error {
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
	f.b = w.startArmOn(t, conn, proxy, cfg)
	return f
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
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key != "attempted" {
				return true
			}
			started = append(started, int(attr.Value.Time().Sub(f.start)/time.Second))
			return false
		})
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

func (f *failingAcquisitions) requireTakenAt(t *testing.T, failed []int, at int) {
	t.Helper()
	if got := f.failures(); !slices.Equal(got, failed) {
		t.Fatalf("replica B's failed attempts started at %v s, want %v s", got, failed)
	}
	if got := f.attempts(); len(got) != len(failed)+1 || got[len(got)-1] != at {
		t.Fatalf("replica B attempted the partition at %v s, want its %d failed attempts and then one at %d s", got, len(failed), at)
	}
}

func (f *failingAcquisitions) copyFenceVersions(t *testing.T) int {
	t.Helper()
	return len(fanouttest.FenceVersions(t, f.w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(0))) - f.copyFences
}

func (f *failingAcquisitions) livenessReads(t *testing.T) int {
	t.Helper()
	read := fanouttest.DirectLastGet(fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(0)))
	n := 0
	for _, subject := range f.b.proxy.TakeSubjects(t) {
		if subject == read {
			n++
		}
	}
	return n
}

func (f *failingAcquisitions) awaitLivenessGone(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (error, bool) {
		_, err := f.liveness.Get(testnats.Context(t), store.LivenessKey(0))
		return err, errors.Is(err, jetstream.ErrKeyNotFound)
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

type roundTimer struct {
	clock.Timer
	clock *roundClock
}

func (t roundTimer) C() <-chan time.Time {
	next := t.Timer.C()
	t.clock.rounds.Add(t.clock.Now())
	return next
}
