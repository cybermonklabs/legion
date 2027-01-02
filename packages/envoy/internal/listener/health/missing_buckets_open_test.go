package health

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/healthtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestABucketDeletedBetweenTheStartsWaitAndItsOpenHoldsTheStart(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	config, _ := bus.CopiedBucketConfig(bus.CIStateBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the CI bucket: %v", err)
	}
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	missing := &MissingBuckets{}
	clk := clocktest.New(time.Now())
	ctx, cancel := context.WithCancel(testwait.Context(t))
	wait := func() error {
		return awaitCopiedBucketsOn(ctx, logger, func() natsgo.JetStreamContext { return js }, CopiedBuckets(true), missing, clk)
	}
	if err := wait(); err != nil {
		t.Fatalf("the start's wait with the bucket there: %v", err)
	}

	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the CI bucket: %v", err)
	}
	tries := make(chan error, 8)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		store, err := OpenExisting(wait, func() (*cistore.Store, error) {
			store, err := cistore.Open(ctx, conn, logger, cistore.WithReplicas(1))
			tries <- err
			return store, err
		})
		if err == nil {
			store.StopWatch()
		}
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the store's open to return", returned)
	})

	if err := testwait.Receive(t, "the store's first open", tries); !errors.Is(err, bus.ErrBucketMissing) {
		t.Fatalf("the store's open with its bucket deleted after the start's wait answered %v, want %v", err, bus.ErrBucketMissing)
	}
	for range 3 {
		next := clk.Now().Add(bucketWaitInterval)
		clk.AwaitArmedAt(t, "the wait's next read of the bucket", next)
		clk.Set(next)
	}
	clk.AwaitArmedAt(t, "the wait's read after the third", clk.Now().Add(bucketWaitInterval))
	if code, health := askHealthz(t, healthzOf(nil, missing)); code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthWaiting ||
		!slices.Equal(health.MissingBuckets, []string{bus.CIStateBucket}) {
		t.Fatalf("/healthz while the open waits = %d %+v, want 503 waiting naming %s", code, health, bus.CIStateBucket)
	}
	if len(tries) != 0 {
		t.Fatal("the store was opened again while its bucket was missing, want the open to wait")
	}
	healthtest.RequireBucketMissing(t, js, bus.CIStateBucket, "while the open waits")
	if !strings.Contains(logs.String(), missingBucketLine) {
		t.Fatalf("the wait never logged %q:\n%s", missingBucketLine, logs.String())
	}

	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the CI bucket again: %v", err)
	}
	clk.Advance(bucketWaitInterval)
	if err := testwait.Receive(t, "the store's open once the bucket was back", tries); err != nil {
		t.Fatalf("the store's open once the bucket is back: %v", err)
	}
	if names := missing.list(); len(names) != 0 {
		t.Fatalf("missing after the open = %v, want none", names)
	}
}
