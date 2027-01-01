package kvwatch_test

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	probeEvery        = 2 * time.Second
	rereadNow         = time.Duration(0)
	staleConfirmation = 5 * time.Second

	recreatedUnderWatcher = "test cache bucket was recreated under its watcher; its cache stops following and is re-read from the new bucket, kept until the read completes"
	deletedUnderWatcher   = "test cache bucket was deleted under its watcher; its cache stops following and is kept until the bucket is created again and read"
)

type pending struct {
	mu    sync.Mutex
	waits []*pendingWait
	idles []*pendingWait
}

type pendingWait struct {
	delay   time.Duration
	fire    func()
	stopped atomic.Bool
}

func (w *pendingWait) Stop() bool {
	w.stopped.Store(true)
	return true
}

func (p *pending) afterFunc() kvwatch.AfterFunc {
	return func(d time.Duration, f func()) kvwatch.Timer {
		p.mu.Lock()
		defer p.mu.Unlock()
		armed := &pendingWait{delay: d, fire: f}
		p.waits = append(p.waits, armed)
		return armed
	}
}

func (p *pending) idleFunc() kvwatch.AfterFunc {
	return func(d time.Duration, f func()) kvwatch.Timer {
		p.mu.Lock()
		defer p.mu.Unlock()
		armed := &pendingWait{delay: d, fire: f}
		p.idles = append(p.idles, armed)
		return armed
	}
}

func (p *pending) idleWaits() []*pendingWait {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.idles)
}

func (p *pending) lastIdle(t *testing.T) *pendingWait {
	t.Helper()
	idles := p.idleWaits()
	if len(idles) == 0 {
		t.Fatal("the watcher armed no scan idle wait")
	}
	return idles[len(idles)-1]
}

func (p *pending) armed(d time.Duration) []*pendingWait {
	p.mu.Lock()
	defer p.mu.Unlock()
	var found []*pendingWait
	for _, armed := range p.waits {
		if armed.delay == d {
			found = append(found, armed)
		}
	}
	return found
}

func (p *pending) last(t *testing.T, d time.Duration) *pendingWait {
	t.Helper()
	armed := p.armed(d)
	if len(armed) == 0 {
		t.Fatalf("the watcher armed no wait of %v", d)
	}
	return armed[len(armed)-1]
}

func (p *pending) lastBut(t *testing.T, skip ...time.Duration) *pendingWait {
	t.Helper()
	p.mu.Lock()
	waits := slices.Clone(p.waits)
	p.mu.Unlock()
	for i := len(waits) - 1; i >= 0; i-- {
		if !slices.Contains(skip, waits[i].delay) {
			return waits[i]
		}
	}
	t.Fatalf("the watcher armed no wait but of %v", skip)
	return nil
}

type countingKV struct {
	jetstream.JetStream
	statuses atomic.Int32
}

func (k *countingKV) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	k.statuses.Add(1)
	return k.JetStream.Stream(ctx, name)
}

func (k *countingKV) reads() int { return int(k.statuses.Load()) }

