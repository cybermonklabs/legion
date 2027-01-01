package kvwatch_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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

func readHoldsAWindowKeyOnlyAnotherWriterWrote(t *testing.T, kv, other bus.KeyValue) {
	paused := newPausedWatch(t, kv.Streams())
	cache := newWindowCache(1)
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), scripted(kv, paused.step()), kv.Streams()), cache,
		kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	t.Cleanup(cache.letGo)
	w.Start()

	wait(t, paused.held.created, "the read's watch to make and pause its consumer")
	if _, err := other.Put("k", []byte("1")); err != nil {
		t.Fatalf("the other listener's window write of k: %v", err)
	}
	paused.held.let()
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
	stream := "KV_" + testBucketName
	leaderRead := "$JS.API.STREAM.MSG.GET." + stream
	refusal := `Permissions Violation for Publish to "` + leaderRead + `"`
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
		kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatchtest.WithoutStreamProbe(), kvwatch.WithLogger(logger))
	t.Cleanup(w.Stop)
	w.Start()

	from := 0
	testwait.Until(t, "a read's WARN to name the server's refusal of its leader read", func() (string, bool) {
		rereads := len(timers.all())
		if rereads != 0 {
			from = len(grant.Log())
			timers.all()[rereads-1].fire()
		}
		if testwait.Until(t, "the server to log its refusal of the read's leader read, or a read to complete", func() (bool, bool) {
			refused := strings.Contains(grant.Log()[from:], refusal)
			return refused, refused || len(into.completions()) != 0
		}) {
			fake.Advance(bus.RequestTimeout)
		}
		eventually(t, "the read to arm its re-read, or to complete", func() bool {
			return len(timers.all()) > rereads || len(into.completions()) != 0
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
	waits := timers.all()
	waits[len(waits)-1].fire()
	eventually(t, "the re-read to complete once the grant allows its leader read", func() bool { return len(into.completions()) == 1 })
	if into.has(held) || !into.has("a.one") {
		t.Fatalf("after the re-read: kept row %v, bucket's row %v; want the kept row swept, the bucket's kept", into.has(held), into.has("a.one"))
	}
}

func (p *pending) all() []*pendingWait {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.waits)
}

type pausedWatch struct {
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
	return p.stepOnceSent(jetstream.AllKeys, 0, func() {})
}

func (p *pausedWatch) stepOnceSent(keys string, sequence uint64, made func()) watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		before, err := p.consumers(ctx)
		var watcher jetstream.KeyWatcher
		if err == nil {
			watcher, err = kv.Watch(ctx, keys)
		}
		if err == nil {
			made()
			if sequence != 0 {
				err = p.awaitSent(ctx, before, sequence)
			}
		}
		if err == nil {
			err = p.pause(ctx, before)
		}
		close(p.held.created)
		<-p.held.release
		return watcher, err
	}
}

func (p *pausedWatch) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	if end, bounded := p.ctx.Deadline(); bounded {
		return context.WithDeadline(ctx, end)
	}
	return ctx, func() {}
}

func (p *pausedWatch) consumers(ctx context.Context) ([]string, error) {
	ctx, cancel := p.bounded(ctx)
	defer cancel()
	stream, err := p.streams.Stream(ctx, "KV_"+testBucketName)
	if err != nil {
		return nil, err
	}
	var names []string
	lister := stream.ConsumerNames(ctx)
	for name := range lister.Name() {
		names = append(names, name)
	}
	return names, lister.Err()
}

func (p *pausedWatch) pause(ctx context.Context, before []string) error {
	ctx, cancel := p.bounded(ctx)
	defer cancel()
	names, err := p.consumers(ctx)
	if err != nil {
		return err
	}
	names = slices.DeleteFunc(names, func(name string) bool { return slices.Contains(before, name) })
	if len(names) != 1 {
		return &unexpectedConsumers{names: names}
	}
	if _, err := p.streams.PauseConsumer(ctx, "KV_"+testBucketName, names[0], time.Now().Add(time.Hour)); err != nil {
		return err
	}
	p.mu.Lock()
	p.consumer = names[0]
	p.mu.Unlock()
	return nil
}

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

func (p *pausedWatch) awaitSent(ctx context.Context, before []string, sequence uint64) error {
	ctx, cancel := p.bounded(ctx)
	defer cancel()
	return awaitSent(ctx, p.streams, before, sequence)
}

func awaitSent(ctx context.Context, streams jetstream.JetStream, before []string, sequence uint64) error {
	stream, err := streams.Stream(ctx, "KV_"+testBucketName)
	if err != nil {
		return err
	}
	var listed error
	err = testwait.InHelper("awaitSent", fmt.Sprintf("the watch's consumer to send record %d", sequence), func() bool {
		sent := false
		lister := stream.ListConsumers(ctx)
		for info := range lister.Info() {
			sent = sent || !slices.Contains(before, info.Name) && info.Delivered.Stream >= sequence
		}
		listed = lister.Err()
		return sent || listed != nil
	})
	if listed != nil {
		return fmt.Errorf("wait for the watch's consumer to send record %d: %w", sequence, listed)
	}
	return err
}

type unexpectedConsumers struct{ names []string }

func (e *unexpectedConsumers) Error() string {
	return "the watch added the consumers " + strings.Join(e.names, ", ") + " to the bucket's stream, want only the read's"
}
