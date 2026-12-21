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

// readAgainAfter is the delay of the re-read a read that completes nothing arms, by which the tests
// of this package find the re-reads they count. A read that counts toward ReadErr after another of
// its run waits longer (readIncomplete).
const readAgainAfter time.Duration = kvwatch.RereadDelay

// newestUnread is the line a read logs when its read of the newest record of its keys fails.
const newestUnread = "test cache could not read the newest record of its keys once its scan ended; its cache is read again"

// newestUnreadRereadFailed is the line the re-read of such a read logs when its own watch fails: it
// names the failed newest-record read as its cause (newestUnreadCause).
const newestUnreadRereadFailed = "test cache re-read of a read that could not read the newest record of its keys failed; it is tried again"

// leaderReads is a bucket's legacy handle that counts its reads of the newest record of a pattern
// of keys from the stream's leader (bus.KeyValue.LastRevisionFromLeader), which fail while fail is
// set and are the real bucket's read otherwise.
type leaderReads struct {
	natsgo.KeyValue
	real  bus.KeyValue
	calls *atomic.Int32
	fail  *atomic.Bool
}

// newLeaderReads is kv's legacy handle counting its leader reads, none failing yet.
func newLeaderReads(kv bus.KeyValue) leaderReads {
	return leaderReads{KeyValue: kv.Legacy(), real: kv, calls: &atomic.Int32{}, fail: &atomic.Bool{}}
}

func (k leaderReads) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	k.calls.Add(1)
	if k.fail.Load() {
		return 0, errors.New("planted: the stream's leader did not answer")
	}
	return k.real.LastRevisionFromLeader(ctx, keys)
}

// A read whose read of the newest record of its keys fails, once its scan has ended, completes
// nothing: the copy keeps a row the bucket does not hold, the failure is logged once at WARN
// naming the bucket, and the bucket is read again after the re-read delay, under the failure's own
// cause, which a re-read whose watch fails names. A later re-read completes once the leader
// answers, and sweeps the row. The watcher watches some keys and a key it does not watch is the
// stream's last, so its stream read after the scan finds a record past what it applied and the
// read reads its newest record from the leader.
func TestAReadWhoseNewestRecordCannotBeReadCompletesNothingAndIsReadAgain(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "a.one", "b.unwatched")
	leader := newLeaderReads(kv)
	leader.fail.Store(true)
	failedWatch := func(context.Context, jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		return nil, errors.New("planted: the re-read's watch was refused")
	}
	script := &scriptedKV{KeyValue: kv.WatchHandle(), legacy: leader, streams: kv.Streams(), steps: []watchStep{nil, failedWatch}}
	into := newSeen()
	into.hold("a.gone")
	timers := &pending{}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", script.handle(), into, kvwatch.WithKeys("a.*"), kvwatch.WithStreamProbeInterval(0), kvwatch.WithLogger(logger),
		kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read to arm its re-read, or to complete", func() bool {
		return len(timers.armed(readAgainAfter)) == 1 || len(into.completions()) != 0
	})
	if w.Following() || !into.has("a.gone") || len(into.completions()) != 0 {
		t.Fatalf("after the failed read of the newest record: Following %v, gone row kept %v, %d reads completed; want not following, the row kept, none completed",
			w.Following(), into.has("a.gone"), len(into.completions()))
	}
	if lines := matching(records(), "WARN", newestUnread); len(lines) != 1 || lines[0]["bucket"] != testBucketName {
		t.Fatalf("the failed read was logged %v, want one WARN naming bucket %s", lines, testBucketName)
	}

	timers.last(t, readAgainAfter).fire()
	if lines := matching(records(), "WARN", newestUnreadRereadFailed); len(lines) != 1 {
		t.Fatalf("the re-read whose watch failed was logged %v, want one WARN naming the failed newest-record read as its cause", lines)
	}
	leader.fail.Store(false)
	timers.last(t, readAgainAfter).fire()
	eventually(t, "the re-read's completion", w.Following)
	if into.has("a.gone") || !into.has("a.one") {
		t.Fatalf("after the re-read: gone row %v, bucket's row %v; want the gone row swept, the bucket's kept", into.has("a.gone"), into.has("a.one"))
	}
}