func injecting(records <-chan jetstream.KeyValueEntry) watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			for {
				select {
				case entry, ok := <-watcher.Updates():
					if !ok {
						return
					}
					updates <- entry
				case entry := <-records:
					updates <- entry
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

func offerRecord(t *testing.T, records chan<- jetstream.KeyValueEntry, entry jetstream.KeyValueEntry) {
	t.Helper()
	offer(t, "the injecting watch to accept "+entry.Key(), records, entry)
}

func offer(t *testing.T, what string, ch chan<- jetstream.KeyValueEntry, entry jetstream.KeyValueEntry) {
	t.Helper()
	eventually(t, what, func() bool {
		select {
		case ch <- entry:
			return true
		default:
			return false
		}
	})
}

func recreate(t *testing.T, conn *natsgo.Conn, keys ...string) natsgo.KeyValue {
	t.Helper()
	js := jetStream(t, conn)
	deleteTestBucket(t, js)
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	for _, key := range keys {
		if _, err := recreated.Put(key, []byte("new")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	return recreated
}

func readWholeInEpochOne(t *testing.T, w *kvwatch.Watcher, into *seen, kept, swept string) {
	t.Helper()
	eventually(t, "the recreated bucket's read to complete", w.Following)
	if !into.has(kept) || into.has(swept) || w.Epoch() != 1 {
		t.Fatalf("after the re-read: %s %v, %s %v, Epoch %d; want the new bucket's key only, in epoch 1",
			kept, into.has(kept), swept, into.has(swept), w.Epoch())
	}
	reads, done := into.reads(), into.completions()
	if len(reads) != 2 || !reads[1].Recreated || reads[1].Epoch != 1 || len(done) != 2 || done[1].Epoch != 1 {
		t.Fatalf("reads begun %+v, completed %+v; want the first and one recreated read of epoch 1, both completed", reads, done)
	}
}

func TestAProbeOfTheSameStreamOnlyConfirmsIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	counted := &countingKV{JetStream: kv.Streams()}
	into := newSeen()
	now := newClock()
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), counted), into,
		kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc(timers.afterFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	if probes := len(timers.armed(probeEvery)); probes != 1 {
		t.Fatalf("the first read armed %d stream probes of %v, want one", probes, probeEvery)
	}

	now.advance(time.Minute)
	before := counted.reads()
	timers.last(t, probeEvery).fire()
	if got := counted.reads() - before; got != 1 {
		t.Fatalf("the probe read the stream %d times, want once", got)
	}
	if !w.Following() || len(into.reads()) != 1 || len(timers.armed(rereadNow)) != 0 || len(timers.armed(probeEvery)) != 2 {
		t.Fatalf("after a probe of the same stream: Following %v, %d reads begun, %d re-reads armed, %d probes armed; want following, one read, no re-read, the next probe armed",
			w.Following(), len(into.reads()), len(timers.armed(rereadNow)), len(timers.armed(probeEvery)))
	}

	if _, err := kv.Put("after-the-probe", []byte("1")); err != nil {
		t.Fatalf("put: %v", err)
	}
	eventually(t, "the record written after the probe", func() bool { return into.has("after-the-probe") })
	if got := counted.reads() - before; got != 1 {
		t.Fatalf("the stream was read %d times in all after the probe, want only the probe's: its confirmation was fresh for the record", got)
	}
}

func TestARecordOnAnOldConfirmationWaitsForAReadOfTheStream(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	counted := &countingKV{JetStream: kv.Streams()}
	var mu sync.Mutex
	readsAt := map[string]int{}
	into := withApply{seen: newSeen(), before: func(entry natsgo.KeyValueEntry) {
		mu.Lock()
		defer mu.Unlock()
		readsAt[entry.Key()] = counted.reads()
	}}
	readsBefore := func(key string) int {
		mu.Lock()
		defer mu.Unlock()
		return readsAt[key]
	}
	now := newClock()
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), counted), into,
		kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc((&pending{}).afterFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	base := counted.reads()

	put := func(key string) {
		t.Helper()
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		eventually(t, key+" to be applied", func() bool { return into.has(key) })
	}
	put("fresh")
	if got := readsBefore("fresh") - base; got != 0 {
		t.Fatalf("a record on a fresh confirmation waited for %d reads of the stream, want none", got)
	}
	now.advance(staleConfirmation)
	put("stale")
	if got := readsBefore("stale") - base; got != 1 || !w.Following() {
		t.Fatalf("a record on a %v-old confirmation was applied after %d reads of the stream, Following %v; want one read before it, still following",
			staleConfirmation, got, w.Following())
	}
	put("confirmed-again")
	if got := readsBefore("confirmed-again") - base; got != 1 {
		t.Fatalf("a record after the gate's read was applied after %d reads of the stream in all, want only that one", got)
	}
}

func TestARecordFromARecreatedBucketIsAppliedOnlyOnceTheCopyStoppedFollowing(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	if _, err := kv.Put("ghost", []byte("old")); err != nil {
		t.Fatalf("put: %v", err)
	}
	records := make(chan jetstream.KeyValueEntry)
	var (
		w           *kvwatch.Watcher
		mu          sync.Mutex
		followingAt = map[string]bool{}
	)
	into := newSeen()
	cache := withApply{seen: into, before: func(entry natsgo.KeyValueEntry) {
		following := w.Following()
		mu.Lock()
		defer mu.Unlock()
		followingAt[entry.Key()] = following
	}}
	now := newClock()
	timers := &pending{}
	w = kvwatch.New("test cache", scripted(kv, injecting(records)).handle(), cache,
		kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc(timers.afterFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)

	recreated := recreate(t, conn, "fresh")
	entry := jetStreamEntry(t, wrap(t, conn, recreated), "fresh")
	now.advance(staleConfirmation)
	offerRecord(t, records, entry)
	eventually(t, "the new bucket's record to be applied", func() bool { return into.has("fresh") })
	mu.Lock()
	whileFollowing := followingAt["fresh"]
	mu.Unlock()
	if whileFollowing || w.Following() {
		t.Fatalf("the new bucket's record was applied with Following %v (now %v); want the copy stopped following first", whileFollowing, w.Following())
	}
	if rereads := len(timers.armed(rereadNow)); rereads != 1 || len(into.reads()) != 1 {
		t.Fatalf("after the record: %d re-reads armed, %d reads begun; want one re-read armed, not yet begun", rereads, len(into.reads()))
	}

	timers.last(t, rereadNow).fire()
	readWholeInEpochOne(t, w, into, "fresh", "ghost")
}

func TestAProbeThatFindsANewStreamReadsTheNewBucketInANewEpoch(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	if _, err := kv.Put("ghost", []byte("old")); err != nil {
		t.Fatalf("put: %v", err)
	}
	into := newSeen()
	timers := &pending{}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", kv, into, kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithLogger(logger))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)

	recreate(t, conn, "fresh")
	timers.last(t, probeEvery).fire()
	if w.Following() || !into.has("ghost") || w.NeedsRead() {
		t.Fatalf("after the probe found a new stream: Following %v, ghost kept %v, NeedsRead %v; want not following, the copy kept, a re-read due",
			w.Following(), into.has("ghost"), w.NeedsRead())
	}
	timers.last(t, probeEvery).fire()
	if rereads := len(timers.armed(rereadNow)); rereads != 1 || len(into.reads()) != 1 {
		t.Fatalf("two probes of the new stream armed %d re-reads and began %d reads, want one re-read armed, not yet begun", rereads, len(into.reads()))
	}
	if lines := matching(records(), "INFO", recreatedUnderWatcher); len(lines) != 1 || lines[0]["bucket"] != testBucketName {
		t.Fatalf("the recreate was logged %v, want one INFO line naming bucket %s", lines, testBucketName)
	}

	timers.last(t, rereadNow).fire()
	readWholeInEpochOne(t, w, into, "fresh", "ghost")
}

func TestAProbeReadsABucketDeletedThenCreatedAgainOnceItIsBack(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	if _, err := kv.Put("ghost", []byte("old")); err != nil {
		t.Fatalf("put: %v", err)
	}
	into := newSeen()
	timers := &pending{}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", kv, into, kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithLogger(logger))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)

	js := jetStream(t, conn)
	deleteTestBucket(t, js)
	timers.last(t, probeEvery).fire()
	timers.last(t, probeEvery).fire()
	if w.Following() || !into.has("ghost") || len(timers.armed(rereadNow)) != 0 {
		t.Fatalf("after two probes of the deleted bucket: Following %v, ghost kept %v, %d re-reads armed; want not following, the copy kept, no re-read",
			w.Following(), into.has("ghost"), len(timers.armed(rereadNow)))
	}
	if lines := matching(records(), "INFO", deletedUnderWatcher); len(lines) != 1 {
		t.Fatalf("the delete was logged %v, want one INFO line", lines)
	}

	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	if _, err := recreated.Put("fresh", []byte("new")); err != nil {
		t.Fatalf("put: %v", err)
	}
	timers.last(t, probeEvery).fire()
	if rereads := len(timers.armed(rereadNow)); rereads != 1 {
		t.Fatalf("the probe of the bucket created again armed %d re-reads, want one", rereads)
	}
	timers.last(t, rereadNow).fire()
	readWholeInEpochOne(t, w, into, "fresh", "ghost")
}

func TestStopAndANewerWatchDisarmTheProbe(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	counted := &countingKV{JetStream: kv.Streams()}
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), counted), newSeen(), kvwatch.WithAfterFunc(timers.afterFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	replaced := timers.last(t, probeEvery)

	if err := kvwatch.WatchOn(w, bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), counted)); err != nil {
		t.Fatalf("the newer watch: %v", err)
	}
	eventually(t, "the newer read's completion", w.Following)
	current := timers.last(t, probeEvery)
	if current == replaced || !replaced.stopped.Load() {
		t.Fatalf("after a newer watch: its own probe armed %v, the replaced one stopped %v; want both", current != replaced, replaced.stopped.Load())
	}
	before, probes := counted.reads(), len(timers.armed(probeEvery))
	replaced.fire()
	if counted.reads() != before || len(timers.armed(probeEvery)) != probes {
		t.Fatal("the replaced generation's probe read the stream or armed another probe")
	}

	w.Stop()
	if !current.stopped.Load() {
		t.Fatal("Stop left the probe armed")
	}
	current.fire()
	if counted.reads() != before || len(timers.armed(probeEvery)) != probes {
		t.Fatal("a probe after Stop read the stream or armed another probe")
	}
}

