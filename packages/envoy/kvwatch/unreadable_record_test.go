package kvwatch_test

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch/kvwatchtest"
)

const unreadSettled = "test cache waits no longer for a record that its bucket's leader lists and cannot read; a row that the cache holds for it stays"

const damagedBody = "body-of-the-damaged-record"

type damagedRead struct {
	writes  natsgo.KeyValue
	stream  jetstream.Stream
	w       *kvwatch.Watcher
	into    *seen
	timers  *pending
	now     *clock
	records func() []map[string]any
	applied atomic.Int32
}

func startBesideDamaged(t *testing.T, live func(r *damagedRead, applied int32), options ...kvwatch.Option) *damagedRead {
	t.Helper()
	return watchDamaged(t, kvwatchtest.StartDamagedBucket(t, testBucketName, damagedBody,
		[2]string{"w.before", "body-before"}, [2]string{"w.damaged", damagedBody}, [2]string{"w.after", "body-after"}), nil, live, options...)
}

func watchDamaged(t *testing.T, conn *natsgo.Conn, first watchStep, live func(r *damagedRead, applied int32), options ...kvwatch.Option) *damagedRead {
	t.Helper()
	kv, err := bus.OpenKeyValue(testwait.Context(t), conn, jetStream(t, conn), testBucketName)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	stream, err := kv.Streams().Stream(testwait.Context(t), "KV_"+testBucketName)
	if err != nil {
		t.Fatalf("open the bucket's stream: %v", err)
	}
	logger, records := jsonLogger(t)
	r := &damagedRead{writes: kv.Legacy(), stream: stream, into: newSeen(), timers: &pending{}, now: newClock(), records: records}
	r.into.hold("w.gone")
	cache := withApply{seen: r.into, before: func(entry natsgo.KeyValueEntry) {
		if entry.Key() == "w.live" {
			live(r, r.applied.Add(1))
		}
	}}
	r.w = kvwatch.New("test cache", scripted(kv, first).handle(), cache, append([]kvwatch.Option{
		kvwatchtest.WithoutStreamProbe(), kvwatch.WithLogger(logger), kvwatch.WithNow(r.now.Now),
		kvwatch.WithAfterFunc(r.timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(r.timers.idleFunc()),
	}, options...)...)
	t.Cleanup(r.w.Stop)
	return r
}

func (r *damagedRead) start(t *testing.T) {
	t.Helper()
	r.w.Start()
	eventually(t, "the watch to deliver the bucket's last record", func() bool { return r.into.has("w.after") })
}

func (r *damagedRead) put(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, err := r.writes.Put(key, []byte("live")); err != nil {
			t.Errorf("put %s: %v", key, err)
		}
	}
}

func (r *damagedRead) whileItsConsumerWaits(t *testing.T, write func()) {
	t.Helper()
	ctx := testwait.Context(t)
	names := r.stream.ConsumerNames(ctx)
	var consumers []string
	for name := range names.Name() {
		consumers = append(consumers, name)
	}
	if err := names.Err(); err != nil || len(consumers) != 1 {
		t.Errorf("the bucket has the consumers %v (%v), want the watch's one", consumers, err)
		return
	}
	if _, err := r.stream.PauseConsumer(ctx, consumers[0], time.Now().Add(time.Hour)); err != nil {
		t.Errorf("pause the watch's consumer: %v", err)
	}
	write()
	if _, err := r.stream.ResumeConsumer(ctx, consumers[0]); err != nil {
		t.Errorf("resume the watch's consumer: %v", err)
	}
}

func (r *damagedRead) expireIdleWait(t *testing.T) {
	t.Helper()
	rereads := len(r.timers.all())
	r.now.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	eventually(t, "the read to complete, or to arm its re-read", func() bool {
		return r.w.Following() || len(r.timers.all()) > rereads
	})
}

