package kvwatch_test

import (
	"math"
	"testing"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A rewatch of the same stream reads the stream, creates its watcher, and only then installs its
// read. A record K stored after that create is one the new watcher's snapshot lacks, which it
// delivers only after its scan's end. The replaced watcher, current until the install, delivers K
// first, and the new read sweeps it (kvwatch.Copy.BeginRead names that gap). While the new
// watcher's delivery of K is held, the copy follows its bucket and lacks a record the bucket stored
// before the barrier's read of its stream, so WaitCaughtUp must answer behind; once K is delivered
// it answers caught up. A barrier that counted the replaced watcher's delivery of K would answer
// caught up while K is missing, and a chunk collection would then delete the chunks K names once
// they passed their grace.
func TestWaitCaughtUpAnswersBehindWhileARecordTheReplacedWatcherDeliveredIsSwept(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	into := newSeen()
	w := kvwatch.New("test cache", kv, into, kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)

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
	eventually(t, "the rewatch's read to complete", w.Following)
	if into.has("K") {
		t.Fatal("the rewatch's read kept K, which only the replaced watcher had delivered: the gap this row needs did not open")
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
		t.Fatalf("WaitCaughtUp = %+v while K is missing from the copy (in the copy: %v); want CaughtUp false until the current watcher delivers K",
			progress, into.has("K"))
	}
	if observation, err := w.Observe(testwait.Context(t), 0); err != nil || observation.CaughtUp {
		t.Fatalf("observation while a stored record is missing: %+v, %v", observation, err)
	}

	held.deliverLater()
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
