package kvwatch_test

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch/kvwatchtest"
)

const missesRecords = "test cache watch brings no later record of its bucket past one that the leader cannot read; its cache stops following and is read again"

type probes struct{ pending }

func (p *probes) option() kvwatch.Option { return kvwatch.WithStreamProbeAfterFunc(p.afterFunc()) }

func (p *probes) fire(t *testing.T, times int) {
	t.Helper()
	for range times {
		p.last(t, probeEvery).fire()
	}
}

func TestACopyBehindABlockThatTheServerCannotOpenIsNotServedForLongOnceItsBucketGoesOn(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	bucket, err := jetStream(t, testnats.Connect(t, url)).CreateKeyValue(kvwatchtest.SmallBlocks(testBucketName))
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	for _, key := range []string{"w.after", "w.before", "w.live"} {
		if _, err := bucket.Put(key, []byte("older")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	open := kvwatchtest.CloseNewest(t, server, testBucketName, "w.damaged", damagedBody)
	var stream probes
	r := watchDamaged(t, testnats.Connect(t, server.URL()), nil, func(*damagedRead, int32) {}, stream.option())
	r.start(t)
	lastBeforeTheBlock := func(reads int32) {
		eventually(t, "the last record before the closed block", func() bool { return r.applied.Load() == reads })
	}
	lastBeforeTheBlock(1)
	r.expireIdleWait(t)
	r.requireWholeBut(t, false)

	stream.fire(t, 2)
	if !r.w.Following() {
		t.Fatal("the copy stopped following a bucket that got no later record")
	}
	r.put(t, "w.after")
	stream.fire(t, 1)
	if !r.w.Following() {
		t.Fatal("the copy stopped following at the first probe that saw the later record, which can still be on its way")
	}
	stream.fire(t, 1)
	if r.w.Following() {
		t.Fatal("the copy still follows its bucket without the later record of w.after")
	}
	if lines := matching(r.records(), "WARN", missesRecords); len(lines) != 1 || lines[0]["bucket"] != testBucketName {
		t.Errorf("the log says %v of the records that the copy misses, want one WARN with the bucket", lines)
	}

	r.timers.last(t, rereadNow).fire()
	lastBeforeTheBlock(2)
	r.expireIdleWait(t)
	if err := r.w.Servable(); err != nil || r.w.Following() {
		t.Fatalf("after a read without the later record, following is %v and the copy answers %v; want false, and served for its stale bound", r.w.Following(), err)
	}
	r.now.advance(staleBound)
	if err := r.w.Servable(); !errors.Is(err, kvwatch.ErrRefilling) {
		t.Fatalf("past its stale bound the copy answers %v, want %v", err, kvwatch.ErrRefilling)
	}

	open()
	r.timers.last(t, readAgainAfter).fire()
	eventually(t, "the copy to have every record once the server opens the block", func() bool {
		return r.w.Following() && r.into.has("w.damaged") && len(r.w.Unread()) == 0
	})
}

func TestACopyBesideADamagedNewestRecordGoesOnWithoutAnotherRead(t *testing.T) {
	t.Parallel()
	for name, later := range map[string]func(t *testing.T, r *damagedRead){
		"no later write": func(*testing.T, *damagedRead) {},
		"a later write": func(t *testing.T, r *damagedRead) {
			r.put(t, "w.live")
			eventually(t, "the later record to arrive", func() bool { return r.applied.Load() == 1 })
		},
		"a later write to a key that the copy does not watch": func(t *testing.T, r *damagedRead) { r.put(t, "other.one") },
		"a later write that is removed before it arrives": func(t *testing.T, r *damagedRead) {
			r.whileItsConsumerWaits(t, func() {
				r.put(t, "w.last")
				if err := r.stream.Purge(testwait.Context(t), jetstream.WithPurgeSubject(testnats.KVSubject(testBucketName, "w.last"))); err != nil {
					t.Errorf("purge w.last: %v", err)
				}
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var stream probes
			r := watchDamaged(t, kvwatchtest.StartDamagedBucket(t, testBucketName, damagedBody,
				[2]string{"w.before", "body-before"}, [2]string{"w.after", "body-after"}, [2]string{"w.damaged", damagedBody}),
				nil, func(*damagedRead, int32) {}, stream.option(), kvwatch.WithKeys("w.*"))
			r.start(t)
			r.expireIdleWait(t)
			r.requireWholeBut(t, false)
			later(t, r)
			stream.fire(t, 3)
			if !r.w.Following() || len(r.timers.all()) != 0 {
				t.Errorf("after three probes following is %v and the re-reads armed are %d, want true and none", r.w.Following(), len(r.timers.all()))
			}
		})
	}
}
