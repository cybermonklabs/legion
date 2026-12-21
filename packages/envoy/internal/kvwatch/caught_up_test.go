package kvwatch_test

import (
	"errors"
	"math"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A rewatch of the same stream reads the stream, creates its watcher, and only then installs its
// read. A record K stored after that create is one the new watcher's snapshot lacks, which it
// delivers only after its scan's end. The replaced watcher, current until the install, delivers K
// first. The new read does not complete without the new watcher's own delivery of K: it waits,
// once its scan has ended, for the newest record of its keys (completeRead), so the copy does not
// follow its bucket while that delivery is held. WaitCaughtUp must answer behind meanwhile too: the
// replaced watcher's delivery of K does not count toward the current read's progress, which every
// install starts again at 0, and a barrier that counted it would answer caught up for a read that
// has not applied K. Once K is delivered the read completes holding K, and the barrier answers
// caught up.
func TestWaitCaughtUpAnswersBehindWhileTheCurrentReadLacksARecordTheReplacedWatcherDelivered(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	into := newSeen()
	var timers pending
	w := kvwatch.New("test cache", kv, into, kvwatch.WithStreamProbeInterval(0), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	armed := len(timers.idleWaits())

	held := newCreatedThenWritten(t)
	installed := make(chan error, 1)
	go func() { installed <- kvwatch.WatchOn(w, scripted(kv, held.step()).handle()) }()
	testwait.Receive(t, "the rewatch's watcher to receive its whole scan", held.scanned)
	if _, err := kv.Put("K", []byte("1")); err != nil {
		t.Fatalf("put K: %v", err)
	}
	eventually(t, "the replaced watcher's delivery of K", func() bool { return into.has("K") })
	held.let()
	if err := testwait.Receive(t, "the rewatch to install", installed); err != nil {
		t.Fatalf("the rewatch: %v", err)
	}
	// The rewatch's scan arms one idle wait as it installs; a read that waits past its scan's end
	// for K arms a second, and one that completed at that end follows its bucket.
	eventually(t, "the rewatch's read to complete or wait for K", func() bool {
		return w.Following() || len(timers.idleWaits()) >= armed+2
	})
	if w.Following() {
		t.Fatalf("the rewatch's read completed while its watcher's delivery of K is held (K in the copy: %v); want it to wait for that delivery", into.has("K"))
	}

	// The barrier while K's delivery is held takes no wait of its own (bound 0): it answers from one
	// reading of the copy's progress, and a copy that counted itself caught up answers so at that
	// reading. Nothing moves the current read's progress while K is held, so a longer bound would
	// only wait out a timer the test does not drive.
	progress, err := w.WaitCaughtUp(testwait.Context(t), 0)
	if err != nil {
		t.Fatalf("the barrier while K's delivery is held: %v", err)
	}
	if progress.CaughtUp {
		t.Fatalf("WaitCaughtUp = %+v while the current read has not applied K; want CaughtUp false until the current watcher delivers K", progress)
	}
	if observation, err := w.Observe(testwait.Context(t), 0); err != nil || observation.CaughtUp {
		t.Fatalf("observation while a stored record is missing: %+v, %v", observation, err)
	}

	held.deliverLater()
	eventually(t, "the rewatch's read to complete once K is delivered", w.Following)
	// The barrier's own bound ends nothing here: testwait.Context ends the wait where every wait of
	// the test gives up.
	progress, err = w.WaitCaughtUp(testwait.Context(t), math.MaxInt64)
	if err != nil || !progress.CaughtUp || !into.has("K") {
		t.Fatalf("WaitCaughtUp = %+v, %v once K was delivered, K in the copy %v; want CaughtUp true with K in the copy",
			progress, err, into.has("K"))
	}
	before, err := w.Observe(testwait.Context(t), math.MaxInt64)
	if err != nil || !before.CaughtUp {
		t.Fatalf("observation once the record arrived: %+v, %v", before, err)
	}
	w.Disconnected()
	during, err := w.Observe(testwait.Context(t), 0)
	if err != nil || during.CaughtUp {
		t.Fatalf("a disconnected copy's observation: %+v, %v", during, err)
	}
	if err := kvwatch.WatchOn(w, kv); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the recovered read to follow", w.Following)
	after, err := w.Observe(testwait.Context(t), math.MaxInt64)
	if err != nil || !after.CaughtUp || after.Generation == before.Generation {
		t.Fatalf("disconnect and recovery did not break continuity: before %+v, after %+v, %v", before, after, err)
	}
}

// A barrier whose stream read a copy of the stream other than its leader answered proves nothing
// either way (ErrNotFromLeader says why; notLeaderAnswers names the shapes): a barrier that took
// it could answer caught up for a cache that lacks a write, and the chunk collection
// (kvchunk.CollectionReady) would then delete a chunk that write names. Here the cache has applied
// everything that answer shows, as a cache behind the leader's write would have, and the barrier
// answers ErrNotFromLeader rather than caught up.
func TestWaitCaughtUpRefusesAStreamReadAnotherCopyAnswered(t *testing.T) {
	t.Parallel()
	for _, answered := range notLeaderAnswers {
		t.Run(answered.name, func(t *testing.T) {
			t.Parallel()
			_, kv := bucket(t, testnats.URL(t))
			putKeys(t, kv, "one")
			copyAnswers := answeredBy{JetStream: kv.Streams(), cluster: answered.cluster}
			w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), copyAnswers), newSeen(), kvwatch.WithStreamProbeInterval(0))
			t.Cleanup(w.Stop)
			w.Start()
			// The read completes through its leader read (completeRead), so the copy follows and
			// has applied the bucket's one record.
			eventually(t, "the first read's completion", w.Following)
			progress, err := w.WaitCaughtUp(testwait.Context(t), 0)
			if !errors.Is(err, kvwatch.ErrNotFromLeader) || progress.CaughtUp {
				t.Fatalf("WaitCaughtUp = %+v, %v on a stream read another copy answered; want ErrNotFromLeader and not caught up", progress, err)
			}
		})
	}
}