// A run of reads whose newest record cannot be read is read again less and less often: 5, 10, 20
// and 40 s apart, then once a minute, so a bucket whose newest record no read can read is not read
// every 5 s for as long as that lasts. Nothing is removed and no read completes meanwhile. The
// watcher's scan idle waits are kept apart (idleFunc) and its stream probe is off, so every wait it
// arms through afterFunc is a re-read.
func TestReadsWhoseNewestRecordCannotBeReadAreReadAgainLessOften(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "a.one", "b.unwatched")
	leader := newLeaderReads(kv)
	leader.fail.Store(true)
	into := newSeen()
	into.hold("a.gone")
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(leader, kv.WatchHandle(), kv.Streams()), into, kvwatch.WithKeys("a.*"),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()

	armed := 0
	for i, want := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute} {
		eventually(t, "the failed read to arm its re-read, or a read to complete", func() bool {
			return len(timers.all()) > armed || len(into.completions()) != 0
		})
		waits := timers.all()
		if done := len(into.completions()); done != 0 || len(waits) != armed+1 {
			t.Fatalf("after failed read %d: %d reads completed, %d re-reads armed; want none completed and one re-read more", i+1, done, len(waits)-armed)
		}
		next := waits[armed]
		if next.delay != want {
			t.Fatalf("re-read %d of the run waits %v, want %v", i+1, next.delay, want)
		}
		armed = len(waits)
		next.fire()
	}
	if done := len(into.completions()); done != 0 || !into.has("a.gone") {
		t.Fatalf("after six failed reads: %d completed, the copy holds %v; want none completed and a.gone kept", done, into.keyList())
	}
}

// A read that waits past its scan's end for a record its consumer never delivers completes nothing
// when its idle wait expires, and the bucket is read again after the re-read delay; the copy keeps
// every row through it, and readiness is released once the read has ended. The record is held back
// here; one a purge or an expiry removed from the stream before its delivery never comes either,
// and takes this branch. The wait is measured from the scan's end, which consume records before
// the wait is armed, so the clock moved once the wait is armed expires it.
func TestAReadWhoseNewestRecordNeverArrivesIsReadAgainAtItsIdleWait(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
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
	now.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	// The re-read is armed (readAgainLater) before readiness is released (readEnded): the row
	// waits for both, or for a completion.
	eventually(t, "the read to arm its re-read and release readiness, or to complete", func() bool {
		return (len(r.timers.armed(readAgainAfter)) == 1 && r.w.Ready()) || len(r.into.completions()) != 0
	})
	if r.w.Following() || !r.into.has("gone") || len(r.into.completions()) != 0 {
		t.Fatalf("after the idle wait expired with the record not delivered: Following %v, gone row kept %v, %d reads completed; want not following, the row kept, none completed",
			r.w.Following(), r.into.has("gone"), len(r.into.completions()))
	}
}

// A watcher of some of the bucket's keys (WithKeys) waits, once its scan has ended, only for the
// newest record of the keys it watches. A key it does not watch, stored last so that it is the
// stream's LastSeq, is one its consumer never delivers: the read reads the newest record of its
// own keys from the leader, once, and completes without it, arming no wait beyond its scan's own.
func TestAWatcherOfSomeKeysWaitsOnlyForTheNewestRecordOfItsKeys(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "a.one", "b.unwatched")
	leader := newLeaderReads(kv)
	into := newSeen()
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(leader, kv.WatchHandle(), kv.Streams()), into, kvwatch.WithKeys("a.*"),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read to complete, or to wait past its scan's end", func() bool {
		return w.Following() || len(timers.idleWaits()) >= 2
	})
	if !w.Following() || len(timers.idleWaits()) != 1 || leader.calls.Load() != 1 {
		t.Fatalf("Following %v with %d idle waits armed after %d leader reads; want the read complete with its scan's one wait after one: it waited for a record of a key it does not watch",
			w.Following(), len(timers.idleWaits()), leader.calls.Load())
	}
	if !into.has("a.one") || into.has("b.unwatched") {
		t.Fatalf("the copy holds a.one %v, b.unwatched %v; want only the watched key", into.has("a.one"), into.has("b.unwatched"))
	}
}

