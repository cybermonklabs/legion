package kvwatch_test

import (
	"context"
	"errors"
	"slices"
	"strings"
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

// The read's consumer is made and paused. k is written, then another listener stores j, both
// before the read begins, and the read waits for j, the newest record at its scan's end. The other
// listener then writes k again. A bucket keeps one record a key, so k's first record is gone and
// the consumer delivers j before it delivers anything of k. The bucket held k throughout, so the
// read may complete only once the copy holds it.
func TestAReadHoldsAWindowWriteReplacedBeforeItsDelivery(t *testing.T) {
	t.Parallel()
	for _, first := range []struct {
		name  string
		write func(t *testing.T, w *kvwatch.Watcher, cache *windowCache, other bus.KeyValue)
	}{
		{name: "written through this copy", write: func(t *testing.T, w *kvwatch.Watcher, cache *windowCache, _ bus.KeyValue) {
			if outcome := cache.writeThrough(t, w, "k"); outcome != kvwatch.Applied {
				t.Fatalf("the window write of k into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
			}
		}},
		{name: "written by another listener", write: func(t *testing.T, _ *kvwatch.Watcher, _ *windowCache, other bus.KeyValue) {
			putKeys(t, other, "k")
		}},
	} {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			_, kv := bucket(t, uri)
			_, other := bucket(t, uri)
			paused := newPausedWatch(t, kv.Streams())
			cache := newWindowCache(1)
			timers := &pending{}
			w := kvwatch.New("test cache", scripted(kv, paused.step()).handle(), cache, kvwatch.WithAfterFunc(timers.afterFunc()),
				kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatchtest.WithoutStreamProbe())
			t.Cleanup(w.Stop)
			t.Cleanup(cache.letGo)
			w.Start()

			wait(t, paused.held.created, "the read's watch to make and pause its consumer")
			first.write(t, w, cache, other)
			putKeys(t, other, "j")
			paused.held.let()
			replaceBeforeDelivery(t, w, cache, other, paused)

			if got, want := bucketKeys(t, kv), []string{"j", "k"}; !slices.Equal(got, want) {
				t.Fatalf("the bucket holds %v, want %v", got, want)
			}
			if !cache.has("k") {
				t.Fatalf("the read completed without k, which the bucket held from its window write on: the copy holds %v", cache.keyList())
			}
		})
	}
}

