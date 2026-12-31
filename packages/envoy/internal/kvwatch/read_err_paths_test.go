package kvwatch_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const pastTheBound = 2*time.Minute + time.Second

type unreadStreams struct {
	jetstream.JetStream
	unread *atomic.Bool
	failed *atomic.Int64
}

func (s unreadStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if s.unread.Load() {
		s.failed.Add(1)
		return nil, errors.New("test: STREAM.INFO did not answer")
	}
	return s.JetStream.Stream(ctx, name)
}

func unreadAtScanEnd(unread *atomic.Bool) watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			for entry := range watcher.Updates() {
				if entry == nil {
					unread.Store(true)
				}
				select {
				case updates <- entry:
				case <-ctx.Done():
					return
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

type closedConn struct {
	jetstream.JetStream
	closed  *natsgo.Conn
	closing *atomic.Bool
}

func (s closedConn) Conn() *natsgo.Conn {
	if s.closing.Load() {
		return s.closed
	}
	return s.JetStream.Conn()
}

func newClosedConn(t *testing.T, uri string, js jetstream.JetStream) closedConn {
	t.Helper()
	closed := testnats.Connect(t, uri)
	closed.Close()
	closing := &atomic.Bool{}
	closing.Store(true)
	return closedConn{JetStream: js, closed: closed, closing: closing}
}

func heldInTheWindow(t *testing.T, kv bus.KeyValue, h *createdThenWritten, key string) {
	t.Helper()
	testwait.Receive(t, "the read's watcher to receive its whole scan", h.scanned)
	putKeys(t, kv, key)
	h.let()
	testwait.Receive(t, "the watch to hold the record stored after its create", h.holding)
}

func readErrWatcher(t *testing.T, handle bus.KeyValue, clock *clock, held ...string) (*kvwatch.Watcher, *seen, *pending) {
	t.Helper()
	into := newSeen()
	for _, key := range held {
		into.hold(key)
	}
	timers := &pending{}
	w := kvwatch.New("test cache", handle, into, kvwatch.WithNow(clock.Now), kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatchtest.WithoutStreamProbe(), kvwatch.WithScanIdleTimeout(7*time.Hour))
	t.Cleanup(w.Stop)
	return w, into, timers
}

func countedOnce(t *testing.T, err, want error, what string) {
	t.Helper()
	if !errors.Is(err, kvwatch.ErrReadIncomplete) || !strings.Contains(err.Error(), "over 1 reads") ||
		(want != nil && !errors.Is(err, want)) || !strings.Contains(err.Error(), what) {
		t.Fatalf("ReadErr past the stale bound = %v, want %v over 1 read, wrapping %v and naming %q", err, kvwatch.ErrReadIncomplete, want, what)
	}
}

// A read whose wait for its newest record times out counts when the stream check after the
// timeout fails, as it does when the check answers: only a check that finds the bucket replaced
// leaves the wait uncounted (TestReadErrCountsNoWaitThatFoundItsBucketReplaced).
func TestReadErrCountsATimedOutWaitWhoseStreamCheckFails(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	clock := newClock()
	unread, failed := &atomic.Bool{}, &atomic.Int64{}
	logger, records := jsonLogger(t)
	r := startHeldRead(t, kv, heldReadSetup{
		options: []kvwatch.Option{kvwatch.WithNow(clock.Now), kvwatchtest.WithoutStreamProbe(), kvwatch.WithLogger(logger)},
		streams: unreadStreams{JetStream: kv.Streams(), unread: unread, failed: failed},
	})

	unread.Store(true)
	clock.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	eventually(t, "the failed wait's re-read to be armed and readiness released", func() bool {
		return len(r.timers.armed(readAgainAfter)) == 1 && r.w.Ready()
	})
	if failed.Load() == 0 {
		t.Fatal("UNKNOWN: the stream check after the timeout did not fail, so this test says nothing")
	}
	clock.advance(pastTheBound)
	countedOnce(t, r.w.ReadErr(), nil, "no record at or past sequence")
	if done := len(r.into.completions()); done != 0 {
		t.Fatalf("%d reads completed, want none", done)
	}

	r.timers.last(t, readAgainAfter).fire()
	const failedAgain = "test cache re-read of a read whose stream could not be confirmed failed; it is tried again"
	eventually(t, "the WARN of the re-read that failed, naming its cause", func() bool { return len(matching(records(), "WARN", failedAgain)) == 1 })
}

// A read whose scan times out never reaches its newest record: it is read again and counts for
// nothing.
func TestReadErrCountsNoReadWhoseScanTimedOut(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	clock := newClock()
	w, into, timers := readErrWatcher(t, scripted(kv, stallsAfter(0)).handle(), clock)
	w.Start()
	eventually(t, "the scan's idle wait to be armed", func() bool { return len(timers.armed(7*time.Hour)) == 1 })

	clock.advance(7 * time.Hour)
	timers.last(t, 7*time.Hour).fire()
	eventually(t, "the timed-out read's re-read to be armed", func() bool { return len(timers.armed(readAgainAfter)) == 1 })
	clock.advance(pastTheBound)
	if err := w.ReadErr(); err != nil {
		t.Fatalf("ReadErr past the stale bound after a scan that timed out = %v, want nil", err)
	}
	if done := len(into.completions()); done != 0 {
		t.Fatalf("%d reads completed, want none", done)
	}
}

// A read whose stream check at completion fails, once its scan has ended, completes nothing and is
// read again, and counts for nothing: only the checks after its scan's end fail here.
func TestReadErrCountsNoReadWhoseStreamCheckAtCompletionFails(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	clock := newClock()
	unread, failed := &atomic.Bool{}, &atomic.Int64{}
	script := scripted(kv, unreadAtScanEnd(unread))
	script.streams = unreadStreams{JetStream: kv.Streams(), unread: unread, failed: failed}
	w, into, timers := readErrWatcher(t, script.handle(), clock)
	w.Start()
	eventually(t, "the unconfirmed read's re-read to be armed", func() bool { return len(timers.armed(readAgainAfter)) == 1 })
	if failed.Load() == 0 {
		t.Fatal("UNKNOWN: no stream check failed, so this test says nothing")
	}
	if done := len(into.completions()); done != 0 {
		t.Fatalf("%d reads completed while their stream check failed, want none", done)
	}

	clock.advance(pastTheBound)
	if err := w.ReadErr(); err != nil {
		t.Fatalf("ReadErr past the stale bound after a stream check at completion failed = %v, want nil", err)
	}
}

// A read whose wait for its newest record times out on a stream check that finds the bucket
// deleted, or deleted and created again, waits for nothing more, and the wait counts for nothing.
// A bucket created again is read, and one only deleted is read once it is created (the stream
// probe's).
func TestReadErrCountsNoWaitThatFoundItsBucketReplaced(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		recreate bool
		rereads  int
	}{
		{name: "the bucket deleted", recreate: false, rereads: 0},
		{name: "the bucket deleted and created again", recreate: true, rereads: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, kv := bucket(t, testnats.URL(t))
			clock := newClock()
			r := startHeldRead(t, kv, heldReadSetup{options: []kvwatch.Option{kvwatch.WithNow(clock.Now), kvwatchtest.WithoutStreamProbe()}})

			js := jetStream(t, conn)
			deleteTestBucket(t, js)
			if row.recreate {
				testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
			}
			clock.advance(pastTheBound)
			if err := r.w.ReadErr(); !errors.Is(err, kvwatch.ErrReadIncomplete) || !strings.Contains(err.Error(), "still waiting") {
				t.Fatalf("ReadErr while the wait is past the stale bound = %v, want the wait reported", err)
			}
			r.timers.lastIdle(t).fire()
			eventually(t, "the replaced wait to end uncounted and readiness to be released", func() bool { return r.w.ReadErr() == nil && r.w.Ready() })
			if n := len(r.timers.armed(0)); n != row.rereads {
				t.Fatalf("%d reads of a new bucket armed, want %d", n, row.rereads)
			}
			clock.advance(pastTheBound)
			if err := r.w.ReadErr(); err != nil {
				t.Fatalf("ReadErr past the stale bound after the replaced wait ended = %v, want nil", err)
			}
		})
	}
}

