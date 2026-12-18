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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readAgainAfter is the delay of the re-read a read that completes nothing arms (rereadDelay).
const readAgainAfter = 5 * time.Second

// newestUnread is the line a read logs when its read of the newest record of its keys fails.
const newestUnread = "test cache could not read the newest record of its keys once its scan ended; its cache is read again"

// newestUnreadRereadFailed is the line the re-read of such a read logs when its own watch fails: it
// names the failed newest-record read as its cause (newestUnreadCause).
const newestUnreadRereadFailed = "test cache re-read of a read that could not read the newest record of its keys failed; it is tried again"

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
// naming the bucket, and the bucket is read again after the re-read delay, under the failure's own
// cause, which a re-read whose watch fails names. A later re-read completes once the leader
// answers, and sweeps the row.
func TestAReadWhoseNewestRecordCannotBeReadCompletesNothingAndIsReadAgain(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	var fail atomic.Bool
	fail.Store(true)
	failedWatch := func(context.Context, jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		return nil, errors.New("planted: the re-read's watch was refused")
	}
	script := &scriptedKV{KeyValue: kv.WatchHandle(), legacy: leaderFailing{KeyValue: kv.Legacy(), real: kv, fail: &fail},
		streams: kv.Streams(), steps: []watchStep{nil, failedWatch}}
	into := newSeen()
	into.hold("gone")
	timers := &pending{}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", script.handle(), into, kvwatch.WithStreamProbeInterval(0), kvwatch.WithLogger(logger),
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

	timers.last(t, readAgainAfter).fire()
	if lines := matching(records(), "WARN", newestUnreadRereadFailed); len(lines) != 1 {
		t.Fatalf("the re-read whose watch failed was logged %v, want one WARN naming the failed newest-record read as its cause", lines)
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
	_, kv := bucket(t, testnats.URL(t))
	now := newClock()
	r := startHeldRead(t, kv, heldReadSetup{
		before:  func(into *seen) { into.hold("gone") },
		options: []kvwatch.Option{kvwatch.WithStreamProbeInterval(0), kvwatch.WithNow(now.Now)},
	})
	if r.w.Following() {
		t.Fatal("the read completed at its scan's end, before its watcher delivered the record stored after its create")
	}
	now.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	eventually(t, "the read to arm its re-read, or to complete", func() bool {
		return len(r.timers.armed(readAgainAfter)) == 1 || len(r.into.completions()) != 0
	})
	if r.w.Following() || !r.into.has("gone") || len(r.into.completions()) != 0 || !r.w.Ready() {
		t.Fatalf("after the idle wait expired with the record not delivered: Following %v, gone row kept %v, %d reads completed, Ready %v; want not following, the row kept, none completed, readiness released",
			r.w.Following(), r.into.has("gone"), len(r.into.completions()), r.w.Ready())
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

// A read that waits past its scan's end for the record stored after its create releases readiness
// only once it ends: WaitReady returns no sooner than the copy can be served (Servable). A caller
// that writes and then waits for readiness, as a listener's start does (WaitForCacheReady), would
// otherwise find a copy the read is still filling, which answers ErrRefilling.
func TestReadinessWaitsForAReadThatWaitsPastItsScan(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	r := startHeldRead(t, kv, heldReadSetup{options: []kvwatch.Option{kvwatch.WithStreamProbeInterval(0)}})
	if r.w.Following() {
		t.Fatal("the read completed at its scan's end, before its watcher delivered the record stored after its create")
	}
	if r.w.Ready() {
		t.Fatalf("readiness was released while the read waits for the held record (Servable: %v)", r.w.Servable())
	}
	r.held.deliverLater()
	if err := r.w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	if err := r.w.Servable(); err != nil {
		t.Fatalf("readiness was released with a copy that cannot be served: %v", err)
	}
}

// A cache that asks to hear a scan's end (ScanEnd) hears it after the scan's records and before a
// record stored while the read waited for it, and before the read completes.
func TestACacheHearsTheScanEndBetweenTheScanAndTheRecordsTheReadWaitsFor(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	var hooks *hookOrder
	r := startHeldRead(t, kv, heldReadSetup{
		cache: func(into *seen) kvwatch.Cache {
			hooks = &hookOrder{seen: into}
			return hooks
		},
		options: []kvwatch.Option{kvwatch.WithStreamProbeInterval(0)},
	})
	r.held.deliverLater()
	eventually(t, "the read's completion", r.w.Following)
	if got, want := hooks.order(), []string{"begin", "apply one", "scan end", "apply written-through", "complete"}; !slices.Equal(got, want) {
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
