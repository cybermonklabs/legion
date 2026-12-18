package kvwatch_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readAgainAfter is the delay of the re-read a read that completes nothing arms (rereadDelay).
const readAgainAfter = 5 * time.Second

// newestUnread is the line a read logs when its read of the newest record of its keys fails.
const newestUnread = "test cache could not read the newest record of its keys once its scan ended; its cache is read again"

// leaderFailing is a bucket's legacy handle whose read of the newest record of a pattern of keys
// from the stream's leader (bus.KeyValue.LastRevisionFromLeader) fails while fail is set, and is
// the real bucket's read otherwise.
type leaderFailing struct {
	natsgo.KeyValue
	real bus.KeyValue
	fail *atomic.Bool
}

func (k leaderFailing) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	if k.fail.Load() {
		return 0, errors.New("planted: the stream's leader did not answer")
	}
	return k.real.LastRevisionFromLeader(ctx, keys)
}

// A read whose read of the newest record of its keys fails, once its scan has ended, completes
// nothing: the copy keeps a row the bucket does not hold, the failure is logged once at WARN
// naming the bucket, and the bucket is read again after the re-read delay. That re-read completes
// once the leader answers, and sweeps the row.
func TestAReadWhoseNewestRecordCannotBeReadCompletesNothingAndIsReadAgain(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	var fail atomic.Bool
	fail.Store(true)
	handle := bus.NewKeyValue(leaderFailing{KeyValue: kv.Legacy(), real: kv, fail: &fail}, kv.WatchHandle(), kv.Streams())
	into := newSeen()
	into.hold("gone")
	timers := &pending{}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", handle, into, kvwatch.WithStreamProbeInterval(0), kvwatch.WithLogger(logger),
		kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read to arm its re-read, or to complete", func() bool {
		return len(timers.armed(readAgainAfter)) == 1 || len(into.completions()) != 0
	})
	if w.Following() || !into.has("gone") || len(into.completions()) != 0 {
		t.Fatalf("after the failed read of the newest record: Following %v, gone row kept %v, %d reads completed; want not following, the row kept, none completed",
			w.Following(), into.has("gone"), len(into.completions()))
	}
	if lines := matching(records(), "WARN", newestUnread); len(lines) != 1 || lines[0]["bucket"] != testBucketName {
		t.Fatalf("the failed read was logged %v, want one WARN naming bucket %s", lines, testBucketName)
	}

	fail.Store(false)
	timers.last(t, readAgainAfter).fire()
	eventually(t, "the re-read's completion", w.Following)
	if into.has("gone") || !into.has("one") {
		t.Fatalf("after the re-read: gone row %v, bucket's row %v; want the gone row swept, the bucket's kept", into.has("gone"), into.has("one"))
	}
}

// A read that waits past its scan's end for a record its consumer never delivers completes nothing
// when its idle wait expires, and the bucket is read again after the re-read delay; the copy keeps
// every row through it. The record is held back here; one a purge or an expiry removed from the
// stream before its delivery never comes either, and takes this branch.
func TestAReadWhoseNewestRecordNeverArrivesIsReadAgainAtItsIdleWait(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	held := newCreatedThenWritten(t)
	into := newSeen()
	into.hold("gone")
	timers := &pending{}
	now := newClock()
	w := kvwatch.New("test cache", scripted(kv, held.step()).handle(), into, kvwatch.WithStreamProbeInterval(0), kvwatch.WithNow(now.Now),
		kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	testwait.Receive(t, "the read's watcher to receive its whole scan", held.scanned)
	if _, err := kv.Put("written-through", []byte("1")); err != nil {
		t.Fatalf("put written-through: %v", err)
	}
	held.let()
	eventually(t, "the read to wait for the held record", func() bool { return len(timers.idleWaits()) >= 2 })

	now.advance(kvwatch.ScanIdleTimeout)
	timers.lastIdle(t).fire()
	eventually(t, "the read to arm its re-read, or to complete", func() bool {
		return len(timers.armed(readAgainAfter)) == 1 || len(into.completions()) != 0
	})
	if w.Following() || !into.has("gone") || len(into.completions()) != 0 {
		t.Fatalf("after the idle wait expired with the record not delivered: Following %v, gone row kept %v, %d reads completed; want not following, the row kept, none completed",
			w.Following(), into.has("gone"), len(into.completions()))
	}
}

// A watcher of some of the bucket's keys (WithKeys) waits, once its scan has ended, only for the
// newest record of the keys it watches. A key it does not watch, stored last so that it is the
// stream's LastSeq, is one its consumer never delivers, and the read completes without it,
// arming no wait beyond its scan's own.
func TestAWatcherOfSomeKeysWaitsOnlyForTheNewestRecordOfItsKeys(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "a.one", "b.unwatched")
	into := newSeen()
	timers := &pending{}
	w := kvwatch.New("test cache", kv, into, kvwatch.WithKeys("a.*"), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read to complete, or to wait past its scan's end", func() bool {
		return w.Following() || len(timers.idleWaits()) >= 2
	})
	if !w.Following() || len(timers.idleWaits()) != 1 {
		t.Fatalf("Following %v with %d idle waits armed; want the read complete with its scan's one wait: it waited for a record of a key it does not watch",
			w.Following(), len(timers.idleWaits()))
	}
	if !into.has("a.one") || into.has("b.unwatched") {
		t.Fatalf("the copy holds a.one %v, b.unwatched %v; want only the watched key", into.has("a.one"), into.has("b.unwatched"))
	}
}

// A cache that asks to hear a scan's end (ScanEnd) hears it after the scan's records and before a
// record stored while the read waited for it, and before the read completes.
func TestACacheHearsTheScanEndBetweenTheScanAndTheRecordsTheReadWaitsFor(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	held := newCreatedThenWritten(t)
	into := &hookOrder{seen: newSeen()}
	timers := &pending{}
	w := kvwatch.New("test cache", scripted(kv, held.step()).handle(), into, kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	testwait.Receive(t, "the read's watcher to receive its whole scan", held.scanned)
	if _, err := kv.Put("written-through", []byte("1")); err != nil {
		t.Fatalf("put written-through: %v", err)
	}
	held.let()
	eventually(t, "the read to wait for the held record", func() bool { return len(timers.idleWaits()) >= 2 })
	held.deliverLater()
	eventually(t, "the read's completion", w.Following)
	if got, want := into.order(), []string{"begin", "apply one", "scan end", "apply written-through", "complete"}; !slices.Equal(got, want) {
		t.Fatalf("the cache's hooks ran %v, want %v", got, want)
	}
}

// hookOrder is a seen that records, in order, each hook the watcher calls on it, ScanEnd's
// EndScan among them.
type hookOrder struct {
	*seen
	mu    sync.Mutex
	calls []string
}

func (c *hookOrder) note(call string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, call)
}

func (c *hookOrder) order() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

func (c *hookOrder) BeginRead(read kvwatch.Read) { c.note("begin"); c.seen.BeginRead(read) }

func (c *hookOrder) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	c.note("apply " + entry.Key)
	c.seen.Apply(entry, read)
}

func (c *hookOrder) EndScan(kvwatch.Read) { c.note("scan end") }

func (c *hookOrder) CompleteRead(read kvwatch.Read) { c.note("complete"); c.seen.CompleteRead(read) }