// A read the connection dropped under may no longer complete: its wait still counts while it is
// under way, and once the wait times out the read counts for nothing and arms no re-read; the
// reconnect's Rewatch reads the bucket again. A record written once the wait has ended reaches the
// copy through the same consume goroutine as the expiry, so once the copy holds it the expiry has
// returned.
func TestReadErrCountsNoFailureOfAReadTheConnectionDroppedUnder(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	clock := newClock()
	r := startHeldRead(t, kv, heldReadSetup{options: []kvwatch.Option{kvwatch.WithNow(clock.Now), kvwatchtest.WithoutStreamProbe()}})

	r.w.Disconnected()
	clock.advance(pastTheBound)
	if err := r.w.ReadErr(); !errors.Is(err, kvwatch.ErrReadIncomplete) || !strings.Contains(err.Error(), "still waiting") {
		t.Fatalf("ReadErr while the dropped read still waits past the stale bound = %v, want the wait reported", err)
	}
	r.timers.lastIdle(t).fire()
	eventually(t, "the dropped read's wait to end uncounted and readiness to be released", func() bool { return r.w.ReadErr() == nil && r.w.Ready() })
	r.held.deliverLater()
	putKeys(t, kv, "fence")
	eventually(t, "the copy to take a record written once the wait ended", func() bool { return r.into.has("fence") })
	if n := len(r.timers.armed(readAgainAfter)); n != 0 {
		t.Fatalf("%d re-reads of a failed read armed, want none", n)
	}
}

