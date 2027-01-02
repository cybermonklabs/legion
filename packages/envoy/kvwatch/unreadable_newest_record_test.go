package kvwatch_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch/kvwatchtest"
)

func (r *damagedRead) endScanOrWait(t *testing.T) {
	t.Helper()
	eventually(t, "the read to wait past its scan, to complete, or to arm its re-read", func() bool {
		return r.w.Following() || len(r.timers.idleWaits()) >= 2 || len(r.timers.all()) != 0
	})
	if !r.w.Following() && len(r.timers.all()) == 0 {
		r.expireIdleWait(t)
	}
}

func TestAReadBesideADamagedNewestRecordEnds(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, live func(r *damagedRead, applied int32)) *damagedRead {
		r := watchDamaged(t, kvwatchtest.StartDamagedBucket(t, testBucketName, damagedBody,
			[2]string{"w.before", "body-before"}, [2]string{"w.after", "body-after"}, [2]string{"w.damaged", damagedBody}), nil, live)
		r.start(t)
		return r
	}
	t.Run("no later write", func(t *testing.T) {
		t.Parallel()
		r := start(t, func(*damagedRead, int32) {})
		r.expireIdleWait(t)
		r.requireWholeBut(t, false)
	})
	t.Run("a later write that ends the scan and is then removed", func(t *testing.T) {
		t.Parallel()
		r := start(t, func(r *damagedRead, _ int32) {
			if err := r.stream.Purge(testwait.Context(t), jetstream.WithPurgeSubject(testnats.KVSubject(testBucketName, "w.live"))); err != nil {
				t.Errorf("purge w.live: %v", err)
			}
		})
		r.put(t, "w.live")
		r.endScanOrWait(t)
		r.requireWholeBut(t, false)
	})
}

func deliversOnly(records int, endsScan bool) watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, jetstream.IncludeHistory())
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			delivered := 0
			for entry := range watcher.Updates() {
				if entry == nil || delivered == records {
					continue
				}
				updates <- entry
				if delivered++; delivered == records && endsScan {
					updates <- nil
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

func TestAReadBesideADamagedNewestRecordWaitsForAHealthyOneOnItsWay(t *testing.T) {
	t.Parallel()
	for name, endsScan := range map[string]bool{"the scan times out": false, "the scan ends": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn := kvwatchtest.StartDamaged(t, natsgo.KeyValueConfig{Bucket: testBucketName, History: 2}, []string{damagedBody},
				[2]string{"w.live", "older"}, [2]string{"w.before", "body-before"}, [2]string{"w.after", "body-after"},
				[2]string{"w.live", "newer"}, [2]string{"w.damaged", damagedBody})
			r := watchDamaged(t, conn, deliversOnly(3, endsScan), func(*damagedRead, int32) {})
			r.start(t)
			if endsScan {
				r.endScanOrWait(t)
			} else {
				r.expireIdleWait(t)
			}
			if r.w.Following() || len(r.into.completions()) != 0 {
				t.Fatal("the read completed while the newer record of w.live was still on its way")
			}

			r.timers.last(t, readAgainAfter).fire()
			eventually(t, "the next read to deliver the newer record of w.live", func() bool { return r.applied.Load() == 2 })
			r.expireIdleWait(t)
			if !r.w.Following() || !slices.Equal(r.w.Unread(), []string{"w.damaged"}) {
				t.Fatalf("the read that had the newer record: following %v, without %v (%v); want it whole without w.damaged alone", r.w.Following(), r.w.Unread(), r.w.Servable())
			}
		})
	}
}

func TestACopyOfABucketWithOnlyDamagedRecordsIsEmptyAndNamesEachKey(t *testing.T) {
	t.Parallel()
	keys := []string{"w.one", "w.three", "w.two"}
	var bodies []string
	var rows [][2]string
	for _, key := range keys {
		bodies, rows = append(bodies, "body-of-"+key), append(rows, [2]string{key, "body-of-" + key})
	}
	r := watchDamaged(t, kvwatchtest.StartDamaged(t, natsgo.KeyValueConfig{Bucket: testBucketName}, bodies, rows...), nil, func(*damagedRead, int32) {})
	r.w.Start()
	eventually(t, "the read to wait for its scan", func() bool { return len(r.timers.idleWaits()) != 0 })
	r.expireIdleWait(t)
	if !r.w.Following() {
		t.Fatalf("the read did not complete over a bucket that the leader cannot read: %v", r.w.Servable())
	}
	if held := r.into.keyList(); len(held) != 0 {
		t.Errorf("the copy holds %v, want nothing", held)
	}
	var named []string
	for _, line := range matching(r.records(), "WARN", unreadSettled) {
		named = append(named, fmt.Sprint(line["key"]))
	}
	slices.Sort(named)
	if unread := slices.Sorted(slices.Values(r.w.Unread())); !slices.Equal(unread, keys) || !slices.Equal(named, keys) {
		t.Errorf("the copy is without %v and the log names %v, want %v in both", unread, named, keys)
	}
}

func TestADamagedNewestRecordCostsNoReadOfEachKey(t *testing.T) {
	t.Parallel()
	const healthy = 300
	rows := [][2]string{{"w.before", "body-before"}}
	for i := range healthy {
		rows = append(rows, [2]string{fmt.Sprintf("w.key-%d", i), "body"})
	}
	conn := kvwatchtest.StartDamagedBucket(t, testBucketName, damagedBody,
		append(rows, [2]string{"w.after", "body-after"}, [2]string{"w.damaged", damagedBody})...)
	reads, err := conn.SubscribeSync("$JS.API.STREAM.MSG.GET.KV_" + testBucketName)
	if err != nil {
		t.Fatalf("subscribe to the reads of the leader: %v", err)
	}
	r := watchDamaged(t, conn, nil, func(*damagedRead, int32) {})
	r.start(t)
	r.expireIdleWait(t)
	r.requireWholeBut(t, false)
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if sent, _, err := reads.Pending(); err != nil || sent == 0 || sent > 10 {
		t.Errorf("the read asked the leader for %d records (%v) in a bucket of %d keys, want a few", sent, err, len(rows)+2)
	}
}