// As above for a re-read, whose window write reached the copy through the previous watcher, which
// feeds the copy until the re-read begins.
func TestAReReadKeepsAWindowWriteThePreviousWatcherDelivered(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	_, other := bucket(t, uri)
	cache := newWindowCache(2)
	timers := &pending{}
	w := kvwatch.New("test cache", kv, cache, kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	t.Cleanup(cache.letGo)
	w.Start()
	eventually(t, "the first read's completion", func() bool { return len(cache.completions()) == 1 })

	paused := newPausedWatch(t, kv.Streams())
	returned := watchOnInBackground(t, w, scripted(kv, paused.step()).handle())
	wait(t, paused.held.created, "the re-read's watch to make and pause its consumer")
	for _, key := range []string{"k", "j"} {
		putKeys(t, other, key)
		eventually(t, "the previous watcher to deliver "+key, func() bool { return cache.has(key) })
	}
	paused.held.let()
	returned()
	replaceBeforeDelivery(t, w, cache, other, paused)

	if got, want := bucketKeys(t, kv), []string{"j", "k"}; !slices.Equal(got, want) {
		t.Fatalf("the bucket holds %v, want %v", got, want)
	}
	if !cache.has("k") {
		t.Fatalf("the completed re-read swept k, which the bucket held from its window write on: the copy holds %v", cache.keyList())
	}
}

func replaceBeforeDelivery(t *testing.T, w *kvwatch.Watcher, cache *windowCache, other bus.KeyValue, paused *pausedWatch) {
	t.Helper()
	eventually(t, "the read to wait past its scan's end, or to complete", func() bool { return cache.targetDone() || kvwatch.Waiting(w) })
	if cache.targetDone() {
		t.Fatal("the read completed before its consumer was resumed")
	}
	putKeys(t, other, "k")
	paused.resume(t)
	eventually(t, "the read's completion", cache.targetDone)
}

// Two keys are owed once j arrives past a gap: k, which is written again before that record is
// delivered, and p, which leaves the bucket with no marker. m then arrives, past the newest record
// of the first list, with both still owed. The read asks again which keys the bucket holds: it
// still waits for k, no longer waits for p, and does not start to wait for n, a key written since,
// or steady writes of new keys could keep it from ending.
func TestAReadStillOwedAKeyPastItsNewestRecordWaitsOnlyForTheOwedKeysTheBucketHolds(t *testing.T) {
	t.Parallel()
	r := startGapRead(t, gapSetup{window: []string{"k", "p", "j"}})
	putKeys(t, r.other, "k", "p")
	r.deliver(t, 3)
	r.awaitWaits(t, 3, "the read to wait for the owed keys, or to complete")
	r.requireUncompleted(t, "with k and p owed")

	purgeKey(t, r.conn, "p")
	putKeys(t, r.other, "m", "k", "n")
	r.deliver(t, 6)
	r.awaitWaits(t, 4, "the read to wait for k alone, or to complete")
	r.requireUncompleted(t, "with k owed")

	r.deliver(t, 7)
	eventually(t, "the read's completion once k arrived, with n undelivered", r.w.Following)
	if got, want := r.into.keyList(), []string{"j", "k", "m"}; !slices.Equal(got, want) {
		t.Fatalf("the completed read's copy holds %v, want %v", got, want)
	}
}

// A read that cannot learn which keys the bucket holds cannot tell a replaced record from a removed
// one: it completes nothing, keeps every row and is read again. A leader that has stored less than
// the read's consumer delivered cannot say either: what it lists is older than what the read holds.
func TestAReadThatCannotListTheHeldKeysKeepsEveryRowAndIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, list := range []struct {
		name string
		fail func(t *testing.T, r *gapRead)
	}{
		{name: "the leader does not answer", fail: func(t *testing.T, r *gapRead) {
			answering := r.leader.conn.Load()
			closed := testnats.Connect(t, answering.ConnectedUrl())
			closed.Close()
			r.leader.conn.Store(closed)
			r.deliver(t, 2)
			eventually(t, "the read to end", r.w.Ready)
			r.leader.conn.Store(answering)
		}},
		{name: "the leader is behind the read's consumer", fail: func(t *testing.T, r *gapRead) {
			offerRecord(t, r.ahead, revisedEntry{KeyValueEntry: jetStreamEntry(t, r.other, "j"), revision: 50})
		}},
		{name: "the leader is behind the stream's state", fail: func(t *testing.T, r *gapRead) {
			r.leader.answerState(func(read streamRead) (jetstream.Stream, error) {
				return restated(read, func(info *jetstream.StreamInfo) { info.State.LastSeq = 50 })
			})
			r.deliver(t, 2)
			eventually(t, "the read to end", r.w.Ready)
			r.leader.answerState(func(read streamRead) (jetstream.Stream, error) { return read() })
		}},
	} {
		t.Run(list.name, func(t *testing.T) {
			t.Parallel()
			now := newClock()
			r := startGapRead(t, gapSetup{window: []string{"k", "j"}, options: []kvwatch.Option{kvwatch.WithNow(now.Now)}})
			putKeys(t, r.other, "k")
			list.fail(t, r)
			eventually(t, "the read to arm its re-read, or to complete", func() bool {
				return len(r.timers.armed(readAgainAfter)) == 1 || len(r.into.completions()) != 0
			})
			r.requireUncompleted(t, "with no list of the held keys")
			if warned := matching(r.records(), "WARN", heldUnread); len(warned) != 1 || warned[0]["bucket"] != testBucketName {
				t.Fatalf("the failed list was logged %v, want one WARN naming bucket %s", warned, testBucketName)
			}
			now.advance(2 * time.Minute)
			if err := r.w.ReadErr(); !errors.Is(err, kvwatch.ErrReadIncomplete) {
				t.Fatalf("ReadErr the stale bound after the failed list = %v, want ErrReadIncomplete", err)
			}

			r.timers.last(t, readAgainAfter).fire()
			eventually(t, "the re-read's completion", r.w.Following)
			if got, want := r.into.keyList(), []string{"j", "k"}; !slices.Equal(got, want) {
				t.Fatalf("after the re-read the copy holds %v, want %v", got, want)
			}
		})
	}
}

