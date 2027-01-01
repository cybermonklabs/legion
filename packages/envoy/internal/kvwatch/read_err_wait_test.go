package kvwatch_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// A read's wait for its newest record is bounded: a consumer that never delivers it fails the read
// the idle timeout after its scan's end, which removes nothing and reads the bucket again. ReadErr
// measures from when the wait began, so it reports a wait that has outlasted the stale bound while
// it is still under way, and the failed run after it.
func TestAReadsWaitForItsNewestRecordIsBoundedAndReported(t *testing.T) {
	t.Parallel()
	const heldByTheCopy = "held-by-the-copy"
	_, kv := bucket(t, testnats.URL(t))
	clock := newClock()
	into := newSeen()
	into.hold(heldByTheCopy)
	r := startHeldRead(t, kv, heldReadSetup{into: into, options: []kvwatch.Option{kvwatch.WithNow(clock.Now), kvwatchtest.WithoutStreamProbe()}})

	if !kvwatch.Waiting(r.w) {
		t.Fatal("the read does not wait for its newest record as the test begins")
	}
	clock.advance(2*time.Minute - time.Second)
	if err := r.w.ReadErr(); err != nil {
		t.Fatalf("ReadErr a second before the 2m stale bound, with the read still waiting = %v, want nil", err)
	}
	clock.advance(2 * time.Second)
	if err := r.w.ReadErr(); !errors.Is(err, kvwatch.ErrReadIncomplete) || !strings.Contains(err.Error(), "still waiting") {
		t.Fatalf("ReadErr once a wait still under way has outlasted the 2m stale bound = %v, want %v naming the wait", err, kvwatch.ErrReadIncomplete)
	}
	r.timers.lastIdle(t).fire()
	eventually(t, "the failed wait's re-read to be armed", func() bool { return len(r.timers.armed(5*time.Second)) == 1 })
	if err := r.w.ReadErr(); !errors.Is(err, kvwatch.ErrReadIncomplete) || !strings.Contains(err.Error(), "over 1 reads") {
		t.Fatalf("ReadErr after the wait failed = %v, want %v over the one failed read", err, kvwatch.ErrReadIncomplete)
	}
	if done := len(into.completions()); done != 0 || r.w.Following() || !into.has(heldByTheCopy) {
		t.Fatalf("after the bounded wait failed: %d reads completed, Following %v, copy %v; want none completed, not following, %s kept",
			done, r.w.Following(), into.keyList(), heldByTheCopy)
	}
}

// A read's wait for its newest record ends with its generation, and ReadErr then measures nothing
// from it. The read here waits for a record its watcher never delivers. Then a new watch replaces
// it, whose scan has not ended, or its watcher ends on its own, or the watcher stops. Past the
// stale bound, ReadErr is nil: no read is waiting for its newest record, and none has failed.
func TestAWaitItsGenerationEndedIsNoWaitToReadErr(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, w *kvwatch.Watcher, f *fakeWatcher, kv bus.KeyValue)
	}{
		{name: "a new watch replaces the read", end: func(t *testing.T, w *kvwatch.Watcher, _ *fakeWatcher, kv bus.KeyValue) {
			if err := kvwatch.WatchOn(w, scripted(kv, stallsAfter(0)).handle()); err != nil {
				t.Fatalf("install the new watch: %v", err)
			}
		}},
		{name: "its watcher ends on its own", end: func(t *testing.T, w *kvwatch.Watcher, f *fakeWatcher, _ bus.KeyValue) {
			f.end()
			eventually(t, "the watcher to end on its own", func() bool { return w.Err() != nil })
		}},
		{name: "the watcher stops", end: func(_ *testing.T, w *kvwatch.Watcher, _ *fakeWatcher, _ bus.KeyValue) {
			w.Stop()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, kv := bucket(t, testnats.URL(t))
			putKeys(t, kv, "never-delivered")
			clock := newClock()
			timers := &pending{}
			f := newFakeWatcher(t)
			w := kvwatch.New("test cache", scripted(kv, f.step()).handle(), newSeen(), kvwatch.WithNow(clock.Now),
				kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatchtest.WithoutStreamProbe())
			t.Cleanup(w.Stop)
			w.Start()
			f.deliver(t, nil)
			eventually(t, "the read to wait for its newest record", func() bool { return kvwatch.Waiting(w) })

			row.end(t, w, f, kv)
			clock.advance(2*time.Minute + time.Second)
			if err := w.ReadErr(); err != nil {
				t.Fatalf("ReadErr past the stale bound, with no read waiting for its newest record = %v, want nil", err)
			}
		})
	}
}