func (r *damagedRead) requireWholeBut(t *testing.T, damagedRow bool) {
	t.Helper()
	if !r.w.Following() {
		t.Fatalf("the read did not complete beside one record that the leader cannot read: %v", r.w.Servable())
	}
	if !r.into.has("w.before") || !r.into.has("w.after") || r.into.has("w.gone") || r.into.has("w.damaged") != damagedRow {
		t.Errorf("the complete copy holds %v; want w.before and w.after, no w.gone, and w.damaged %v", r.into.keyList(), damagedRow)
	}
	if lines := matching(r.records(), "WARN", unreadSettled); len(lines) != 1 || lines[0]["bucket"] != testBucketName || lines[0]["key"] != "w.damaged" {
		t.Errorf("the record was told of in %v, want one WARN naming bucket %s and key w.damaged", lines, testBucketName)
	}
}

func TestAReadBesideADamagedRecordEndsWhileOneKeyIsOverwrittenAgainAndAgain(t *testing.T) {
	t.Parallel()
	const overwrites = 20
	r := startBesideDamaged(t, func(r *damagedRead, applied int32) {
		switch {
		case applied == 1:
			r.whileItsConsumerWaits(t, func() { r.put(t, "w.live", "w.live", "w.live") })
		case applied < overwrites && !r.w.Following():
			r.put(t, "w.live")
		}
	})
	r.start(t)
	r.put(t, "w.live")
	eventually(t, fmt.Sprintf("the read to complete, or the key's overwrite %d to arrive", overwrites), func() bool {
		return r.w.Following() || r.applied.Load() >= overwrites
	})
	r.requireWholeBut(t, false)
}

var writesPastTheWatch = map[string]struct {
	options []kvwatch.Option
	live    func(t *testing.T, r *damagedRead)
}{
	"every key watched and the newest record purged": {nil, func(t *testing.T, r *damagedRead) {
		r.whileItsConsumerWaits(t, func() {
			r.put(t, "w.last")
			if err := r.stream.Purge(testwait.Context(t), jetstream.WithPurgeSubject(testnats.KVSubject(testBucketName, "w.last"))); err != nil {
				t.Errorf("purge w.last: %v", err)
			}
		})
	}},
	"every key watched and no later write": {nil, func(*testing.T, *damagedRead) {}},
	"every key watched and later writes without a gap": {nil, func(t *testing.T, r *damagedRead) {
		r.put(t, "w.next", "w.last")
	}},
	"some keys watched and later writes to others": {[]kvwatch.Option{kvwatch.WithKeys("w.*")}, func(t *testing.T, r *damagedRead) {
		r.put(t, "other.one", "other.two")
	}},
}

func readPastTheWatch(t *testing.T, name string, held ...string) *damagedRead {
	t.Helper()
	c := writesPastTheWatch[name]
	r := startBesideDamaged(t, func(r *damagedRead, _ int32) { c.live(t, r) }, c.options...)
	for _, key := range held {
		r.into.hold(key)
	}
	r.start(t)
	r.put(t, "w.live")
	eventually(t, "the read to wait past its scan, or to complete", func() bool {
		return r.w.Following() || len(r.timers.idleWaits()) >= 2
	})
	if !r.w.Following() {
		r.expireIdleWait(t)
	}
	return r
}

func TestAReadBesideADamagedRecordEndsAtItsIdleWait(t *testing.T) {
	t.Parallel()
	for name := range writesPastTheWatch {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			readPastTheWatch(t, name).requireWholeBut(t, false)
		})
	}
}

func TestARowHeldForADamagedRecordOutlivesTheRead(t *testing.T) {
	t.Parallel()
	readPastTheWatch(t, "every key watched and no later write", "w.damaged").requireWholeBut(t, true)
}

func TestAReadOfAQuietBucketBesideADamagedRecordEnds(t *testing.T) {
	t.Parallel()
	r := startBesideDamaged(t, func(*damagedRead, int32) {})
	r.start(t)
	r.expireIdleWait(t)
	r.requireWholeBut(t, false)
}
