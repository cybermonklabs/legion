package kvwatch_test

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWaitCaughtUpAnswersBehindWhileTheCurrentReadLacksARecordTheReplacedWatcherDelivered(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	into := newSeen()
	var timers pending
	w := kvwatch.New("test cache", kv, into, kvwatch.WithStreamProbeInterval(0), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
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
	if observation, err := w.Observe(testwait.Context(t), 0); err != nil || observation.CaughtUp {
		t.Fatalf("observation while a stored record is missing: %+v, %v", observation, err)
	}

	held.deliverLater()
	eventually(t, "the rewatch's read to complete once K is delivered", w.Following)
	progress, err = w.WaitCaughtUp(testwait.Context(t), math.MaxInt64)
	if err != nil || !progress.CaughtUp || !into.has("K") {
		t.Fatalf("WaitCaughtUp = %+v, %v once K was delivered, K in the copy %v; want CaughtUp true with K in the copy",
			progress, err, into.has("K"))
	}
	before, err := w.Observe(testwait.Context(t), math.MaxInt64)
	if err != nil || !before.CaughtUp {
		t.Fatalf("observation once the record arrived: %+v, %v", before, err)
	}
	w.Disconnected()
	during, err := w.Observe(testwait.Context(t), 0)
	if err != nil || during.CaughtUp {
		t.Fatalf("a disconnected copy's observation: %+v, %v", during, err)
	}
	if err := kvwatch.WatchOn(w, kv); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the recovered read to follow", w.Following)
	after, err := w.Observe(testwait.Context(t), math.MaxInt64)
	if err != nil || !after.CaughtUp || after.Generation == before.Generation {
		t.Fatalf("disconnect and recovery did not break continuity: before %+v, after %+v, %v", before, after, err)
	}
}

func TestWaitCaughtUpRefusesAStreamReadAnotherCopyAnswered(t *testing.T) {
	t.Parallel()
	for _, answered := range notLeaderAnswers {
		t.Run(answered.name, func(t *testing.T) {
			t.Parallel()
			_, kv := bucket(t, testnats.URL(t))
			putKeys(t, kv, "one")
			copyAnswers := answeredBy{JetStream: kv.Streams(), cluster: answered.cluster}
			w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), copyAnswers), newSeen(), kvwatch.WithStreamProbeInterval(0))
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

type laterStreams struct {
	jetstream.JetStream
	later atomic.Pointer[jetstream.JetStream]
}

func (s *laterStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if later := s.later.Load(); later != nil {
		return (*later).Stream(ctx, name)
	}
	return s.JetStream.Stream(ctx, name)
}

func TestACopyIsLevelOnlyWhileItFollowsTheStreamItsLeaderAnswersFor(t *testing.T) {
	t.Parallel()
	type row struct {
		name   string
		change func(*kvwatch.Watcher, *laterStreams)
		level  bool
	}
	answeredFrom := func(by func(jetstream.JetStream) jetstream.JetStream) func(*kvwatch.Watcher, *laterStreams) {
		return func(_ *kvwatch.Watcher, streams *laterStreams) {
			later := by(streams.JetStream)
			streams.later.Store(&later)
		}
	}
	rows := []row{
		{"nothing changed", func(*kvwatch.Watcher, *laterStreams) {}, true},
		{"the copy lost its connection", func(w *kvwatch.Watcher, _ *laterStreams) { w.Disconnected() }, false},
		{"a bucket made again under the name", answeredFrom(func(js jetstream.JetStream) jetstream.JetStream {
			return createdAs{JetStream: js, created: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)}
		}), false},
	}
	for _, answered := range notLeaderAnswers {
		rows = append(rows, row{answered.name, answeredFrom(func(js jetstream.JetStream) jetstream.JetStream {
			return answeredBy{JetStream: js, cluster: answered.cluster}
		}), false})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, kv := bucket(t, testnats.URL(t))
			putKeys(t, kv, "one")
			streams := &laterStreams{JetStream: kv.Streams()}
			w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), streams), newSeen(), kvwatch.WithStreamProbeInterval(0))
			t.Cleanup(w.Stop)
			w.Start()
			eventually(t, "the first read's completion", w.Following)
			if level, err := w.Level(testwait.Context(t)); err != nil || !level {
				t.Fatalf("Level = %t, %v once the copy has read the bucket, want true", level, err)
			}
			row.change(w, streams)
			if level, err := w.Level(testwait.Context(t)); err != nil || level != row.level {
				t.Fatalf("Level = %t, %v, want %t", level, err, row.level)
			}
		})
	}
}
