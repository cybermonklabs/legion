package session

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An open of the known-session bucket waits openWait for each send of its create, not
// bus.RequestTimeout. A relay drops the first create, so the bus must send it again. The client's
// clock is a fake. The test moves it once, to the earliest deadline pending on it, and requires
// that deadline to be openWait after the clock's start. The open must then return a handle that
// writes and reads a key, and the relay must have seen a second create. One case is the deployed
// wait, knownBucketOpenWait; the other is 1 s, so a wait fixed at 2 s fails it. The bucket's name
// is fixed, so each case starts a server of its own. The row moves its fake only after the relay
// has seen the dropped create and reads the earliest deadline, so it takes the real-clock bound off
// the create's sends (bus.WithoutRealClockBound): a stall of the wall clock past openWait cannot
// end the dropped try before the row moves its fake.
func TestAKnownBucketCreateSentAgainWaitsTheOpenWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		openWait time.Duration
	}{
		{name: "deployed", openWait: knownBucketOpenWait},
		{name: "one second", openWait: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, uri := testnats.Start(t)
			relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.CREATE.KV_"+bus.KnownSessionBucket)
			start := time.Unix(0, 0)
			fake := clocktest.New(start)
			client, err := bus.Connect([]string{relay.URL()}, bus.WithName(t.Name()), bus.WithClock(fake))
			if err != nil {
				t.Fatalf("connect through the relay: %v", err)
			}
			bustest.Fixture(client.Conn)
			t.Cleanup(client.Close)
			relay.Arm(1)

			var got struct {
				kv  bus.KeyValue
				err error
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				got.kv, got.err = openKnownBucket(bus.WithoutRealClockBound(t.Context()), client.Conn, 1, tc.openWait, knownBucketServeWait)
			}()
			ended := func() bool {
				select {
				case <-done:
					return true
				default:
					return false
				}
			}
			testwait.Until(t, "the relay to see the bucket's first create, which it drops (or the open to end)", func() (int, bool) {
				sent := relay.Sent()
				return sent, sent >= 1 || ended()
			})
			if relay.Sent() < 1 {
				t.Fatalf("the open ended before it sent the bucket's create: %v", got.err)
			}
			armed, moved := fake.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
				if len(armed) == 0 {
					return time.Time{}, false
				}
				return armed[0], true
			})
			if !moved {
				t.Fatal("the relay dropped the bucket's create, but no deadline is pending on the client's clock")
			}
			testwait.Receive(t, "the open to return after its dropped create", done)

			if want := start.Add(tc.openWait); !armed[0].Equal(want) {
				t.Errorf("the earliest deadline on the client's clock was %s after its start, want %s, the open's wait",
					armed[0].Sub(start), tc.openWait)
			}
			if got.err != nil {
				t.Fatalf("open the bucket after its dropped create: %v", got.err)
			}
			const key, value = "open-wait", "held"
			if _, err := got.kv.Put(key, []byte(value)); err != nil {
				t.Fatalf("put %s through the handle the open returned: %v", key, err)
			}
			entry, err := got.kv.Get(key)
			if err != nil {
				t.Fatalf("get %s through the handle the open returned: %v", key, err)
			}
			if string(entry.Value()) != value {
				t.Fatalf("get %s through the handle the open returned = %q, want %q", key, entry.Value(), value)
			}
			if sent := relay.Sent(); sent < 2 {
				t.Fatalf("the relay saw %d creates, want the dropped one and at least one more", sent)
			}
		})
	}
}
