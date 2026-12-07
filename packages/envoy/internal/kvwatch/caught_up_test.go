package kvwatch_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldBarrierBound is how long the barrier waits while the current watcher's delivery is held: a
// copy that counted itself caught up answers at once, and the answer this wait must give is behind.
const heldBarrierBound = 200 * time.Millisecond

// A rewatch of the same stream reads the stream, creates its watcher, and only then installs its
// read. A record K stored after that create is one the new watcher's snapshot lacks, which it
// delivers only after its scan's end, and so before the barrier its read writes once that scan has
// ended. The replaced watcher, current until the install, delivers K first, and the new read has
// no evidence of it (kvwatch.Copy.BeginRead names that gap). While the new watcher's delivery of K
// is held, the read waits past its barrier and does not complete, so WaitCaughtUp must answer
// behind; once K is delivered the read completes with K kept, and WaitCaughtUp answers caught up.
// A barrier that counted the replaced watcher's delivery of K, or a read that completed at its
// scan's end, before its own watcher delivered K, would answer caught up while K's row rested on a
// delivery the read sweeps, and a chunk collection would then delete the chunks K names once they
// passed their grace.
func TestWaitCaughtUpAnswersBehindUntilARewatchsReadKeptTheRecordTheReplacedWatcherDelivered(t *testing.T) {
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
	revision, err := kv.Put("K", []byte("1"))
	if err != nil {
		t.Fatalf("put K: %v", err)
	}
	eventually(t, "the replaced watcher's delivery of K", func() bool { return into.has("K") })
	held.let()
	if err := testwait.Receive(t, "the rewatch to install", installed); err != nil {
		t.Fatalf("the rewatch: %v", err)
	}
	eventually(t, "the rewatch's read to complete or to wait past a barrier stored after K", func() bool {
		return w.Following() || (kvwatch.Waiting(w) && streamLastSeq(t, kv) > revision)
	})
	if w.Following() {
		t.Fatalf("the rewatch's read completed while its own watcher's delivery of K is held (K in the copy: %v): it completed on the replaced watcher's delivery of K, which it may sweep",
			into.has("K"))
	}

	progress, err := w.WaitCaughtUp(testContext(t), heldBarrierBound)
	if err != nil {
		t.Fatalf("the barrier while K's delivery is held: %v", err)
	}
	if progress.CaughtUp {
		t.Fatalf("WaitCaughtUp = %+v while the rewatch's read waits past its barrier for its own watcher's delivery of K (in the copy: %v); want CaughtUp false until that delivery",
			progress, into.has("K"))
	}

	held.deliverLater()
	eventually(t, "the rewatch's read to complete once K is delivered", w.Following)
	progress, err = w.WaitCaughtUp(testContext(t), testwait.Remaining(t, waitSpare))
	if err != nil || !progress.CaughtUp || !into.has("K") {
		t.Fatalf("WaitCaughtUp = %+v, %v once K was delivered, K in the copy %v; want CaughtUp true with K in the copy",
			progress, err, into.has("K"))
	}
}

// On a bucket that takes no write after a read, the read's barrier is the stream's last message:
// once a read completed past its barrier, WaitCaughtUp answers caught up at once, the read having
// applied through the barrier's sequence. A copy that counted only the records it handed the cache
// would stay one message behind its bucket until the next write, and the chunk collection that asks
// it first (kvchunk.CollectionReady) would skip every pass on a bucket that takes none.
func TestWaitCaughtUpAnswersCaughtUpOnAnIdleBucketOnceAReadPassedItsBarrier(t *testing.T) {
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	w := kvwatch.New("test cache", kv, newSeen(), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)

	barrier, err := jetStream(t, conn).GetLastMsg("KV_"+testBucketName, "$KV."+testBucketName+"."+bus.BarrierKey)
	if err != nil {
		t.Fatalf("read the read's barrier: %v", err)
	}
	if last := streamLastSeq(t, kv); barrier.Sequence != last {
		t.Fatalf("the bucket's last message is at %d and the read's barrier at %d: this row needs a bucket that took no write after the barrier",
			last, barrier.Sequence)
	}
	progress, err := w.WaitCaughtUp(testContext(t), 0)
	if err != nil || !progress.CaughtUp || progress.Applied != barrier.Sequence {
		t.Fatalf("WaitCaughtUp = %+v, %v on a bucket whose last message is the read's barrier at %d; want CaughtUp true, applied at the barrier",
			progress, err, barrier.Sequence)
	}
}
