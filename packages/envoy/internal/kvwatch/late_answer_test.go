package kvwatch_test

import (
	"context"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type lateLeader struct {
	natsgo.KeyValue
	real  bus.KeyValue
	from  int64
	names uint64
	asked atomic.Int64
}

func (l *lateLeader) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	if l.asked.Add(1) >= l.from {
		return l.names, nil
	}
	return l.real.LastRevisionFromLeader(ctx, keys)
}

// A server that has not stored the last writes yet names an older record as the newest one. The
// read knows from its stream's state, or from the keys it is owed, that there is more, so it does
// not take that answer as the end of what it waits for: k, which this listener wrote through the
// copy in the read's window, stays. In the last row only a second question would get a late answer,
// and the read asks once.
func TestALateNewestRecordEndsNoReadThatIsOwedAKey(t *testing.T) {
	t.Parallel()
	for _, late := range []struct {
		name     string
		window   []string
		from     int64
		names    uint64
		follower bool
	}{
		{name: "at the scan's end, naming no record", window: []string{"k", "j"}, from: 1},
		{name: "at the scan's end, naming an older record", window: []string{"j", "k"}, from: 1, names: 1},
		{name: "at the scan's end, as late as a follower's stream state", window: []string{"j", "k"}, from: 1, names: 1, follower: true},
		{name: "after the gap", window: []string{"k", "j"}, from: 2, names: 2},
	} {
		t.Run(late.name, func(t *testing.T) {
			t.Parallel()
			r := startPausedRead(t, func(kv bus.KeyValue) natsgo.KeyValue {
				return &lateLeader{KeyValue: kv.Legacy(), real: kv, from: late.from, names: late.names}
			})
			for _, key := range late.window {
				if key != "k" {
					putKeys(t, r.other, key)
				} else if outcome := r.cache.writeThrough(t, r.w, key); outcome != kvwatch.Applied {
					t.Fatalf("the window write of k into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
				}
			}
			if late.follower {
				r.answerFromAFollowerAt(late.names)
			}
			r.paused.held.let()
			replaceBeforeDelivery(t, r.w, r.cache, r.other, r.paused)
			if !r.cache.has("k") {
				t.Fatalf("the read removed k, which the bucket held from its window write on: the copy holds %v", r.cache.keyList())
			}
		})
	}
}

// The bucket is empty when the read's consumer is made, k is written in the read's window, and the
// stream's state at the scan's end comes from a follower that has stored no record yet: it names
// 0. The leader lists k, so the read is owed it, and its wait ends as any other: with k's delivery,
// or with a re-read once its consumer has gone quiet.
func TestAReadOwedAKeyByAFollowerThatHasStoredNothingEnds(t *testing.T) {
	t.Parallel()
	for _, ending := range []struct {
		name string
		end  func(t *testing.T, r *pausedRead)
	}{
		{name: "k is delivered", end: func(t *testing.T, r *pausedRead) {
			r.paused.resume(t)
			eventually(t, "the read's completion", r.w.Following)
		}},
		{name: "the consumer goes quiet", end: func(t *testing.T, r *pausedRead) {
			r.now.advance(kvwatch.ScanIdleTimeout)
			r.timers.lastIdle(t).fire()
			eventually(t, "the read to be read again", func() bool { return len(r.timers.armed(readAgainAfter)) == 1 })
		}},
	} {
		t.Run(ending.name, func(t *testing.T) {
			t.Parallel()
			r := startPausedRead(t, bus.KeyValue.Legacy)
			putKeys(t, r.other, "k")
			r.answerFromAFollowerAt(0)
			r.paused.held.let()
			eventually(t, "the read to wait past its scan's end", func() bool { return kvwatch.Waiting(r.w) })
			ending.end(t, r)
		})
	}
}

// The stream's state at the scan's end comes from a follower that has stored nothing, and the
// leader names j as the newest record. The list of keys then comes from a server that has stored
// less than j, does not hold k and calls itself the leader. The read knows of j, so it takes no
// list that ends before it. If it did, it would owe nothing and complete at j, with k written again
// and gone from what its consumer delivers up to there.
func TestALateListEndsNoReadThatKnowsOfANewerRecord(t *testing.T) {
	t.Parallel()
	r := startPausedRead(t, func(kv bus.KeyValue) natsgo.KeyValue {
		return &lateLeader{KeyValue: kv.Legacy(), real: kv, from: 1, names: 2}
	})
	if outcome := r.cache.writeThrough(t, r.w, "k"); outcome != kvwatch.Applied {
		t.Fatalf("the window write of k into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	putKeys(t, r.other, "j")
	_, behind := testnats.Start(t)
	bucket(t, behind)
	r.answerFromAFollowerAt(0)
	r.streams.conn.Store(testnats.Connect(t, behind))
	r.paused.held.let()
	eventually(t, "the read to wait past its scan's end, or to be read again", func() bool {
		return kvwatch.Waiting(r.w) || len(r.timers.armed(readAgainAfter)) == 1
	})
	if kvwatch.Waiting(r.w) {
		putKeys(t, r.other, "k")
		r.paused.resume(t)
		eventually(t, "the read's completion", r.cache.targetDone)
	}
	if !r.cache.has("k") {
		t.Fatalf("the read removed k, which the bucket held from its window write on: the copy holds %v", r.cache.keyList())
	}
}

// The bucket is empty when the read's consumer is made, and this listener writes k in the read's
// window. At the scan's end the stream's state comes from a follower that has stored nothing, and a
// server that is behind names no newest record. The leader lists k, so the read is owed it. Its
// consumer goes quiet, and the leader's stream state then names k's record. The last list comes from
// a server that has stored nothing and calls itself the leader, so the read does not take it.
func TestALateListAtTheIdleWaitEndsNoRead(t *testing.T) {
	t.Parallel()
	r := startPausedRead(t, func(kv bus.KeyValue) natsgo.KeyValue {
		return &lateLeader{KeyValue: kv.Legacy(), real: kv, from: 1}
	})
	if outcome := r.cache.writeThrough(t, r.w, "k"); outcome != kvwatch.Applied {
		t.Fatalf("the window write of k into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	r.answerFromAFollowerAt(0)
	r.paused.held.let()
	eventually(t, "the read to wait for k past its scan's end", func() bool { return kvwatch.Waiting(r.w) })
	_, behind := testnats.Start(t)
	bucket(t, behind)
	r.streams.conn.Store(testnats.Connect(t, behind))
	r.streams.answerState(func(read streamRead) (jetstream.Stream, error) { return read() })
	r.now.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	eventually(t, "the read to be read again, or to complete", func() bool {
		return len(r.timers.armed(readAgainAfter)) == 1 || r.cache.targetDone()
	})
	if r.cache.targetDone() || !r.cache.has("k") {
		t.Fatalf("after the late list the read completed %v, and its copy holds %v; want it read again with k, which the bucket held from its window write on",
			r.cache.targetDone(), r.cache.keyList())
	}
}

type pausedRead struct {
	other   bus.KeyValue
	paused  *pausedWatch
	streams *leaderConn
	cache   *windowCache
	timers  *pending
	now     *clock
	w       *kvwatch.Watcher
}

func startPausedRead(t *testing.T, leader func(bus.KeyValue) natsgo.KeyValue) *pausedRead {
	t.Helper()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	_, other := bucket(t, uri)
	r := &pausedRead{other: other, paused: newPausedWatch(t, kv.Streams()), streams: &leaderConn{JetStream: kv.Streams()},
		cache: newWindowCache(1), timers: &pending{}, now: newClock()}
	r.streams.conn.Store(testnats.Connect(t, uri))
	script := scripted(kv, r.paused.step())
	script.legacy, script.streams = leader(kv), r.streams
	r.w = kvwatch.New("test cache", script.handle(), r.cache, kvwatch.WithAfterFunc(r.timers.afterFunc()), kvwatch.WithNow(r.now.Now),
		kvwatch.WithScanIdleAfterFunc(r.timers.idleFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(r.w.Stop)
	t.Cleanup(r.cache.letGo)
	r.w.Start()
	wait(t, r.paused.held.created, "the read's watch to make and pause its consumer")
	return r
}

func (r *pausedRead) answerFromAFollowerAt(sequence uint64) {
	r.streams.answerState(func(read streamRead) (jetstream.Stream, error) {
		return restated(read, func(info *jetstream.StreamInfo) {
			info.State.LastSeq, info.Cluster = sequence, notLeaderAnswers[0].cluster
		})
	})
}