// A wait that no failed read precedes ends with its read: once the read completes, ReadErr
// measures nothing from it. The read waits for a record stored after its watch made its consumer,
// which the test then lets through.
func TestReadErrEndsAWaitWhoseReadCompletes(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	clock := newClock()
	r := startHeldRead(t, kv, heldReadSetup{options: []kvwatch.Option{kvwatch.WithNow(clock.Now), kvwatchtest.WithoutStreamProbe()}})
	r.held.deliverLater()
	eventually(t, "the read's completion", func() bool { return len(r.into.completions()) == 1 })

	clock.advance(pastTheBound)
	if err := r.w.ReadErr(); err != nil {
		t.Fatalf("ReadErr past the stale bound after the read completed = %v, want nil", err)
	}
}

type runSteps struct {
	w      *kvwatch.Watcher
	conn   *natsgo.Conn
	kv     bus.KeyValue
	clock  *clock
	timers *pending
	into   *seen
	failed *atomic.Int64
	held   *createdThenWritten
}

func (r runSteps) waitingSecondRead(t *testing.T) {
	t.Helper()
	heldInTheWindow(t, r.kv, r.held, "written-in-the-second-window")
	eventually(t, "the second read's wait for its newest record to be bounded", func() bool { return len(r.timers.armed(7*time.Hour)) == 3 })
}

func replacedWaitAfterARun(recreate bool, rereads int) func(*testing.T, runSteps) {
	return func(t *testing.T, r runSteps) {
		r.waitingSecondRead(t)
		js := jetStream(t, r.conn)
		deleteTestBucket(t, js)
		if recreate {
			testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
		}
		r.clock.advance(7 * time.Hour)
		r.timers.last(t, 7*time.Hour).fire()
		eventually(t, "the replaced wait to end", func() bool { return !kvwatch.Waiting(r.w) })
		if n := len(r.timers.armed(0)); n != rereads {
			t.Fatalf("%d reads of a new bucket armed, want %d", n, rereads)
		}
	}
}

