package kvwatch_test

import (
	"context"
	"slices"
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

// Without a client request wait or a handle wait, nats.go's own default request wait bounds the
// create. The client's connection life check stays pending on the fake clock across the create, so
// the test rejects timers that stop once the create returns.
func TestALongLivedWatchCreateHasNoBoundOfEnvoysOwn(t *testing.T) {
	t.Parallel()
	fake := bustest.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
	client := bustest.Client(t, testnats.URL(t), bus.WithClock(fake))
	if wait := client.RequestWait(); wait != 0 {
		t.Fatalf("control: the client's request wait is %s, want none", wait)
	}
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	if err != nil {
		t.Fatalf("bucket: %v", err)
	}
	type create struct {
		deadline bool
		armed    []time.Time
	}
	created := make(chan create, 1)
	unbounded := scripted(kv, func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		_, deadline := ctx.Deadline()
		created <- create{deadline: deadline, armed: fake.Armed()}
		return kv.WatchAll(ctx)
	})
	handle := unbounded.handle()
	if wait := handle.DefaultWait(); wait != 0 {
		t.Fatalf("control: the handle's own wait is %s, want none", wait)
	}
	logger, _ := jsonLogger(t)
	w := kvwatch.New("test cache", handle, newSeen(), kvwatch.WithLogger(logger))
	t.Cleanup(w.Stop)
	w.Start()
	got := testwait.Receive(t, "the first start's create", created)
	if got.deadline {
		t.Fatal("the long-lived watch's create received a context that reports a deadline, a bound in place of nats.go's default request wait")
	}
	eventually(t, "the first read's completion", w.Following)
	if err := w.Err(); err != nil {
		t.Fatalf("the watcher whose create had no bound of Envoy's: %v", err)
	}
	if stopped := stoppedSince(got.armed, fake.Armed()); len(stopped) != 0 {
		t.Fatalf("the deadlines %v were pending on the client's clock while the create ran and were gone once it returned: a bound Envoy armed for the create (pending during the create: %v)", stopped, got.armed)
	}
}

func stoppedSince(during, after []time.Time) []time.Time {
	left := slices.Clone(after)
	var stopped []time.Time
	for _, at := range during {
		if i := slices.IndexFunc(left, at.Equal); i >= 0 {
			left = slices.Delete(left, i, i+1)
			continue
		}
		stopped = append(stopped, at)
	}
	return stopped
}
