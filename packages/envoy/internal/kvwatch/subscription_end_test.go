package kvwatch_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

// If this test fails because it is brittle, delete it.
func TestASubscriptionEndingMidScanNeverPanics(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		stopFirst bool
	}{
		{name: "stopped before its end is read", stopFirst: true},
		{name: "stopped after its end is read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			client, kv := clientBucket(t, uri)
			for i := range 300 {
				if _, err := kv.Put(fmt.Sprintf("k%04d", i), []byte("v")); err != nil {
					t.Fatalf("put: %v", err)
				}
			}

			held, released := make(chan struct{}), make(chan struct{})
			var holdOnce, releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(released) }) }
			into := withApply{seen: newSeen(), before: func(natsgo.KeyValueEntry) {
				holdOnce.Do(func() {
					close(held)
					<-released
				})
			}}
			creator, consuming := make(chan uint64, 1), make(chan uint64, 1)
			timers := &pending{}
			logger, logged := jsonLogger(t)
			w := kvwatch.New("test cache", scripted(kv, reader(subscribing(creator), consuming)).handle(), into,
				kvwatchtest.WithoutStreamProbe(), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithLogger(logger))
			t.Cleanup(w.Stop)
			t.Cleanup(release)
			w.Start()
			createdBy := testwait.Receive(t, "the watch to subscribe", creator)
			consumeID := testwait.Receive(t, "the watch to start consuming", consuming)
			testwait.Receive(t, "the scan's first record to reach the cache", held)
			testwait.Until(t, "this subscription's delivery to park on its full updates buffer", func() ([]string, bool) {
				return deliveryBlocked(createdBy, "github.com/nats-io/nats%2ego.(*Conn).subscribeLocked")
			})
			bustest.Close(t, client)

			if row.stopFirst {
				w.Stop()
				release()
				returned(t, "the stopped watch's consumer to return", consumeID)
				if err := w.Err(); err != nil {
					t.Errorf("Err after Stop = %v, want nil", err)
				}
				if warns := matching(logged(), "WARN", stoppedWarn); len(warns) != 0 {
					t.Errorf("the stopped watch logged %d stop warnings, want none", len(warns))
				}
				if waits := timers.armed(time.Minute); len(waits) != 0 {
					t.Errorf("the stopped watch armed %d repair waits, want none", len(waits))
				}
			} else {
				release()
				err := testwait.Until(t, "the watch to record the end of its subscription", func() (error, bool) {
					err := w.Err()
					return err, err != nil
				})
				if err.Error() != stoppedWarn {
					t.Fatalf("Err after the subscription closed = %v, want %q", err, stoppedWarn)
				}
				repair := timers.last(t, time.Minute)
				w.Stop()
				if !repair.stopped.Load() {
					t.Error("Stop left the ended watch's repair wait armed")
				}
				returned(t, "the ended watch's consumer to return", consumeID)
			}
		})
	}
}