// An owed key can leave the bucket with no marker, as a purge of its subject or an expiry removes
// it, and then no consumer delivers it. A read whose consumer has gone quiet asks once more which
// keys the bucket holds, and completes without a key that has gone rather than read the whole
// bucket again.
func TestAReadOwedAKeyRemovedWithNoMarkerCompletesAtItsIdleWait(t *testing.T) {
	t.Parallel()
	r := startOwedRead(t, 0)
	purgeKey(t, r.conn, "k")
	r.expireIdleWait(t)
	if rereads := len(r.timers.armed(readAgainAfter)); !r.w.Following() || rereads != 0 {
		t.Fatalf("after the idle wait of a read owed only a removed key: Following %v, %d re-reads armed; want the read completed and none armed",
			r.w.Following(), rereads)
	}
	if got, want := r.into.keyList(), []string{"j"}; !slices.Equal(got, want) {
		t.Fatalf("the completed read's copy holds %v, want %v", got, want)
	}
}

// A key still held when the owed read's consumer has gone quiet is one the read has not seen, so
// the read completes nothing, keeps every row and is read again.
func TestAReadOwedAKeyTheBucketStillHoldsAtItsIdleWaitIsReadAgain(t *testing.T) {
	t.Parallel()
	r := startOwedRead(t, 0)
	r.expireIdleWait(t)
	r.requireUncompleted(t, "once the idle wait expired with k still held")
	if !r.into.has("k") {
		t.Fatal("the read that ended at its idle wait swept k, which the bucket holds")
	}
	r.now.advance(pastTheBound)
	countedOnce(t, r.w.ReadErr(), nil, "delivered nothing of 1 keys its bucket holds")

	r.timers.last(t, readAgainAfter).fire()
	eventually(t, "the re-read's completion", r.w.Following)
	if got, want := r.into.keyList(), []string{"j", "k"}; !slices.Equal(got, want) {
		t.Fatalf("after the re-read the copy holds %v, want %v", got, want)
	}
}

// A read that goes on to wait for owed keys has waited since its scan's end, so ReadErr reports it
// once that whole wait passes the stale bound, not only the part since the keys were owed.
func TestReadErrCountsAnOwedReadsWaitFromItsScansEnd(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Minute
	r := startOwedRead(t, bound-time.Second)
	if err := r.w.ReadErr(); err != nil {
		t.Fatalf("ReadErr a second before the stale bound = %v, want nil", err)
	}
	r.now.advance(time.Second)
	if err := r.w.ReadErr(); !errors.Is(err, kvwatch.ErrReadIncomplete) || !strings.Contains(err.Error(), "still waiting for keys that its bucket holds") {
		t.Fatalf("ReadErr %v after the scan's end, with a key owed for the last second = %v, want ErrReadIncomplete, naming the wait for keys", bound, err)
	}
}

// The leader takes a whole idle wait to answer, and the wait armed before its answer fires
// meanwhile. The read learns only from that answer what it waits for, so it waits a whole idle
// wait from there.
func TestAReadsIdleWaitStartsOnceASlowLeaderHasAnswered(t *testing.T) {
	t.Parallel()
	for _, asked := range []struct {
		name  string
		begin bool
	}{
		{name: "at the scan's end", begin: true},
		{name: "after a gap"},
	} {
		t.Run(asked.name, func(t *testing.T) {
			t.Parallel()
			now := newClock()
			var slowed atomic.Bool
			slow := func(r *gapRead) {
				r.leader.answerState(func(read streamRead) (jetstream.Stream, error) {
					stream, err := read()
					if slowed.CompareAndSwap(false, true) {
						now.advance(kvwatch.ScanIdleTimeout)
						r.timers.lastIdle(t).fire()
					}
					return stream, err
				})
			}
			setup := gapSetup{window: []string{"k", "j"}, options: []kvwatch.Option{kvwatch.WithNow(now.Now)}}
			if asked.begin {
				setup.begin = slow
			}
			r := startGapRead(t, setup)
			putKeys(t, r.other, "k")
			if !asked.begin {
				slow(r)
			}
			r.deliver(t, 2)
			r.awaitWaits(t, 3, "the read to wait for k")
			r.requireUncompleted(t, "with k owed")
			if !slowed.Load() {
				t.Fatal("UNKNOWN: the slow answer was never asked for, so this test says nothing")
			}
			r.deliver(t, 3)
			eventually(t, "the read to complete, or to be read again", func() bool {
				return r.w.Following() || len(r.timers.armed(readAgainAfter)) != 0
			})
			if rereads := len(r.timers.armed(readAgainAfter)); rereads != 0 {
				t.Fatalf("the read armed %d re-reads: it ended at a wait that was armed before the leader's answer", rereads)
			}
		})
	}
}