// A read that counts for nothing leaves a run of reads that completed nothing as it was: its
// count, the start it is measured from and its last error. The run here is one read whose read of
// the newest record of its keys from the stream's leader fails, on a closed connection; the read
// after it takes an uncounted path, and past the bound ReadErr still reports the one failed read
// and its error. The row of a read the connection dropped under waits on two facts. Its wait ends
// in the expiry's finishRead (kvwatch.Waiting turns false there), and a record the test writes after
// that is delivered by the same consume goroutine, so once the copy holds it, the expiry has
// returned and has counted the read or not.
func TestAnUncountedReadLeavesARunAsItWas(t *testing.T) {
	t.Parallel()
	heldSecond := func(held *createdThenWritten, _ *atomic.Bool) watchStep { return held.step() }
	for _, row := range []struct {
		name      string
		inner     func(kv bus.KeyValue, unread *atomic.Bool, failed *atomic.Int64) jetstream.JetStream
		second    func(held *createdThenWritten, unread *atomic.Bool) watchStep
		uncounted func(t *testing.T, r runSteps)
	}{
		{
			name:   "a read whose scan timed out",
			inner:  func(kv bus.KeyValue, _ *atomic.Bool, _ *atomic.Int64) jetstream.JetStream { return kv.Streams() },
			second: func(*createdThenWritten, *atomic.Bool) watchStep { return stallsAfter(0) },
			uncounted: func(t *testing.T, r runSteps) {
				eventually(t, "the second read's scan idle wait", func() bool { return len(r.timers.armed(7*time.Hour)) == 2 })
				r.clock.advance(7 * time.Hour)
				r.timers.last(t, 7*time.Hour).fire()
				eventually(t, "the timed-out read's re-read to be armed", func() bool { return len(r.timers.armed(readAgainAfter)) == 2 })
			},
		},
		{
			name: "a read whose stream check at completion failed",
			inner: func(kv bus.KeyValue, unread *atomic.Bool, failed *atomic.Int64) jetstream.JetStream {
				return unreadStreams{JetStream: kv.Streams(), unread: unread, failed: failed}
			},
			second: func(_ *createdThenWritten, unread *atomic.Bool) watchStep { return unreadAtScanEnd(unread) },
			uncounted: func(t *testing.T, r runSteps) {
				eventually(t, "the unconfirmed read's re-read to be armed", func() bool { return len(r.timers.armed(readAgainAfter)) == 2 })
				if r.failed.Load() == 0 {
					t.Fatal("UNKNOWN: no stream check failed, so this row says nothing")
				}
			},
		},
		{
			name:      "a wait that found its bucket deleted",
			inner:     func(kv bus.KeyValue, _ *atomic.Bool, _ *atomic.Int64) jetstream.JetStream { return kv.Streams() },
			second:    heldSecond,
			uncounted: replacedWaitAfterARun(false, 0),
		},
		{
			name:      "a wait that found its bucket deleted and created again",
			inner:     func(kv bus.KeyValue, _ *atomic.Bool, _ *atomic.Int64) jetstream.JetStream { return kv.Streams() },
			second:    heldSecond,
			uncounted: replacedWaitAfterARun(true, 1),
		},
		{
			name:   "a read the connection dropped under",
			inner:  func(kv bus.KeyValue, _ *atomic.Bool, _ *atomic.Int64) jetstream.JetStream { return kv.Streams() },
			second: heldSecond,
			uncounted: func(t *testing.T, r runSteps) {
				r.waitingSecondRead(t)
				r.w.Disconnected()
				r.clock.advance(7 * time.Hour)
				r.timers.last(t, 7*time.Hour).fire()
				eventually(t, "the dropped read's wait to end", func() bool { return !kvwatch.Waiting(r.w) })
				r.held.deliverLater()
				putKeys(t, r.kv, "fence")
				eventually(t, "the copy to take a record written once the wait ended", func() bool { return r.into.has("fence") })
				if n := len(r.timers.armed(readAgainAfter)); n != 1 {
					t.Fatalf("%d re-reads armed, want 1, the first read's: the read the connection dropped under armed one", n)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			conn, kv := bucket(t, uri)
			clock := newClock()
			unread, failed := &atomic.Bool{}, &atomic.Int64{}
			first, second := newCreatedThenWritten(t), newCreatedThenWritten(t)
			script := scripted(kv, first.step(), row.second(second, unread))
			closed := newClosedConn(t, uri, row.inner(kv, unread, failed))
			script.streams = closed
			w, into, timers := readErrWatcher(t, script.handle(), clock)
			start := clock.Now()
			w.Start()
			heldInTheWindow(t, kv, first, "written-in-the-first-window")
			eventually(t, "the failed read's re-read to be armed", func() bool { return len(timers.armed(readAgainAfter)) == 1 })

			closed.closing.Store(false)
			reread := timers.last(t, readAgainAfter)
			go reread.fire()
			row.uncounted(t, runSteps{w: w, conn: conn, kv: kv, clock: clock, timers: timers, into: into, failed: failed, held: second})
			clock.advance(pastTheBound)
			err := w.ReadErr()
			countedOnce(t, err, natsgo.ErrConnectionClosed, "from its stream's leader")
			if since := clock.Now().Sub(start).Round(time.Second); !strings.Contains(err.Error(), "for "+since.String()+" over") {
				t.Fatalf("ReadErr past the stale bound = %v, want the %v since the run's first read", err, since)
			}
			if done := len(into.completions()); done != 0 {
				t.Fatalf("%d reads completed, want none", done)
			}
		})
	}
}

// A read whose consumer delivers the record it waited for once its bucket was deleted and created
// again completes nothing (finishWaitedRead's stream read), and its wait ends with it: until the
// re-read it armed runs, ReadErr measures nothing from that wait.
func TestReadErrEndsTheWaitOfAWaitedReadThatFoundItsBucketRecreated(t *testing.T) {
	t.Parallel()
	conn, kv := bucket(t, testnats.URL(t))
	clock := newClock()
	sentinelApplied := make(chan struct{})
	into := newSeen()
	r := startHeldRead(t, kv, heldReadSetup{
		into: into,
		cache: withApply{seen: into, before: func(entry natsgo.KeyValueEntry) {
			if entry.Key() == "fresh" {
				close(sentinelApplied)
			}
		}},
		options: []kvwatch.Option{kvwatch.WithNow(clock.Now), kvwatchtest.WithoutStreamProbe()},
	})
	recreated := recreate(t, conn, "fresh")
	r.held.deliverLater()
	offer(t, "the held watch to take the record sent after the held one", r.held.inject, jetStreamEntry(t, wrap(t, conn, recreated), "fresh"))
	testwait.Receive(t, "the record sent after the held one to be applied", sentinelApplied)
	if completed := r.into.completions(); len(completed) != 0 || len(r.timers.armed(rereadNow)) != 1 {
		t.Fatalf("after the held record arrived: %d reads completed, %d re-reads armed; want none completed, one re-read armed", len(completed), len(r.timers.armed(rereadNow)))
	}
	clock.advance(pastTheBound)
	if err := r.w.ReadErr(); err != nil {
		t.Fatalf("ReadErr past the stale bound after the waited read found its bucket recreated = %v, want nil: the read's wait ended with it", err)
	}
}

// A read whose wait for its newest record expires, and whose connection drops while the expiry's
// stream read is under way (expireWait reads the stream with no lock held), counts for nothing,
// and its wait ends with it: while the connection is down, ReadErr measures nothing from that wait.
// The re-read the expiry arms shows it has returned, since it is armed under the same lock as the
// wait ends.
func TestReadErrEndsAnExpiredWaitWhoseStreamReadTheConnectionDroppedUnder(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	clock := newClock()
	streams := &heldStreams{JetStream: kv.Streams()}
	r := startHeldRead(t, kv, heldReadSetup{
		options: []kvwatch.Option{kvwatch.WithNow(clock.Now), kvwatchtest.WithoutStreamProbe()},
		streams: streams,
	})

	let, before := streams.hold(t), streams.reads()
	clock.advance(kvwatch.ScanIdleTimeout)
	idle := r.timers.lastIdle(t)
	go idle.fire()
	eventually(t, "the expired wait's stream read to start", func() bool { return streams.reads() > before })
	r.w.Disconnected()
	let()
	eventually(t, "the expired read's re-read to be armed", func() bool { return len(r.timers.armed(readAgainAfter)) == 1 })
	clock.advance(pastTheBound)
	if err := r.w.ReadErr(); err != nil {
		t.Fatalf("ReadErr past the stale bound after the connection dropped under the expired wait's stream read = %v, want nil: the read counted for nothing and its wait ended with it", err)
	}
}