// ReadErr says nothing while a run of reads whose read of the newest record of their keys from the
// stream's leader fails is shorter than the copy's stale bound, reports the run once it has lasted
// the bound, naming the reads' own error, and says nothing again once a read completes.
func TestReadErrReportsAReadFailureThatOutlastsTheStaleBound(t *testing.T) {
	t.Parallel()
	const heldByTheCopy = "held-by-the-copy"
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	clock := newClock()
	held := newCreatedThenWritten(t)
	script := scripted(kv, held.step())
	closed := newClosedConn(t, uri, kv.Streams())
	script.streams = closed
	w, into, timers := readErrWatcher(t, script.handle(), clock, heldByTheCopy)
	w.Start()
	heldInTheWindow(t, kv, held, "written-in-the-window")
	eventually(t, "the first re-read to be armed", func() bool { return len(timers.armed(5*time.Second)) == 1 })

	clock.advance(2*time.Minute - time.Second)
	if err := w.ReadErr(); err != nil {
		t.Fatalf("ReadErr a second before the 2m stale bound = %v, want nil", err)
	}
	clock.advance(2 * time.Second)
	err := w.ReadErr()
	if !errors.Is(err, kvwatch.ErrReadIncomplete) || !errors.Is(err, natsgo.ErrConnectionClosed) {
		t.Fatalf("ReadErr past the stale bound = %v, want %v wrapping the reads' own %v", err, kvwatch.ErrReadIncomplete, natsgo.ErrConnectionClosed)
	}

	closed.closing.Store(false)
	timers.last(t, 5*time.Second).fire()
	eventually(t, "the read after the leader answers to complete", w.Following)
	if err := w.ReadErr(); err != nil || len(into.completions()) != 1 || into.has(heldByTheCopy) {
		t.Fatalf("after a read completed: ReadErr %v, %d reads completed, the copy holds %v; want nil, one and %s removed",
			err, len(into.completions()), into.keyList(), heldByTheCopy)
	}
}

// A read that listed its keys at its scan's end waits for a key it is owed and for the newest record
// of its keys. ReadErr names the owed keys first, and the newest record once the last owed key has
// come.
func TestReadErrNamesTheWaitThatIsLeft(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	now, timers, f := newClock(), &pending{}, newFakeWatcher(t)
	putKeys(t, kv, "a.k")
	w := kvwatch.New("test cache", scripted(kv, f.step()).handle(), newSeen(), kvwatch.WithNow(now.Now), kvwatch.WithKeys("a.*"),
		kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	w.Start()
	f.deliver(t, jetStreamEntry(t, kv, "a.k"))
	putKeys(t, kv, "a.owed", "a.k", "b.unwatched")
	f.deliver(t, nil)
	eventually(t, "the read to wait past its scan's end", func() bool { return kvwatch.Waiting(w) })
	now.advance(pastTheBound)
	names := func(wait string) bool {
		err := w.ReadErr()
		return errors.Is(err, kvwatch.ErrReadIncomplete) && strings.Contains(err.Error(), "still waiting for "+wait)
	}
	if !names("keys that its bucket holds") {
		t.Fatalf("ReadErr while the read is owed a.owed = %v, want it to name the keys", w.ReadErr())
	}
	f.deliver(t, jetStreamEntry(t, kv, "a.owed"))
	eventually(t, "ReadErr to name the newest record once a.owed has come", func() bool { return names("the newest record of its keys") })
	f.deliver(t, jetStreamEntry(t, kv, "a.k"))
	eventually(t, "the read's completion", w.Following)
}
