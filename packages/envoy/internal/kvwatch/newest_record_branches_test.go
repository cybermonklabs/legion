package kvwatch_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read waits past its scan's end for the newest record of its keys, a write in its window,
// whose message then leaves the stream before the read's consumer delivers it, as a purge or an
// expiry removes one: no consumer delivers that record. The read's idle wait ends the read with
// nothing swept and arms a re-read, and the re-read, which finds no record of the key, completes
// without it. Here the watch holds the record once the consumer has taken it (createdThenWritten),
// and the test purges the key's subject from the stream, which holds no other message of it: a
// KV bucket's stream refuses a delete of one message (DenyDelete).
func TestAReadWhoseNewestRecordIsRemovedBeforeItsDeliveryCompletesOnItsReRead(t *testing.T) {
	t.Parallel()
	conn, kv := bucket(t, testnats.URL(t))
	now := newClock()
	into := newSeen()
	into.hold("gone")
	r := startHeldRead(t, kv, heldReadSetup{
		into:    into,
		options: []kvwatch.Option{kvwatch.WithStreamProbeInterval(0), kvwatch.WithNow(now.Now)},
	})
	if r.w.Following() {
		t.Fatal("the read completed at its scan's end, before its watcher delivered the record stored after its create")
	}
	purge := &natsgo.StreamPurgeRequest{Subject: "$KV." + testBucketName + ".written-through"}
	if err := jetStream(t, conn).PurgeStream("KV_"+testBucketName, purge); err != nil {
		t.Fatalf("remove written-through's message from the stream: %v", err)
	}

	now.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	eventually(t, "the read's idle wait to arm its re-read, or the read to complete", func() bool {
		return len(r.timers.armed(readAgainAfter)) == 1 || len(r.into.completions()) != 0
	})
	if r.w.Following() || !r.into.has("gone") || len(r.into.completions()) != 0 {
		t.Fatalf("after the idle wait expired with the record removed: Following %v, gone row kept %v, %d reads completed; want not following, the row kept, none completed",
			r.w.Following(), r.into.has("gone"), len(r.into.completions()))
	}

	r.timers.last(t, readAgainAfter).fire()
	eventually(t, "the re-read's completion", r.w.Following)
	if r.into.has("written-through") || r.into.has("gone") || !r.into.has("one") {
		t.Fatalf("after the re-read: written-through %v, gone %v, one %v; want only one, the key the bucket holds a record of",
			r.into.has("written-through"), r.into.has("gone"), r.into.has("one"))
	}
}

// A watcher of some keys (WithKeys) whose read's window holds a write of a key it watches and,
// stored after it, a write of a key it does not watch completes its read once its consumer delivers
// the window write: the stream's newest message is then one its consumer never delivers, so a read
// that waited for the newest record of every key, rather than of its own (settleFor), would wait
// until its idle wait ended it. The idle waits are held and none fires.
func TestAWatcherOfSomeKeysCompletesItsReadPastAnUnwatchedKeyStoredAfterItsWindowWrite(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "a.one")
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	into := newSeen()
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), into, kvwatch.WithKeys("a.*"),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	t.Cleanup(window.LetThrough)
	w.Start()
	testwait.Receive(t, "the read's consumer to be made", window.Made())
	putKeys(t, kv, "a.window", "b.unwatched")

	window.Release()
	testwait.Until(t, "the read's scan to end: the read completes, or waits past it", func() (bool, bool) {
		ended := w.Following() || len(timers.idleWaits()) >= 2
		return ended, ended
	})
	if !w.Following() {
		window.LetThrough()
	}
	kvwatchtest.AwaitFollowing(t, "the read to complete", w)
	if !into.has("a.window") || !into.has("a.one") || into.has("b.unwatched") {
		t.Fatalf("the completed read's copy holds a.window %v, a.one %v, b.unwatched %v; want the watched keys only, the window write among them",
			into.has("a.window"), into.has("a.one"), into.has("b.unwatched"))
	}
}
