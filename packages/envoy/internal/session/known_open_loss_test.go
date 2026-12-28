package session

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKnownBucketOpenLostWithItsConnectionLetsRepairMuGo(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	ends := make(chan error, 2)
	timers := clocktest.New(time.Unix(0, 0))
	known, err := OpenKnownSessions(testwait.Context(t), client.Connection(), WithKnownSessionReplicas(1),
		WithKnownSessionTimers(timers), WithKnownSessionOpenWait(testwait.UntilGiveUp(t)),
		WithKnownSessionRepairs(func(err error) { ends <- err }))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if known.Opened() || !known.BucketMissing() {
		t.Fatalf("control: the store did not find its bucket missing (opened %t, missing %t), so no repair attempts the bucket", known.Opened(), known.BucketMissing())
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
}