func TestACompletionWhoseStreamChangedUnderTheScanSweepsNothing(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	if _, err := kv.Put("ghost", []byte("old")); err != nil {
		t.Fatalf("put: %v", err)
	}
	into := newSeen()
	into.hold("held-by-the-copy")
	timers := &pending{}
	held := newHeldEnd(t)
	w := kvwatch.New("test cache", scripted(kv, held.step()).handle(), into, kvwatch.WithAfterFunc(timers.afterFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	wait(t, held.reached, "the first read to deliver every record")

	recreate(t, conn, "fresh")
	held.let()
	wait(t, held.handled, "the first read's end to be handled")
	if len(into.completions()) != 0 || !into.has("held-by-the-copy") || !into.has("ghost") || w.Following() {
		t.Fatalf("after the scan ended on a recreated bucket: %d reads completed, held key kept %v, ghost kept %v, Following %v; want none completed, everything kept, not following",
			len(into.completions()), into.has("held-by-the-copy"), into.has("ghost"), w.Following())
	}
	if rereads := len(timers.armed(rereadNow)); rereads != 1 || len(into.reads()) != 1 {
		t.Fatalf("%d re-reads armed and %d reads begun, want one re-read armed, not yet begun", rereads, len(into.reads()))
	}

	timers.last(t, rereadNow).fire()
	eventually(t, "the recreated bucket's read to complete", w.Following)
	if !into.has("fresh") || into.has("ghost") || into.has("held-by-the-copy") || w.Epoch() != 1 {
		t.Fatalf("after the re-read: fresh %v, ghost %v, held key %v, Epoch %d; want the new bucket's key only, in epoch 1",
			into.has("fresh"), into.has("ghost"), into.has("held-by-the-copy"), w.Epoch())
	}
	if done := into.completions(); len(done) != 1 || done[0].Epoch != 1 || !done[0].Recreated {
		t.Fatalf("reads completed %+v, want only the recreated bucket's, of epoch 1", done)
	}
}

type heldStreams struct {
	jetstream.JetStream
	count atomic.Int32
	mu    sync.Mutex
	held  chan struct{}
	fail  error
	other string
}

func (k *heldStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	k.count.Add(1)
	k.mu.Lock()
	held, fail := k.held, k.fail
	name = cmp.Or(k.other, name)
	k.mu.Unlock()
	if held != nil {
		select {
		case <-held:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if fail != nil {
		return nil, fail
	}
	return k.JetStream.Stream(ctx, name)
}

func (k *heldStreams) reads() int { return int(k.count.Load()) }

func (k *heldStreams) hold(t *testing.T) (let func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	held := make(chan struct{})
	k.held = held
	var once sync.Once
	let = func() {
		once.Do(func() {
			k.mu.Lock()
			k.held = nil
			k.mu.Unlock()
			close(held)
		})
	}
	t.Cleanup(let)
	return let
}

func (k *heldStreams) refuse(err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.fail, k.other = err, ""
}

func (k *heldStreams) answerOf(other string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.other = other
}

func (k *heldStreams) handle(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), k)
}

func anotherBucketsStream(t *testing.T, conn *natsgo.Conn) string {
	t.Helper()
	const bucket = "kvwatch-test-other-stream"
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: bucket}); err != nil {
		t.Fatalf("create %s: %v", bucket, err)
	}
	return "KV_" + bucket
}

