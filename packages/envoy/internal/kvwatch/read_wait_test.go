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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const readAgainAfter time.Duration = kvwatch.RereadDelay

const newestUnread = "test cache could not read the newest record of its keys once its scan ended; its cache is read again"

const newestUnreadRereadFailed = "test cache re-read of a read that could not read the newest record of its keys failed; it is tried again"

type leaderReads struct {
	natsgo.KeyValue
	real  bus.KeyValue
	calls *atomic.Int32
	fail  *atomic.Bool
}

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
	w := kvwatch.New("test cache", script.handle(), into, kvwatch.WithKeys("a.*"), kvwatchtest.WithoutStreamProbe(), kvwatch.WithLogger(logger),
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
		kvwatchtest.WithoutStreamProbe(), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()

	wants := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute, time.Minute}
	armed := 0
	for i, want := range wants {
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
		if i < len(wants)-1 {
			next.fire()
		}
	}
	if !into.has("a.gone") {
		t.Fatalf("after %d failed reads the copy holds %v; want a.gone kept", len(wants), into.keyList())
	}
}
func TestAReadWhoseNewestRecordNeverArrivesIsReadAgainAtItsIdleWait(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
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
	now.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	eventually(t, "the read to arm its re-read and release readiness, or to complete", func() bool {
		return (len(r.timers.armed(readAgainAfter)) == 1 && r.w.Ready()) || len(r.into.completions()) != 0
	})
	if r.w.Following() || !r.into.has("gone") || len(r.into.completions()) != 0 {
		t.Fatalf("after the idle wait expired with the record not delivered: Following %v, gone row kept %v, %d reads completed; want not following, the row kept, none completed",
			r.w.Following(), r.into.has("gone"), len(r.into.completions()))
	}
}

func TestAWatcherOfSomeKeysWaitsOnlyForTheNewestRecordOfItsKeys(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "a.one", "b.unwatched")
	leader := newLeaderReads(kv)
	into := newSeen()
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(leader, kv.WatchHandle(), kv.Streams()), into, kvwatch.WithKeys("a.*"),
		kvwatchtest.WithoutStreamProbe(), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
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

func TestAReadThatAppliedItsStreamsLastRecordReadsNoNewestRecord(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "one", "two")
	leader := newLeaderReads(kv)
	w := kvwatch.New("test cache", bus.NewKeyValue(leader, kv.WatchHandle(), kv.Streams()), newSeen(), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read's completion", w.Following)
	if calls := leader.calls.Load(); calls != 0 {
		t.Fatalf("the read sent %d reads of its newest record from the leader, want none: its stream read found nothing past what it applied", calls)
	}
}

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
				kvwatchtest.WithoutStreamProbe(), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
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

// TestACopyWhoseWatchEndsBeforeARecordTheLeaderCannotReadIsNotComplete: the copy's watch ends its first
// delivery before the newest record, whose block the stream's leader cannot open. The copy is read again,
// and is complete once the leader reads the record.
func TestACopyWhoseWatchEndsBeforeARecordTheLeaderCannotReadIsNotComplete(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := bucket(t, url)
	putKeys(t, held, "one")
	unread := bustest.StartUnreadableKeys(t, url, testBucketName)
	unread.Fail(bustest.LastRead, testnats.KVSubject(testBucketName, ">"), -1)
	relayed := testnats.Connect(t, unread.URL())
	t.Cleanup(relayed.Close)
	kv, err := bus.OpenKeyValue(testwait.Context(t), relayed, jetStream(t, relayed), testBucketName)
	if err != nil {
		t.Fatalf("open the bucket through the relay: %v", err)
	}
	watches := &kvwatchtest.EarlyWatches{KeyValue: kv.WatchHandle()}
	watches.End(0)
	into := newSeen()
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), watches, kv.Streams()), into,
		kvwatchtest.WithoutStreamProbe(), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read to arm its re-read, or to complete", func() bool {
		return len(timers.armed(readAgainAfter)) == 1 || len(into.completions()) != 0
	})
	if w.Following() || len(into.completions()) != 0 {
		t.Fatalf("beside a record that the leader cannot read: Following %v, %d reads completed; want neither", w.Following(), len(into.completions()))
	}
	unread.Heal()
	timers.last(t, readAgainAfter).fire()
	eventually(t, "the re-read's completion", w.Following)
	if !into.has("one") {
		t.Fatal("the completed copy lacks the record")
	}
}

var notLeaderAnswers = []struct {
	name    string
	cluster *jetstream.ClusterInfo
}{
	{name: "a member during an election, naming no leader", cluster: &jetstream.ClusterInfo{Name: "envoy-nats",
		Replicas: []*jetstream.PeerInfo{{Name: "envoy-nats-0", Current: true}, {Name: "envoy-nats-1"}}}},
	{name: "the preferred member of a scale-up, naming another server leader among its peers", cluster: &jetstream.ClusterInfo{Name: "envoy-nats",
		Leader: "envoy-nats-0", Replicas: []*jetstream.PeerInfo{{Name: "envoy-nats-0", Current: true}, {Name: "envoy-nats-2"}}}},
	{name: "a member with no Raft node yet, naming itself alone", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "envoy-nats-1"}},
}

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
	info.Config.Replicas, info.Cluster = 3, k.cluster
	return staleStream{Stream: stream, info: &info}, nil
}

func TestReadinessWaitsForAReadThatWaitsPastItsScan(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	r := startHeldRead(t, kv, heldReadSetup{options: []kvwatch.Option{kvwatchtest.WithoutStreamProbe()}})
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

func TestACacheHearsTheScanEndBetweenTheScanAndTheRecordsTheReadWaitsFor(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	into := newSeen()
	hooks := &hookOrder{seen: into}
	r := startHeldRead(t, kv, heldReadSetup{into: into, cache: hooks, options: []kvwatch.Option{kvwatchtest.WithoutStreamProbe()}})
	r.held.deliverLater()
	eventually(t, "the read's completion", r.w.Following)
	if got, want := hooks.order(), []string{"begin", "apply one", "scan end", "apply written-through", "complete"}; !slices.Equal(got, want) {
		t.Fatalf("the cache's hooks ran %v, want %v", got, want)
	}
}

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