// The leader cannot be asked which keys the bucket holds once the owed read's consumer has gone
// quiet. The read cannot tell whether k stands, so it completes nothing and is read again.
func TestAnOwedReadThatCannotListAtItsIdleWaitIsReadAgain(t *testing.T) {
	t.Parallel()
	r := startOwedRead(t, 0)
	r.leader.conn.Load().Close()
	r.expireIdleWait(t)
	r.requireUncompleted(t, "once the idle wait expired and the list failed")
	if got, want := r.into.keyList(), []string{"gone", "j", "k"}; !slices.Equal(got, want) {
		t.Fatalf("the read that could not list holds %v, want %v", got, want)
	}
}

// The bucket is deleted and created again once the quiet read has listed its keys. The list no
// longer speaks for the bucket, so the read completes nothing and sweeps nothing.
func TestAnOwedReadWhoseBucketIsReplacedAfterItsLastListCompletesNothing(t *testing.T) {
	t.Parallel()
	r := startOwedRead(t, 0)
	purgeKey(t, r.conn, "k")
	var reads atomic.Int32
	r.leader.answerState(func(read streamRead) (jetstream.Stream, error) {
		if reads.Add(1) == 2 {
			recreate(t, r.conn)
		}
		return read()
	})
	r.now.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	eventually(t, "the read to complete, or to read the new bucket", func() bool {
		return len(r.timers.armed(rereadNow)) != 0 || len(r.into.completions()) != 0
	})
	r.requireUncompleted(t, "once the bucket was replaced after the list")
}

// A read that meets a gap and may no longer complete, or cannot confirm its stream, ends its wait
// there: ReadErr measures nothing from a wait that has ended.
func TestAWaitThatEndsAtAGapIsMeasuredNoLonger(t *testing.T) {
	t.Parallel()
	for _, end := range []struct {
		name string
		by   func(t *testing.T, r *gapRead)
	}{
		{name: "its bucket was recreated", by: func(t *testing.T, r *gapRead) { recreate(t, r.conn) }},
		{name: "its stream could not be read", by: func(_ *testing.T, r *gapRead) {
			r.leader.answerState(func(streamRead) (jetstream.Stream, error) { return nil, errors.New("test: STREAM.INFO did not answer") })
		}},
		{name: "its connection dropped", by: func(_ *testing.T, r *gapRead) { r.w.Disconnected() }},
	} {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			now := newClock()
			r := startGapRead(t, gapSetup{window: []string{"k", "j"}, options: []kvwatch.Option{kvwatch.WithNow(now.Now)}})
			putKeys(t, r.other, "k")
			end.by(t, r)
			r.deliver(t, 2)
			eventually(t, "the read to end", r.w.Ready)
			r.requireUncompleted(t, "once the read ended")
			now.advance(pastTheBound)
			if err := r.w.ReadErr(); err != nil {
				t.Fatalf("ReadErr past the stale bound after the read ended at a gap = %v, want nil", err)
			}
		})
	}
}

