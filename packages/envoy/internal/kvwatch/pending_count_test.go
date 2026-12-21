package kvwatch_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This test checks that a read keeps a window key. The read's consumer is made on an empty
// bucket and paused, so nats.go queues the scan's end at once, having found nothing pending
// (nats.go v1.56.1-0.20261214110948-3817e088bf1f jetstream/kv.go:1423-1431). Another listener
// then writes K@1 in the window, through its own connection, so the copy never holds K. Once the
// scan has ended, the read waits for its consumer to deliver K@1 (completeRead), and the other
// listener writes K@2, which replaces K@1 ahead of the paused consumer. The consumer is then
// resumed, and its first delivery is K@2. The read must hold K when it completes: the bucket held K
// when the read's scan ended, and holds it still.
func TestAReadHoldsAWindowKeyOnlyAnotherWriterWrote(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	_, other := bucket(t, uri)
	readHoldsAWindowKeyOnlyAnotherWriterWrote(t, kv, other)
}

// readHoldsAWindowKeyOnlyAnotherWriterWrote runs TestAReadHoldsAWindowKeyOnlyAnotherWriterWrote's
// order on the test bucket: kv is the handle the watcher reads, and other a handle on the same
// bucket through another connection, which another listener writes through.
func readHoldsAWindowKeyOnlyAnotherWriterWrote(t *testing.T, kv, other bus.KeyValue) {
	paused := newPausedWatch(t, kv.Streams())
	cache := newWindowCache(1)
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), scripted(kv, paused.step()), kv.Streams()), cache,
		kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	t.Cleanup(cache.letGo)
	w.Start()

	wait(t, paused.held.created, "the read's watch to make and pause its consumer")
	// A cluster's pause reply acknowledges the metadata proposal, not its application by the
	// consumer's leader. Wait for that leader's state before writing, or the consumer can
	// deliver K@1 before its pause takes effect.
	eventually(t, "the read's consumer to apply its pause", func() bool { return paused.consumerInfo(t).Paused })
	if _, err := other.Put("k", []byte("1")); err != nil {
		t.Fatalf("the other listener's window write of k: %v", err)
	}
	paused.held.let()
	// The scan's idle wait, armed as the read installs, and the one completeRead arms once the scan
	// has ended, while the read waits for K@1.
	eventually(t, "the read to wait past its scan's end, or to complete", func() bool {
		return cache.targetDone() || len(timers.idleWaits()) >= 2
	})
	if _, err := other.Put("k", []byte("2")); err != nil {
		t.Fatalf("the other listener's write of k that replaces K@1: %v", err)
	}
	paused.resume(t)
	eventually(t, "the read's completion", cache.targetDone)

	if got, want := bucketKeys(t, kv), []string{"k"}; !slices.Equal(got, want) {
		t.Fatalf("the bucket holds %v, want %v", got, want)
	}
	if !cache.has("k") {
		t.Fatalf("the completed read left the copy holding %v, want k: the bucket held it when the read's scan ended", cache.keyList())
	}
}

