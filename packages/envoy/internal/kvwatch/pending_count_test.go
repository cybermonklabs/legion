package kvwatch_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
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