// A watcher of a.* holds a.k from its window. a.k and a.j are stored before the read begins, with an
// unwatched key between them, and a.k is written again before its delivery.
func TestAWatcherOfSomeKeysKeepsAWindowWriteReplacedBeforeItsDelivery(t *testing.T) {
	t.Parallel()
	r := startGapRead(t, gapSetup{before: []string{"a.k"}, window: []string{"a.k", "b.unwatched", "a.j"}, keys: "a.*"})
	putKeys(t, r.other, "a.k")
	r.deliver(t, 3)
	r.awaitWaits(t, 3, "the read to wait for a.k, or to complete")
	r.requireUncompleted(t, "with a.k owed")
	r.deliver(t, 4)
	eventually(t, "the read's completion", r.w.Following)
	if got, want := r.into.keyList(), []string{"a.j", "a.k"}; !slices.Equal(got, want) {
		t.Fatalf("the completed read's copy holds %v, want %v", got, want)
	}
}

func startOwedRead(t *testing.T, waited time.Duration) *gapRead {
	t.Helper()
	now := newClock()
	r := startGapRead(t, gapSetup{before: []string{"k"}, window: []string{"k", "j"}, options: []kvwatch.Option{kvwatch.WithNow(now.Now)}})
	r.now = now
	putKeys(t, r.other, "k")
	now.advance(waited)
	r.deliver(t, 2)
	r.awaitWaits(t, 3, "the read to wait for k, or to complete")
	r.requireUncompleted(t, "with k owed")
	return r
}

func (r *gapRead) expireIdleWait(t *testing.T) {
	t.Helper()
	r.now.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	eventually(t, "the read's idle wait to arm its re-read, or the read to complete", func() bool {
		return len(r.timers.armed(readAgainAfter)) == 1 || r.w.Following()
	})
}

// A watcher of some keys sees a gap wherever a key it does not watch was written, and its consumer
// never delivers such a key. The read owes only a.m, which it watches, and completes once that
// arrives: a read that owed b.unwatched too would wait again for each watched key written since.
func TestAWatcherOfSomeKeysIsOwedNoKeyItDoesNotWatch(t *testing.T) {
	t.Parallel()
	r := startGapRead(t, gapSetup{window: []string{"b.unwatched", "a.j"}, keys: "a.*"})
	putKeys(t, r.other, "a.m")
	r.deliver(t, 2)
	r.awaitWaits(t, 3, "the read to wait for a.m, or to complete")
	r.requireUncompleted(t, "with a.m owed")

	putKeys(t, r.other, "a.n")
	r.deliver(t, 3)
	eventually(t, "the read to complete, or to wait again", func() bool {
		return r.w.Following() || len(r.timers.idleWaits()) > 3
	})
	if !r.w.Following() {
		t.Fatal("the read waited again once the one watched key it was owed had arrived")
	}
	if got, want := r.into.keyList(), []string{"a.j", "a.m"}; !slices.Equal(got, want) {
		t.Fatalf("the completed read's copy holds %v, want %v", got, want)
	}
}

const heldUnread = "test cache could not list the keys its bucket holds; its cache is read again"

type gapSetup struct {
	before  []string
	window  []string
	keys    string
	options []kvwatch.Option
	begin   func(r *gapRead)
}

type gapRead struct {
	conn    *natsgo.Conn
	other   bus.KeyValue
	w       *kvwatch.Watcher
	into    *seen
	timers  *pending
	records func() []map[string]any
	leader  *leaderConn
	pass    chan uint64
	ahead   chan jetstream.KeyValueEntry
	now     *clock
}

