package session

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A background repair attempt whose lookup of the known-session bucket (openKnownBucket's
// KeyValue, a STREAM.INFO of the bucket's stream) reached the server, and whose answer the drop of
// its connection then cut off, ends with ErrRequestLostWithConnection within 100 ms of nats.go's
// report of the drop, read from a status listener registered before the cut, while the connection
// is still down; the attempt lets repairMu go as it ends (retryRepair), so the lock is free at once,
// and the repair's next attempt, once the connection is back and the bucket exists, opens it.
//
// The store's client goes through a hold (testnats.ReplyHold) that withholds the answer to the
// bucket's lookup once it is armed, and the store's timers run on a fake clock the row moves: the
// repair makes an attempt only at a move, so the lookup the hold withholds is the first request
// of the attempt the move starts, and no attempt of the repair's own holds repairMu when the row
// takes it. The attempt's own bound (repairAttemptTimeout) is armed on that clock, and the
// lookup's wait (WithKnownSessionOpenWait) is the time left to the test's give-up, so neither ends
// the attempt before the loss does.
//
// The negative control is the lookup sent with no watch of its connection (the refusal-reading
// context's KeyValue unwatched): the attempt then holds repairMu through the drop until the
// lookup's own wait ends, and the row fails at its check of the attempt's error.
//
//nolint:paralleltest // the attempt's end is bounded to 100 ms after nats.go's report of the drop.
func TestAKnownBucketOpenLostWithItsConnectionLetsRepairMuGo(t *testing.T) {
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	type attemptEnd struct {
		err error
		at  time.Time
	}
	// The repair attempts only at the row's moves of timers, two in all.
	ends := make(chan attemptEnd, 4)
	timers := clocktest.New(time.Unix(0, 0))
	known, err := OpenKnownSessions(testwait.Context(t), client.Connection(), WithKnownSessionReplicas(1),
		WithKnownSessionTimers(timers), WithKnownSessionOpenWait(testwait.UntilGiveUp(t)),
		WithKnownSessionRepairs(func(err error) {
			select {
			case ends <- attemptEnd{err: err, at: time.Now()}:
			default:
			}
		}))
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
	conn := client.Connection()
	reports := conn.StatusChanged(natsgo.RECONNECTING, natsgo.DISCONNECTED, natsgo.CLOSED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	dropped := make(chan time.Time, 1)
	go func() {
		if _, open := <-reports; open {
			dropped <- time.Now()
		}
	}()
	timers.Set(first)
	testwait.Receive(t, "the hold to withhold the answer to the repair attempt's lookup of the bucket", held.Withheld())
	cut := time.Now()
	hold.Cut()
	got := testwait.Receive(t, "the end of the repair attempt whose lookup the drop cut off", ends)
	afterDrop := got.at.Sub(testwait.Receive(t, "nats.go's report of the connection's drop", dropped))
	t.Logf("the attempt ended %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterDrop, got.err)
	if !errors.Is(got.err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the repair attempt whose lookup the drop cut off ended with %v, want ErrRequestLostWithConnection", got.err)
	}
	if afterDrop > 100*time.Millisecond {
		t.Errorf("the attempt answered the loss %s after nats.go reported the drop, want within 100 ms", afterDrop)
	}
	if client.Connection().IsConnected() {
		t.Error("the attempt answered the loss only once the connection was back, want it while the connection was down")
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
	if end := testwait.Receive(t, "the end of the repair attempt once the connection is back", ends); end.err != nil {
		t.Fatalf("the repair attempt once the connection was back and the bucket existed ended with %v, want it to open the bucket", end.err)
	}
	if known.BucketMissing() || known.Unreadable() {
		t.Fatalf("the repair attempt reported opening the bucket, but the store has no watcher (missing %t, unreadable %t)", known.BucketMissing(), known.Unreadable())
	}
}
