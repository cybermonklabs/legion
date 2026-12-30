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
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWholeReadThatOmittedAStoredKeyCannotResume(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cluster := testnats.StartCluster(t, 3)
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	legacy := cluster.CreateKeyValue(t, admin, &natsgo.KeyValueConfig{Bucket: testBucketName, Replicas: 3})
	kv := wrap(t, admin, legacy)
	putKeys(t, kv, "missing", "newest")
	_ = jetStreamEntry(t, kv, "missing")
	initial, err := kv.ReadStreamState(ctx)
	if err != nil || !initial.FromLeader || initial.Msgs != 2 || initial.LastSeq != 2 {
		t.Fatalf("setup: initial stream = %+v, %v, want two messages through revision 2 from the leader", initial, err)
	}
	omit := func(ctx context.Context, keys jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		upstream, err := keys.WatchAll(ctx)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			for entry := range upstream.Updates() {
				if entry != nil && entry.Key() == "missing" {
					continue
				}
				select {
				case updates <- entry:
				case <-ctx.Done():
					return
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: upstream, updates: updates}, nil
	}
	cache := newSeen()
	w := kvwatch.New("test cache", scripted(kv, omit).handle(), cache, kvwatch.WithWholeBucketResume())
	t.Cleanup(w.Stop)
	w.Start()
	kvwatchtest.AwaitFollowing(t, "the initial whole read to finish serving", w)
	if cache.has("missing") || !cache.has("newest") {
		t.Fatalf("the initial watch delivered missing=%v and newest=%v, want only newest",
			cache.has("missing"), cache.has("newest"))
	}

	creates := testnats.FollowConsumerCreates(t, admin, "KV_"+testBucketName)
	w.Disconnected()
	replacement := testnats.Connect(t, admin.ConnectedUrl())
	t.Cleanup(replacement.Close)
	if err := w.Rewatch(ctx, replacement); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	kvwatchtest.AwaitFollowing(t, "the replacement whole read to complete", w)
	if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "last_per_subject" {
		t.Fatalf("replacement consumer creates = %+v, want one full-read consumer", got)
	}
	if !cache.has("missing") || !cache.has("newest") {
		t.Fatalf("cache after the full read has missing=%v and newest=%v, want both",
			cache.has("missing"), cache.has("newest"))
	}
}

func TestReplayThatCannotCatchUpWithinTheFreshnessBoundReadsInFull(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	cluster := testnats.StartCluster(t, 3)
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	legacy := cluster.CreateKeyValue(t, admin, &natsgo.KeyValueConfig{Bucket: testBucketName, Replicas: 3})
	writer := wrap(t, admin, legacy)
	putKeys(t, writer, "kept", "boundary")

	old := testnats.Connect(t, admin.ConnectedUrl())
	t.Cleanup(old.Close)
	oldKV, err := jetStream(t, old).KeyValue(testBucketName)
	if err != nil {
		t.Fatal(err)
	}
	now := newClock()
	rows := newSeen()
	var first, second, third sync.Once
	write := func(key string) {
		if _, err := writer.Put(key, []byte("value")); err != nil {
			t.Errorf("store %s while the consumer catches up: %v", key, err)
		}
	}
	cache := withApply{seen: rows, before: func(entry natsgo.KeyValueEntry) {
		switch entry.Key() {
		case "during-outage":
			first.Do(func() { write("advance-once") })
		case "advance-once":
			second.Do(func() {
				now.advance(61 * time.Second)
				write("advance-twice")
			})
		case "advance-twice":
			third.Do(func() {
				now.advance(61 * time.Second)
				write("advance-three-times")
			})
		}
	}}
	w := kvwatch.New("test cache", wrap(t, old, oldKV), cache,
		kvwatch.WithWholeBucketResume(), kvwatch.WithNow(now.Now), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithScanIdleTimeout(time.Hour))
	t.Cleanup(w.Stop)
	w.Start()
	kvwatchtest.AwaitFollowing(t, "initial whole read", w)
	w.Disconnected()
	old.Close()
	putKeys(t, writer, "during-outage")
	creates := testnats.FollowConsumerCreates(t, admin, "KV_"+testBucketName)
	replacement := testnats.Connect(t, admin.ConnectedUrl())
	t.Cleanup(replacement.Close)
	if err := w.Rewatch(ctx, replacement); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	kvwatchtest.AwaitFollowing(t, "the replacement to finish reading", w)
	got := creates.Take(t)
	if len(got) != 2 || got[0].DeliverPolicy != "by_start_sequence" || got[0].OptStartSeq != 3 ||
		got[1].DeliverPolicy != "last_per_subject" {
		t.Fatalf("replacement consumers = %+v, want a replay from 3 followed by a full read", got)
	}
	if !rows.has("kept") || !rows.has("advance-three-times") || len(rows.completions()) != 2 {
		t.Fatalf("kept=%v newest=%v full reads=%d after fallback", rows.has("kept"),
			rows.has("advance-three-times"), len(rows.completions()))
	}
}

func TestARecordRemovedDuringTheWholeReadStaysOutAfterResume(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"purge", "retention", "newer local write"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			cluster := testnats.StartCluster(t, 3)
			admin := testnats.Connect(t, cluster.URL())
			t.Cleanup(admin.Close)
			const age = 12 * time.Second
			config := natsgo.KeyValueConfig{Bucket: testBucketName, Replicas: 3}
			if name == "retention" {
				config.TTL = age
			}
			legacy := cluster.CreateKeyValue(t, admin, &config)
			writer := wrap(t, admin, legacy)
			putKeys(t, writer, "removed")
			if name == "retention" {
				seeded := time.Now()
				testwait.Until(t, "the first record to reach half its retention age", func() (time.Duration, bool) {
					elapsed := time.Since(seeded)
					return elapsed, elapsed >= age/2
				})
			}
			putKeys(t, writer, "kept")

			old := testnats.Connect(t, admin.ConnectedUrl())
			t.Cleanup(old.Close)
			oldKV, err := jetStream(t, old).KeyValue(testBucketName)
			if err != nil {
				t.Fatal(err)
			}
			rows := newSeen()
			last, release := make(chan struct{}), make(chan struct{})
			checked := make(chan struct{})
			defer close(checked)
			rewrite := name == "newer local write"
			var w *kvwatch.Watcher
			var wrote atomic.Bool
			var held, released sync.Once
			cache := withApply{seen: rows, before: func(entry natsgo.KeyValueEntry) {
				switch {
				case entry.Key() == "kept":
					held.Do(func() {
						close(last)
						<-release
					})
				case rewrite && entry.Key() == "removed" && entry.Operation() == natsgo.KeyValueDelete:
					revision, err := writer.Put("removed", []byte("rewritten"))
					if err != nil {
						t.Errorf("write the new revision at completion: %v", err)
						return
					}
					outcome := rows.putAt(w, w.Epoch(), "removed", revision)
					wrote.Store(revision == 3 && outcome == kvwatch.Applied)
				case rewrite && entry.Key() == "removed" && entry.Revision() == 3:
					<-checked
				}
			}}
			w = kvwatch.New("test cache", wrap(t, old, oldKV), cache,
				kvwatch.WithWholeBucketResume(), kvwatch.WithScanIdleTimeout(time.Minute))
			t.Cleanup(w.Stop)
			t.Cleanup(func() { released.Do(func() { close(release) }) })
			w.Start()
			wait(t, last, "the final full-scan delivery")
			if !rows.has("removed") {
				t.Fatal("the watcher must apply the first record before it is removed")
			}
			if name != "retention" {
				purgeKey(t, admin, "removed")
			}
			testwait.Until(t, "the broker to remove the already delivered key", func() (error, bool) {
				_, err := writer.NewestFromLeader(ctx, "removed")
				return err, errors.Is(err, natsgo.ErrKeyNotFound)
			})
			state, err := writer.ReadStreamState(ctx)
			if err != nil || !state.FromLeader || state.FirstSeq != 2 || state.LastSeq != 2 || state.Msgs != 1 {
				t.Fatalf("leader state after removal = %+v, %v, want only revision 2", state, err)
			}
			released.Do(func() { close(release) })
			kvwatchtest.AwaitFollowing(t, "the whole read to finish", w)
			if rewrite {
				if !wrote.Load() || !rows.has("removed") {
					t.Fatalf("newer local write applied=%v and held=%v before its watch delivery", wrote.Load(), rows.has("removed"))
				}
				return
			}
			if rows.has("removed") {
				t.Error("the full read kept a record proven absent at completion")
			}

			w.Disconnected()
			old.Close()
			putKeys(t, writer, "added")
			creates := testnats.FollowConsumerCreates(t, admin, "KV_"+testBucketName)
			replacement := testnats.Connect(t, admin.ConnectedUrl())
			t.Cleanup(replacement.Close)
			if err := w.Rewatch(ctx, replacement); err != nil {
				t.Fatalf("rewatch: %v", err)
			}
			kvwatchtest.AwaitFollowing(t, "the replacement to finish reading", w)
			if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "by_start_sequence" || got[0].OptStartSeq != 3 {
				t.Fatalf("replacement consumers = %+v, want one resume from 3", got)
			}
			if rows.has("removed") || !rows.has("kept") || !rows.has("added") {
				t.Fatalf("removed=%v kept=%v added=%v after reconnect", rows.has("removed"), rows.has("kept"), rows.has("added"))
			}
		})
	}
}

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
		options: []kvwatch.Option{kvwatch.WithStreamProbeInterval(0)},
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
	w := kvwatch.New("test cache", scripted(kv, replaced.step()).handle(), hooks, kvwatch.WithStreamProbeInterval(0),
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

// A read's wait past its scan's end for its newest record is measured from the scan's end, which
// consume records before the read arms that wait (completeRead): the wait's first signal, once the
// clock has moved by the idle timeout, ends the read, which is read again. The clock moves here as
// the wait is armed, inside its arm (WithScanIdleAfterFunc), so a scan's end recorded once the wait
// was armed would measure the wait from then and arm it again for the whole timeout.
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
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(armedAsTheClockMoves))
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