// A read whose stream read after its scan finds no record past what the read applied, in an answer
// the stream's leader gave (a standalone server names itself), holds every record stored before its
// scan ended, and completes with no read of its newest record from the stream's leader: a request
// per read that a bucket nobody wrote during the read needs no more of than the read's own stream
// read.
func TestAReadThatAppliedItsStreamsLastRecordReadsNoNewestRecord(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "one", "two")
	leader := newLeaderReads(kv)
	w := kvwatch.New("test cache", bus.NewKeyValue(leader, kv.WatchHandle(), kv.Streams()), newSeen(), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read's completion", w.Following)
	if calls := leader.calls.Load(); calls != 0 {
		t.Fatalf("the read sent %d reads of its newest record from the leader, want none: its stream read found nothing past what it applied", calls)
	}
}

// A stream read that a copy of the stream other than its leader answered vouches for no read
// (notLeaderAnswers names the shapes). A read whose post-scan stream read came from such a copy
// reads its newest record from the leader although that answer's last sequence is at or below what
// it applied. The leader read is made to fail here, so a read that trusted the copy's answer shows
// in the copy: it would complete and sweep. As it is, the read completes nothing, keeps every row
// and is read again.
func TestAStreamReadAnotherCopyAnsweredVouchesForNoRead(t *testing.T) {
	t.Parallel()
	for _, answered := range notLeaderAnswers {
		t.Run(answered.name, func(t *testing.T) {
			t.Parallel()
			_, kv := bucket(t, testnats.URL(t))
			putKeys(t, kv, "one")
			leader := newLeaderReads(kv)
			leader.fail.Store(true)
			into := newSeen()
			into.hold("gone")
			timers := &pending{}
			copyAnswers := answeredBy{JetStream: kv.Streams(), cluster: answered.cluster}
			w := kvwatch.New("test cache", bus.NewKeyValue(leader, kv.WatchHandle(), copyAnswers), into,
				kvwatch.WithStreamProbeInterval(0), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
			t.Cleanup(w.Stop)
			w.Start()
			eventually(t, "the read to arm its re-read, or to complete", func() bool {
				return len(timers.armed(readAgainAfter)) == 1 || len(into.completions()) != 0
			})
			if calls, completed := leader.calls.Load(), len(into.completions()); calls != 1 || completed != 0 || !into.has("gone") || w.Following() {
				t.Fatalf("after a post-scan stream read another copy answered: %d leader reads, %d reads completed, gone row kept %v, Following %v; want one leader read, none completed, the row kept, not following",
					calls, completed, into.has("gone"), w.Following())
			}
		})
	}
}

// notLeaderAnswers are the two shapes in which nats-server v2.15.4 answers a stream read from a
// copy of the stream other than its leader (bus.StreamState.FromLeader): a member answering from
// its own store during an election names no leader and lists itself; the preferred member of a
// scale-up from one copy, which answers while another server already leads (as when the listener
// raises its buckets' copies), names that leader among its peers. Either store's last sequence can
// lack a write the stream acknowledged.
var notLeaderAnswers = []struct {
	name    string
	cluster *jetstream.ClusterInfo
}{
	{name: "a member during an election, naming no leader", cluster: &jetstream.ClusterInfo{Name: "envoy-nats",
		Replicas: []*jetstream.PeerInfo{{Name: "envoy-nats-0", Current: true}, {Name: "envoy-nats-1"}}}},
	{name: "the preferred member of a scale-up, naming another server leader among its peers", cluster: &jetstream.ClusterInfo{Name: "envoy-nats",
		Leader: "envoy-nats-0", Replicas: []*jetstream.PeerInfo{{Name: "envoy-nats-0", Current: true}, {Name: "envoy-nats-2"}}}},
}

// answeredBy is a JetStream whose reads of the bucket's stream answer as a copy that names cluster
// answers: the stream's own state, with that cluster.
type answeredBy struct {
	jetstream.JetStream
	cluster *jetstream.ClusterInfo
}

func (k answeredBy) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := k.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	info := *stream.CachedInfo()
	info.Cluster = k.cluster
	return staleStream{Stream: stream, info: &info}, nil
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
	into := newSeen()
	hooks := &hookOrder{seen: into}
	r := startHeldRead(t, kv, heldReadSetup{into: into, cache: hooks, options: []kvwatch.Option{kvwatch.WithStreamProbeInterval(0)}})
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
