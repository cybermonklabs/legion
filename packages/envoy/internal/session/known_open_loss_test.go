//go:build testhooks

package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type streamsOfTheMarker struct{ jetstream.JetStream }

func (s streamsOfTheMarker) Stream(ctx context.Context, _ string) (jetstream.Stream, error) {
	return s.JetStream.Stream(ctx, bustest.MarkerStream)
}

func TestAKnownBucketWhoseFirstReadGetsAnotherStreamsAnswerIsReadAgain(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	bustest.ProvisionURL(t, url, 1)
	ends := make(chan error, 1)
	timers := clocktest.New(time.Unix(0, 0))
	known, err := OpenKnownSessions(testwait.Context(t), bustest.HeldClient(t, url).Connection(), append(givenUpKnownOptions(t), WithKnownSessionReplicas(1),
		WithKnownSessionTimers(timers), WithKnownSessionRepairs(func(err error) { ends <- err }),
		WithKnownSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), streamsOfTheMarker{kv.Streams()})
		}))...)
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	again := timers.Now().Add(knownBucketRetryFirst)
	timers.AwaitArmedAt(t, "the wait before the bucket is read again", again)
	if known.Opened() {
		t.Fatal("the store took the answer about another stream for the state of its bucket")
	}
	timers.Set(again)
	if err := testwait.Receive(t, "the end of the repair after the wrong answer", ends); err != nil {
		t.Fatalf("the repair after the wrong answer: %v", err)
	}
	testwait.Until(t, "the store to have read its bucket", func() (error, bool) { return known.ReadErr(), known.Opened() })
}

func TestAKnownBucketOpenLostWithItsConnectionLetsRepairMuGo(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	client := bustest.HeldClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
	ends := make(chan error, 2)
	timers := clocktest.New(time.Unix(0, 0))
	known, err := OpenKnownSessions(testwait.Context(t), client.Connection(), append(givenUpKnownOptions(t), WithKnownSessionReplicas(1),
		WithKnownSessionTimers(timers), WithKnownSessionRepairs(func(err error) { ends <- err }))...)
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if known.Opened() || !known.BucketMissing() {
		t.Fatalf("control: the store did not find its bucket missing (opened %t, missing %t), so no repair attempts the bucket", known.Opened(), known.BucketMissing())
	}
	beforeTheOpen := known.Look()
	if read, err := beforeTheOpen.Lookup("ses_a"); read.Held || err != nil {
		t.Errorf("a look at a missing bucket answers a session held %t, %v, want that the store holds none", read.Held, err)
	}
	first := timers.Now().Add(knownBucketRetryFirst)
	timers.AwaitArmedAt(t, "the repair's wait before its first attempt", first)

	held := hold.Hold("$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket)
	timers.Set(first)
	testwait.Receive(t, "the hold to withhold the answer to the repair attempt's lookup of the bucket", held.Withheld())
	hold.Cut()
	if err := testwait.Receive(t, "the end of the repair attempt whose lookup the drop cut off, while every reconnect is refused", ends); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the repair attempt whose lookup the drop cut off ended with %v, want bus.ErrRequestLostWithConnection", err)
	}
	if err := known.repairMu.LockContext(testwait.Context(t)); err != nil {
		t.Fatalf("repairMu was still held after the attempt that lost its lookup ended: %v", err)
	}
	known.repairMu.Unlock()

	hold.Restore()
	testwait.Until(t, "the store's client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connection().IsConnected()
	})
	bustest.ProvisionURL(t, url, 1)
	next := first.Add(2 * knownBucketRetryFirst)
	timers.AwaitArmedAt(t, "the repair's wait after the attempt that lost its lookup", next)
	timers.Set(next)
	if err := testwait.Receive(t, "the end of the repair attempt once the connection is back", ends); err != nil {
		t.Fatalf("the repair attempt once the connection was back and the bucket existed ended with %v, want it to open the bucket", err)
	}
	if known.BucketMissing() || known.Unreadable() {
		t.Fatalf("the repair attempt reported opening the bucket, but the store has no watcher (missing %t, unreadable %t)", known.BucketMissing(), known.Unreadable())
	}
	testwait.Eventually(t, "the store to have read its bucket", known.Opened)
	if err := register(t, known, KnownSession{SessionID: "ses_a"}); err != nil {
		t.Fatalf("record a session in the opened bucket: %v", err)
	}
	if _, held, err := known.Lookup("ses_a"); !held || err != nil {
		t.Fatalf("control: the opened store answers the recorded session held %t, %v", held, err)
	}
	if read, err := beforeTheOpen.Lookup("ses_a"); read.Held || err != nil {
		t.Errorf("a look from before the bucket opened answers the session held %t, %v, want that the store holds none, as it did at that look", read.Held, err)
	}
}