func waitingInTheGate(id uint64) bool {
	header, stack, _ := strings.Cut(traceOf(id), "\n")
	return strings.Contains(header, "[chan receive") &&
		strings.HasPrefix(stack, "github.com/sjawhar/envoy/internal/kvwatch.(*Watcher).applyCurrent(")
}

func TestRecordsShareOneStalledReadOfTheStream(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	streams := &heldStreams{JetStream: kv.Streams()}
	into := newSeen()
	now := newClock()
	w := kvwatch.New("test cache", streams.handle(kv), into,
		kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc((&pending{}).afterFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	base := streams.reads()
	put := func(key string) {
		t.Helper()
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	waitApplied := func(what string, keys ...string) {
		t.Helper()
		testwait.Until(t, what, func() ([]string, bool) {
			var missing []string
			for _, key := range keys {
				if !into.has(key) {
					missing = append(missing, key)
				}
			}
			return missing, len(missing) == 0
		})
	}

	let := streams.hold(t)
	now.advance(staleConfirmation)
	put("first")
	testwait.Until(t, "the first record's read of the stream", func() (int, bool) {
		reads := streams.reads()
		return reads, reads == base+1
	})
	put("second")
	put("third")
	if into.has("first") || into.has("second") || into.has("third") {
		t.Fatal("a record was applied while the read of the stream it waits for was still held")
	}
	now.advance(10 * time.Second)
	let()
	waitApplied("the records held behind the read", "first", "second", "third")
	if got := streams.reads() - base; got != 1 || !w.Following() {
		t.Fatalf("three records were applied after %d reads of the stream, Following %v; want the one read they shared, still following", got, w.Following())
	}

	put("fourth")
	waitApplied("a record within the probe interval of the read", "fourth")
	if got := streams.reads() - base; got != 1 {
		t.Fatalf("a record within the probe interval of the last read sent another: %d reads in all, want 1", got)
	}
	now.advance(probeEvery + time.Second)
	put("fifth")
	waitApplied("a record past the probe interval", "fifth")
	if got := streams.reads() - base; got != 2 {
		t.Fatalf("a record past the probe interval of the last read was applied after %d reads in all, want 2", got)
	}
}

func TestAFailedReadOfTheStreamIsNotRetriedPerRecord(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	streams := &heldStreams{JetStream: kv.Streams()}
	into := newSeen()
	now := newClock()
	w := kvwatch.New("test cache", streams.handle(kv), into,
		kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc((&pending{}).afterFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	base := streams.reads()
	put := func(key string) {
		t.Helper()
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		eventually(t, key+" to be applied", func() bool { return into.has(key) })
	}

	streams.refuse(errors.New("stream info refused"))
	now.advance(staleConfirmation)
	for _, key := range []string{"first", "second", "third"} {
		put(key)
	}
	if got := streams.reads() - base; got != 1 || !w.Following() {
		t.Fatalf("three records on an old confirmation sent %d reads of a stream that refuses them, Following %v; want one, still following", got, w.Following())
	}
	now.advance(probeEvery + time.Second)
	put("past-the-interval")
	if got := streams.reads() - base; got != 2 {
		t.Fatalf("a record past the probe interval of the failed read was applied after %d reads in all, want 2", got)
	}
}

func TestARecordWaitsForTheProbesReadInFlight(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	if _, err := kv.Put("ghost", []byte("old")); err != nil {
		t.Fatalf("put: %v", err)
	}
	records := make(chan jetstream.KeyValueEntry)
	var (
		w           *kvwatch.Watcher
		mu          sync.Mutex
		followingAt = map[string]bool{}
	)
	into := newSeen()
	reading := make(chan uint64, 1)
	var firstApply sync.Once
	cache := withApply{seen: into, before: func(entry natsgo.KeyValueEntry) {
		firstApply.Do(func() { reading <- goroutinetest.ID() })
		following := w.Following()
		mu.Lock()
		defer mu.Unlock()
		followingAt[entry.Key()] = following
	}}
	now := newClock()
	timers := &pending{}
	handle := scripted(kv, injecting(records))
	streams := &heldStreams{JetStream: handle.streams}
	handle.streams = streams
	w = kvwatch.New("test cache", handle.handle(), cache,
		kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc(timers.afterFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	consumeID := testwait.Receive(t, "the first watcher's first apply", reading)
	eventually(t, "the first read's completion", w.Following)

	recreated := recreate(t, conn, "fresh")
	entry := jetStreamEntry(t, wrap(t, conn, recreated), "fresh")
	base := streams.reads()
	let := streams.hold(t)
	now.advance(staleConfirmation)
	probed := make(chan struct{})
	probe := timers.last(t, probeEvery)
	go func() {
		defer close(probed)
		probe.fire()
	}()
	testwait.Until(t, "the probe's read of the stream", func() (int, bool) {
		n := streams.reads()
		return n, n == base+1
	})
	offerRecord(t, records, entry)
	eventually(t, "the record to wait in the gate", func() bool { return waitingInTheGate(consumeID) })
	if into.has("fresh") {
		t.Fatal("the record was applied while the probe's read was in flight")
	}
	let()
	wait(t, probed, "the probe to end")
	eventually(t, "the new bucket's record to be applied", func() bool { return into.has("fresh") })
	mu.Lock()
	whileFollowing := followingAt["fresh"]
	mu.Unlock()
	if whileFollowing || w.Following() {
		t.Fatalf("the new bucket's record was applied with Following %v (now %v); want the copy stopped following first", whileFollowing, w.Following())
	}
	if got := streams.reads() - base; got != 1 {
		t.Fatalf("the stream was read %d times, want only the probe's read the record waited for", got)
	}

	timers.last(t, rereadNow).fire()
	readWholeInEpochOne(t, w, into, "fresh", "ghost")
}

func TestReadsOfTheStreamThatKeepFailingEndFollowingPastTheStaleBound(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(streams *heldStreams, other string){
		"no answer":                   func(streams *heldStreams, _ string) { streams.refuse(errors.New("stream info refused")) },
		"an answer of another stream": func(streams *heldStreams, other string) { streams.answerOf(other) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			failingReadsEndFollowing(t, fail)
		})
	}
}

func failingReadsEndFollowing(t *testing.T, fail func(streams *heldStreams, other string)) {
	t.Helper()
	const (
		bound       = time.Minute
		rereadAfter = 5 * time.Second
		stopped     = "test cache could not read its bucket's stream for longer than its stale bound; its cache stops following and is re-read once the stream answers"
	)
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	other := anotherBucketsStream(t, conn)
	streams := &heldStreams{JetStream: kv.Streams()}
	into := newSeen()
	now := newClock()
	timers := &pending{}
	logger, logs := jsonLogger(t)
	w := kvwatch.New("test cache", streams.handle(kv), into, kvwatch.WithNow(now.Now),
		kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithStaleBound(bound), kvwatch.WithLogger(logger))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	probe := func() { timers.last(t, probeEvery).fire() }

	fail(streams, other)
	probe()
	if err := w.Check(); err == nil || bus.BucketMissing(err) || w.Err() != nil {
		t.Fatalf("Check on a failed read = %v and Err = %v, want an error that names no missing bucket, and no end of the watcher", err, w.Err())
	}
	now.advance(bound - time.Second)
	streams.refuse(nil)
	probe()
	fail(streams, other)
	now.advance(time.Second)
	probe()
	now.advance(bound)
	probe()
	if !w.Following() {
		t.Fatal("the copy stopped following on a run of failed reads no longer than the stale bound, counted from the read that answered")
	}
	if got := len(timers.armed(rereadAfter)) + len(timers.armed(rereadNow)); got != 0 {
		t.Fatalf("failed reads within the stale bound armed %d re-reads, want none", got)
	}

	now.advance(time.Second)
	probe()
	if w.Following() || w.NeedsRead() || len(timers.armed(rereadAfter)) != 1 {
		t.Fatalf("after failed reads past the stale bound: Following %v, NeedsRead %v, %d re-reads armed; want not following, a re-read armed",
			w.Following(), w.NeedsRead(), len(timers.armed(rereadAfter)))
	}
	serves(t, w, "as its stale episode begins")
	probe()
	if lines := matching(logs(), "WARN", stopped); len(lines) != 1 || lines[0]["bucket"] != testBucketName {
		t.Fatalf("the end of following was logged %v, want one WARN line naming bucket %s", lines, testBucketName)
	}
	now.advance(bound + time.Second)
	refuses(t, w, "past the stale bound of its episode")

	streams.refuse(nil)
	timers.last(t, rereadAfter).fire()
	eventually(t, "the re-read's completion", w.Following)
	serves(t, w, "after the re-read")
	if got := len(into.completions()); got != 2 || w.Epoch() != 0 {
		t.Fatalf("%d reads completed in epoch %d, want the first and the re-read of the same bucket", got, w.Epoch())
	}
}
