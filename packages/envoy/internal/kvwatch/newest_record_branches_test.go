package kvwatch_test

import (
	"slices"
	"sync"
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
		options: []kvwatch.Option{kvwatchtest.WithoutStreamProbe(), kvwatch.WithNow(now.Now)},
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
		kvwatchtest.WithoutStreamProbe(), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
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

// A read the connection dropped under while it waits past its scan's end for its newest record may
// no longer complete (Disconnected): once its consumer delivers that record, the read completes
// nothing, sends no read of its bucket's stream and arms no re-read of its own, since the
// reconnect's Rewatch reads the bucket again. The stream reads fail from the disconnect on, as a
// dropped connection's do, so a stream read the read sent would arm that re-read
// (unconfirmedCause). Readiness is released once the read's wait has ended (readEnded).
func TestAReadTheConnectionDroppedUnderSendsNoStreamReadOnceItsRecordArrives(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	unread, failed := &atomic.Bool{}, &atomic.Int64{}
	r := startHeldRead(t, kv, heldReadSetup{
		options: []kvwatch.Option{kvwatchtest.WithoutStreamProbe()},
		streams: unreadStreams{JetStream: kv.Streams(), unread: unread, failed: failed},
	})
	if r.w.Following() {
		t.Fatal("the read completed at its scan's end, before its watcher delivered the record stored after its create")
	}

	r.w.Disconnected()
	unread.Store(true)
	r.held.deliverLater()
	eventually(t, "the dropped read's wait to end and readiness to be released", r.w.Ready)
	if sent, rereads, completed := failed.Load(), len(r.timers.armed(readAgainAfter)), len(r.into.completions()); sent != 0 || rereads != 0 || completed != 0 {
		t.Fatalf("after the dropped read's record arrived: %d reads of the stream sent, %d re-reads armed, %d reads completed; want none of each",
			sent, rereads, completed)
	}
}

// A read replaced while its scan's end is held tells a cache that asks (ScanEnd) nothing when
// that end is released, here while the newer read's own scan is still under way: the cache hears
// the scan end of the newer read alone, once that read's end comes. A cache that counts what a
// read's scan delivers apart from what it delivers after the scan's end (store's role claim
// repair) would otherwise stop counting the newer read's scan at the replaced read's end.
func TestAReplacedReadsScanEndIsNotToldToTheCache(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "kept")
	into := newSeen()
	hooks := &scanEnds{seen: into}
	replaced, newer := newHeldEnd(t), newHeldEnd(t)
	w := kvwatch.New("test cache", scripted(kv, replaced.step()).handle(), hooks, kvwatchtest.WithoutStreamProbe(),
		kvwatch.WithScanIdleTimeout(time.Hour))
	t.Cleanup(w.Stop)
	w.Start()
	wait(t, replaced.reached, "the first read to deliver every record")
	if err := kvwatch.WatchOn(w, scripted(kv, newer.step()).handle()); err != nil {
		t.Fatalf("the newer read: %v", err)
	}
	wait(t, newer.reached, "the newer read to deliver every record")

	replaced.let()
	wait(t, replaced.handled, "the replaced read's end to be handled")
	if heard := hooks.ended(); len(heard) != 0 {
		t.Fatalf("the cache heard %d scan ends (%+v) while the newer read's scan is under way; want none: the replaced read's end is no end of the read under way",
			len(heard), heard)
	}

	newer.let()
	wait(t, newer.handled, "the newer read's end to be handled")
	reads, completed := into.reads(), into.completions()
	if heard := hooks.ended(); len(reads) != 2 || len(completed) != 1 || !slices.Equal(heard, reads[1:]) {
		t.Fatalf("after the newer read's end: the cache heard scan ends %+v, of reads %+v, %d completed; want the newer read's end alone, and its completion",
			heard, reads, len(completed))
	}
}

type scanEnds struct {
	*seen
	mu    sync.Mutex
	heard []kvwatch.Read
}

func (c *scanEnds) EndScan(read kvwatch.Read) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.heard = append(c.heard, read)
}

func (c *scanEnds) ended() []kvwatch.Read {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.heard)
}

