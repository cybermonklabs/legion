package kvwatch_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// natsFirstHeartbeatCheck is when nats.go first checks an ordered consumer's idle heartbeats after
// its create: two 5 s heartbeat intervals (nats.go v1.55.0 js.go, orderedHeartbeatsInterval and
// hbcThresh). A check that heard nothing makes the consumer again from the record after the last
// one delivered, the stream's first sequence for a read that delivered none.
const natsFirstHeartbeatCheck = 10 * time.Second

// A watcher given a re-read backoff, and no scan idle timeout of its own, times a stalled scan out
// before nats.go first checks the read's consumer, so the retire that follows the time-out deletes
// that consumer before nats.go makes it again from the stream's first sequence, a walk the backoff
// does not hold back. The backoff option sets the timeout itself, so no caller pairs the backoff
// with the 10 s default.
func TestABackoffWatcherTimesAStalledScanOutBeforeNatsGoChecksItsConsumer(t *testing.T) {
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "one")
	timers := &pending{}
	w := kvwatch.New("test cache", scripted(kv, stallsAfter(0)).handle(), newSeen(), kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatch.WithStreamProbeInterval(0), kvwatch.WithRereadBackoff(backoff))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's scan idle wait", func() bool { return len(timers.idleWaits()) > 0 })
	if idle := timers.idleWaits()[0].delay; idle >= natsFirstHeartbeatCheck {
		t.Fatalf("the backoff watcher's scan idle wait is %v, want under nats.go's first heartbeat check at %v", idle, natsFirstHeartbeatCheck)
	}
}