func startGapRead(t *testing.T, setup gapSetup) *gapRead {
	t.Helper()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	_, other := bucket(t, uri)
	r := &gapRead{conn: conn, other: other, into: newSeen(), timers: &pending{},
		leader: &leaderConn{JetStream: kv.Streams()}, pass: make(chan uint64), ahead: make(chan jetstream.KeyValueEntry)}
	r.leader.conn.Store(testnats.Connect(t, uri))
	for _, key := range append([]string{"gone"}, setup.before...) {
		r.into.hold(key)
	}
	held := newHeldCreate(t)
	script := scripted(kv, r.step(held, setup.keys))
	script.streams = r.leader
	logger, records := jsonLogger(t)
	r.records = records
	options := []kvwatch.Option{kvwatch.WithAfterFunc(r.timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(r.timers.idleFunc()),
		kvwatchtest.WithoutStreamProbe(), kvwatch.WithLogger(logger)}
	if setup.keys != "" {
		options = append(options, kvwatch.WithKeys(setup.keys))
	}
	r.w = kvwatch.New("test cache", script.handle(), r.into, append(options, setup.options...)...)
	t.Cleanup(r.w.Stop)
	r.w.Start()
	wait(t, held.created, "the read's watch to make its consumer")
	putKeys(t, other, setup.window...)
	if setup.begin != nil {
		setup.begin(r)
	}
	held.let()
	r.awaitWaits(t, 2, "the read to wait for its newest record, or to complete")
	r.requireUncompleted(t, "at its scan's end")
	return r
}

func (r *gapRead) step(held *heldCreate, keys string) watchStep {
	if keys == "" {
		keys = jetstream.AllKeys
	}
	return func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		watcher, err := kv.Watch(ctx, keys)
		close(held.created)
		<-held.release
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go r.forward(ctx, watcher.Updates(), updates)
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

func (r *gapRead) forward(ctx context.Context, source <-chan jetstream.KeyValueEntry, updates chan<- jetstream.KeyValueEntry) {
	defer close(updates)
	send := func(entry jetstream.KeyValueEntry) bool {
		select {
		case updates <- entry:
			return true
		case <-ctx.Done():
			return false
		}
	}
	through := uint64(0)
	for scanning := true; ; {
		var entry jetstream.KeyValueEntry
		select {
		case delivered, open := <-source:
			if !open {
				return
			}
			entry = delivered
		case <-ctx.Done():
			return
		}
		for !scanning && entry != nil && entry.Revision() > through {
			select {
			case through = <-r.pass:
			case ahead := <-r.ahead:
				if !send(ahead) {
					return
				}
			case <-ctx.Done():
				return
			}
		}
		if !scanning && entry != nil && entry.Revision() < through {
			continue
		}
		if !send(entry) {
			return
		}
		scanning = scanning && entry != nil
	}
}

func (r *gapRead) deliver(t *testing.T, revision uint64) {
	t.Helper()
	select {
	case r.pass <- revision:
	case <-testwait.Context(t).Done():
		t.Fatalf("the read's consumer took no order to deliver revision %d", revision)
	}
}

func (r *gapRead) awaitWaits(t *testing.T, waits int, what string) {
	t.Helper()
	eventually(t, what, func() bool { return len(r.timers.idleWaits()) >= waits || len(r.into.completions()) != 0 })
}

func (r *gapRead) requireUncompleted(t *testing.T, when string) {
	t.Helper()
	if completed := len(r.into.completions()); completed != 0 || r.w.Following() || !r.into.has("gone") {
		t.Fatalf("%s: %d reads completed, Following %v, the row the bucket lacks kept %v; want none completed, not following, the row kept",
			when, completed, r.w.Following(), r.into.has("gone"))
	}
}

type streamRead func() (jetstream.Stream, error)

type leaderConn struct {
	jetstream.JetStream
	conn  atomic.Pointer[natsgo.Conn]
	state atomic.Pointer[func(streamRead) (jetstream.Stream, error)]
}

func (l *leaderConn) Conn() *natsgo.Conn { return l.conn.Load() }

func (l *leaderConn) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	read := func() (jetstream.Stream, error) { return l.JetStream.Stream(ctx, name) }
	if answer := l.state.Load(); answer != nil {
		return (*answer)(read)
	}
	return read()
}

func (l *leaderConn) answerState(answer func(streamRead) (jetstream.Stream, error)) {
	l.state.Store(&answer)
}

func restated(read streamRead, change func(*jetstream.StreamInfo)) (jetstream.Stream, error) {
	stream, err := read()
	if err != nil {
		return nil, err
	}
	info := *stream.CachedInfo()
	change(&info)
	return staleStream{Stream: stream, info: &info}, nil
}

type revisedEntry struct {
	jetstream.KeyValueEntry
	revision uint64
}

func (e revisedEntry) Revision() uint64 { return e.revision }