// A read's wait past its scan's end for its newest record is measured from the moment that
// armWait records before it arms the wait: the wait's first signal, once the clock has moved by the
// idle timeout, ends the read, which is read again. The clock moves here as the wait is armed,
// inside its arm (WithScanIdleAfterFunc), so a moment recorded once the wait was armed would
// measure the wait from then and arm it again for the whole timeout.
func TestAReadsWaitPastItsScanIsMeasuredFromItsScansEnd(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "one")
	now := newClock()
	held := newCreatedThenWritten(t)
	timers := &pending{}
	idleAfter := timers.idleFunc()
	var arms atomic.Int32
	armedAsTheClockMoves := func(d time.Duration, f func()) kvwatch.Timer {
		if arms.Add(1) == 2 {
			now.advance(kvwatch.ScanIdleTimeout)
		}
		return idleAfter(d, f)
	}
	w := kvwatch.New("test cache", scripted(kv, held.step()).handle(), newSeen(), kvwatch.WithNow(now.Now),
		kvwatchtest.WithoutStreamProbe(), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(armedAsTheClockMoves))
	t.Cleanup(w.Stop)
	w.Start()
	testwait.Receive(t, "the read's watcher to receive its whole scan", held.scanned)
	putKeys(t, kv, "written-through")
	held.let()
	testwait.Receive(t, "the watch to hold the record stored after its create", held.holding)
	eventually(t, "the read to wait for the held record, or to complete", func() bool {
		return w.Following() || len(timers.idleWaits()) >= 2
	})
	if w.Following() {
		t.Fatal("the read completed at its scan's end, before its watcher delivered the record stored after its create")
	}

	timers.lastIdle(t).fire()
	eventually(t, "the read's wait to end with a re-read armed, or to be armed again", func() bool {
		return len(timers.armed(readAgainAfter)) == 1 || len(timers.idleWaits()) > 2
	})
	if rereads, waits := len(timers.armed(readAgainAfter)), len(timers.idleWaits()); rereads != 1 || waits != 2 {
		t.Fatalf("after the wait's first signal, the idle timeout past the scan's end: %d re-reads armed, %d idle waits armed; want one re-read and the two waits, none armed again",
			rereads, waits)
	}
}

// a.k has a record that the read's consumer has sent. Another listener then writes a.k once, before
// the read begins, and one more record leaves the stream's last sequence past a.k's: a key that the
// read does not watch, or a record that is purged. The read lists its keys at its scan's end, and
// a.k's older record paid for it there. The read still waits for a.k's newest record.
func TestAReadThatListsAtItsScansEndWaitsForItsNewestRecord(t *testing.T) {
	t.Parallel()
	putAgain := func(t *testing.T, kv bus.KeyValue) { putKeys(t, kv, "a.k") }
	deleted := func(t *testing.T, kv bus.KeyValue) {
		if err := kv.Delete("a.k"); err != nil {
			t.Fatalf("delete a.k: %v", err)
		}
	}
	unwatched := func(t *testing.T, _ *natsgo.Conn, kv bus.KeyValue) { putKeys(t, kv, "b.unwatched") }
	purged := func(t *testing.T, conn *natsgo.Conn, kv bus.KeyValue) {
		putKeys(t, kv, "c.gone")
		purgeKey(t, conn, "c.gone")
	}
	for _, row := range []struct {
		name, keys string
		older      func(*testing.T, bus.KeyValue)
		after      func(*testing.T, *natsgo.Conn, bus.KeyValue)
	}{
		{name: "a.k was deleted, an unwatched key follows", keys: "a.*", older: deleted, after: unwatched},
		{name: "a.k held an older value, an unwatched key follows", keys: "a.*", older: putAgain, after: unwatched},
		{name: "a.k was deleted, a purged record follows", keys: jetstream.AllKeys, older: deleted, after: purged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			conn, kv := bucket(t, uri)
			_, other := bucket(t, uri)
			putKeys(t, other, "a.k")
			row.older(t, other)
			paused := newPausedWatch(t, kv.Streams())
			into, timers := newSeen(), &pending{}
			w := kvwatch.New("test cache", scripted(kv, paused.stepOnceSent(row.keys, 2, func() {})).handle(), into, kvwatch.WithKeys(row.keys),
				kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatchtest.WithoutStreamProbe())
			t.Cleanup(w.Stop)
			w.Start()
			wait(t, paused.held.created, "the read's watch to pause its consumer")
			putKeys(t, other, "a.k")
			row.after(t, conn, other)
			paused.held.let()
			eventually(t, "the read to wait past its scan's end, or to complete", func() bool { return kvwatch.Waiting(w) || w.Following() })
			if w.Following() {
				t.Fatalf("the read completed with a.k at revision %d; the bucket has held it at revision 3 since before the read began", into.fenceOf(w, "a.k"))
			}
			paused.resume(t)
			eventually(t, "the read's completion", w.Following)
			if revision := into.fenceOf(w, "a.k"); !into.has("a.k") || revision != 3 {
				t.Fatalf("the completed read holds a.k %v, at revision %d; want it at revision 3", into.has("a.k"), revision)
			}
		})
	}
}