// A read that cannot learn the newest record of its keys from the stream's leader keeps every row
// and does not complete. The reader's grant leaves out the stream message get that read sends
// (bus.KeyValue.LastRevisionFromLeader), which the server refuses and leaves unanswered: the read
// ends once its own wait has, naming the server's refusal, keeps a row the bucket does not hold,
// and is read again. Once the grant allows the get, the re-read completes and sweeps the row. The
// watcher watches some keys, and a key it does not watch is the stream's last, so each read's
// stream read after its scan finds a record past what the read applied, and the read asks the
// leader.
//
// The bus names a refusal only to a client that owns its connection, and only once the read's own
// wait has ended on that client's clock (refusedAfter). That clock is the test's, moved past the
// wait (bus.RequestTimeout) only once the server has logged its refusal of the read. nats.go hands
// the client the server's refusal on a goroutine of its own, so a read whose wait ends before the
// client holds the refusal names only the silence; such a read is read again until one names the
// refusal.
func TestARowIsKeptWhileTheLeaderCannotBeAskedForTheNewestRecord(t *testing.T) {
	t.Parallel()
	const held = "a.held-by-the-copy"
	// The delay of the re-read a read that completes nothing arms (kvwatch's rereadDelay).
	const rereadDelay = 5 * time.Second
	stream := "KV_" + testBucketName
	leaderRead := "$JS.API.STREAM.MSG.GET." + stream
	refusal := `Permissions Violation for Publish to "` + leaderRead + `"`
	// Every request the bucket's create, its writes, the watcher's stream reads and its watches send,
	// and not the leader read.
	allow := []string{"_INBOX.>", "$JS.API.INFO", "$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.CREATE." + stream,
		"$JS.API.CONSUMER.>", "$JS.FC.>", "$KV." + testBucketName + ".>"}
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, allow...)
	fake := clocktest.New(time.Now())
	client := bustest.Client(t, grant.URL, bustest.Answered(t, bus.WithClock(fake), bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	if err != nil {
		t.Fatalf("bucket: %v", err)
	}
	putKeys(t, kv, "a.one", "b.unwatched")
	into := newSeen()
	into.hold(held)
	timers := &pending{}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", kv, into, kvwatch.WithKeys("a.*"), kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithLogger(logger))
	t.Cleanup(w.Stop)
	w.Start()

	from := 0
	testwait.Until(t, "a read's WARN to name the server's refusal of its leader read", func() (string, bool) {
		rereads := len(timers.armed(rereadDelay))
		if rereads != 0 {
			from = len(grant.Log())
			timers.last(t, rereadDelay).fire()
		}
		if testwait.Until(t, "the server to log its refusal of the read's leader read, or a read to complete", func() (bool, bool) {
			refused := strings.Contains(grant.Log()[from:], refusal)
			return refused, refused || len(into.completions()) != 0
		}) {
			fake.Advance(bus.RequestTimeout)
		}
		eventually(t, "the read to arm its re-read, or to complete", func() bool {
			return len(timers.armed(rereadDelay)) > rereads || len(into.completions()) != 0
		})
		if done := len(into.completions()); done != 0 || w.Following() || !into.has(held) {
			t.Fatalf("after the leader read the grant refuses: %d reads completed, Following %v, copy %v; want none completed, not following, %s kept",
				done, w.Following(), into.keyList(), held)
		}
		var warned []string
		for _, record := range records() {
			if record["level"] == "WARN" {
				warned = append(warned, fmt.Sprint(record["error"]))
			}
		}
		if len(warned) != rereads+1 {
			t.Fatalf("%d reads logged %q at WARN, want one line each", rereads+1, warned)
		}
		last := warned[rereads]
		named := strings.Contains(last, refusal)
		if silent := strings.Contains(last, context.DeadlineExceeded.Error()) || strings.Contains(last, natsgo.ErrTimeout.Error()); !named && !silent {
			t.Fatalf("the read whose leader read the grant refuses logged %q at WARN, want it to name %q", last, refusal)
		}
		return last, named
	})

	grant.Grant(t, append(allow, leaderRead)...)
	timers.last(t, rereadDelay).fire()
	eventually(t, "the re-read to complete once the grant allows its leader read", func() bool { return len(into.completions()) == 1 })
	if into.has(held) || !into.has("a.one") {
		t.Fatalf("after the re-read: kept row %v, bucket's row %v; want the kept row swept, the bucket's kept", into.has(held), into.has("a.one"))
	}
}

// pausedWatch is a first read's watch whose consumer the server holds paused from its creation
// until resume (nats-server v2.11+ consumer pause, which stops delivery before the consumer
// fetches its next record, v2.15.4 consumer.go:5608-5612): the watch creates its watcher on the
// bucket, pauses the watcher's consumer, and holds the watcher, as heldCreate does, until the test
// lets it go. Records written meanwhile are stored and not delivered, so the bucket can replace one
// ahead of the consumer's cursor.
type pausedWatch struct {
	// ctx bounds the requests the test makes of the consumer, and lends its deadline to the
	// pause's: the moment the test's waits give up (testwait.Context).
	ctx     context.Context
	held    *heldCreate
	streams jetstream.JetStream

	mu       sync.Mutex
	consumer string
}

func newPausedWatch(t *testing.T, streams jetstream.JetStream) *pausedWatch {
	return &pausedWatch{ctx: testwait.Context(t), held: newHeldCreate(t), streams: streams}
}

func (p *pausedWatch) step() watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx)
		if err == nil {
			err = p.pause(ctx)
		}
		close(p.held.created)
		<-p.held.release
		return watcher, err
	}
}

// pause pauses the bucket's one consumer, the watcher's, for an hour. Its requests end with ctx,
// the watch's, or at the moment the test's waits give up (p.ctx's deadline), whichever comes
// first.
func (p *pausedWatch) pause(ctx context.Context) error {
	if end, bounded := p.ctx.Deadline(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end)
		defer cancel()
	}
	stream, err := p.streams.Stream(ctx, "KV_"+testBucketName)
	if err != nil {
		return err
	}
	var names []string
	lister := stream.ConsumerNames(ctx)
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		return err
	}
	if len(names) != 1 {
		return &unexpectedConsumers{names: names}
	}
	if _, err := stream.PauseConsumer(ctx, names[0], time.Now().Add(time.Hour)); err != nil {
		return err
	}
	p.mu.Lock()
	p.consumer = names[0]
	p.mu.Unlock()
	return nil
}

// resume resumes the paused consumer.
func (p *pausedWatch) resume(t *testing.T) {
	t.Helper()
	ctx := p.ctx
	p.mu.Lock()
	consumer := p.consumer
	p.mu.Unlock()
	if _, err := p.streams.ResumeConsumer(ctx, "KV_"+testBucketName, consumer); err != nil {
		t.Fatalf("resume the read's consumer %s: %v", consumer, err)
	}
}

// consumerInfo asks the read's consumer's leader for its current state (CONSUMER.INFO), its
// applied pause included.
func (p *pausedWatch) consumerInfo(t *testing.T) *jetstream.ConsumerInfo {
	t.Helper()
	ctx := p.ctx
	p.mu.Lock()
	consumer := p.consumer
	p.mu.Unlock()
	handle, err := p.streams.PushConsumer(ctx, "KV_"+testBucketName, consumer)
	if err != nil {
		t.Fatalf("look up the read's consumer %s: %v", consumer, err)
	}
	info, err := handle.Info(ctx)
	if err != nil {
		t.Fatalf("read the read's consumer %s: %v", consumer, err)
	}
	return info
}

// unexpectedConsumers is the error of a pause that found other than the one consumer it pauses.
type unexpectedConsumers struct{ names []string }

func (e *unexpectedConsumers) Error() string {
	return "the bucket's stream has consumers " + strings.Join(e.names, ", ") + ", want only the read's"
}
