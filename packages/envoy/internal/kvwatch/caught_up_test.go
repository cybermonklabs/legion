package kvwatch_test

import (
	"errors"
	"math"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestWaitCaughtUpAnswersBehindWhileTheCurrentReadLacksARecordTheReplacedWatcherDelivered(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	into := newSeen()
	var timers pending
	w := kvwatch.New("test cache", kv, into, kvwatchtest.WithoutStreamProbe(), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	armed := len(timers.idleWaits())

	held := newCreatedThenWritten(t)
	installed := make(chan error, 1)
	go func() { installed <- kvwatch.WatchOn(w, scripted(kv, held.step()).handle()) }()
	testwait.Receive(t, "the rewatch's watcher to receive its whole scan", held.scanned)
	if _, err := kv.Put("K", []byte("1")); err != nil {
		t.Fatalf("put K: %v", err)
	}
	eventually(t, "the replaced watcher's delivery of K", func() bool { return into.has("K") })
	held.let()
	if err := testwait.Receive(t, "the rewatch to install", installed); err != nil {
		t.Fatalf("the rewatch: %v", err)
	}
	eventually(t, "the rewatch's read to complete or wait for K", func() bool {
		return w.Following() || len(timers.idleWaits()) >= armed+2
	})
	if w.Following() {
		t.Fatalf("the rewatch's read completed while its watcher's delivery of K is held (K in the copy: %v); want it to wait for that delivery", into.has("K"))
	}

	progress, err := w.WaitCaughtUp(testwait.Context(t), 0)
	if err != nil {
		t.Fatalf("the barrier while K's delivery is held: %v", err)
	}
	if progress.CaughtUp {
		t.Fatalf("WaitCaughtUp = %+v while the current read has not applied K; want CaughtUp false until the current watcher delivers K", progress)
	}

	held.deliverLater()
	eventually(t, "the rewatch's read to complete once K is delivered", w.Following)
	progress, err = w.WaitCaughtUp(testwait.Context(t), math.MaxInt64)
	if err != nil || !progress.CaughtUp || !into.has("K") {
		t.Fatalf("WaitCaughtUp = %+v, %v once K was delivered, K in the copy %v; want CaughtUp true with K in the copy",
			progress, err, into.has("K"))
	}
}

// TestWaitCaughtUpRefusesAStreamReadAnotherCopyAnswered reads on a connection that no bus.Client owns: the
// clock of the client that bucket makes never ends the second in which the watcher asks for the leader.
func TestWaitCaughtUpRefusesAStreamReadAnotherCopyAnswered(t *testing.T) {
	t.Parallel()
	for _, answered := range notLeaderAnswers {
		t.Run(answered.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			_, held := bucket(t, uri)
			putKeys(t, held, "one")
			conn := testnats.Connect(t, uri)
			t.Cleanup(conn.Close)
			kv, err := bus.OpenKeyValue(testwait.Context(t), conn, jetStream(t, conn), testBucketName)
			if err != nil {
				t.Fatalf("open the bucket on a connection with the real clock: %v", err)
			}
			copyAnswers := answeredBy{JetStream: kv.Streams(), cluster: answered.cluster}
			w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), copyAnswers), newSeen(), kvwatchtest.WithoutStreamProbe())
			t.Cleanup(w.Stop)
			w.Start()
			eventually(t, "the first read's completion", w.Following)
			progress, err := w.WaitCaughtUp(testwait.Context(t), 0)
			if !errors.Is(err, kvwatch.ErrNotFromLeader) || progress.CaughtUp {
				t.Fatalf("WaitCaughtUp = %+v, %v on a stream read another copy answered; want ErrNotFromLeader and not caught up", progress, err)
			}
		})
	}
}
