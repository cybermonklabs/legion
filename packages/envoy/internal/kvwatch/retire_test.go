package kvwatch_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
)

// natsFirstHeartbeatCheck is when nats.go first checks an ordered consumer's idle heartbeats after
// its create: two 5 s heartbeat intervals (nats.go v1.55.0 js.go, orderedHeartbeatsInterval and
// hbcThresh). A check that heard nothing makes the consumer again from the record after the last
// one delivered, the stream's first sequence for a read that delivered none.
const natsFirstHeartbeatCheck = 10 * time.Second

// delays is the delay of every wait the watcher armed, in the order it armed them.
func (p *pending) delays() []time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	delays := make([]time.Duration, 0, len(p.waits))
	for _, armed := range p.waits {
		delays = append(delays, armed.delay)
	}
	return delays
}

// first is the first wait the watcher armed, failing the test when it armed none.
func (p *pending) first(t *testing.T) *pendingWait {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.waits) == 0 {
		t.Fatal("the watcher armed no wait")
	}
	return p.waits[0]
}

// A watcher given a re-read backoff, and no scan idle timeout of its own, times a stalled scan out
// before nats.go first checks the read's consumer, so the retire that follows the time-out deletes
// that consumer before nats.go makes it again from the stream's first sequence, a walk the backoff
// does not hold back. The backoff option sets the timeout itself, so no caller pairs the backoff
// with the 10 s default. With the stream probe off, the first wait the watcher arms is its first
// read's scan idle wait.
func TestABackoffWatcherTimesAStalledScanOutBeforeNatsGoChecksItsConsumer(t *testing.T) {
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "one")
	timers := &pending{}
	w := kvwatch.New("test cache", scripted(kv, stallsAfter(0)).handle(), newSeen(), kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithRereadBackoff(backoff))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's scan idle wait", func() bool { return len(timers.delays()) > 0 })
	if idle := timers.delays()[0]; idle >= natsFirstHeartbeatCheck {
		t.Fatalf("the backoff watcher's scan idle wait is %v, want under nats.go's first heartbeat check at %v", idle, natsFirstHeartbeatCheck)
	}
}

// A watcher with a re-read backoff that retired its timed-out read keeps no subscription while the
// re-read waits, so no subscription's end records that its connection closed. NeedsRead says it
// needs a read once that connection is closed, before the re-read meets it, so a caller that repairs
// on NeedsRead (cistore.VerifyWatch's listing) makes it again on a live connection at once.
func TestARetiredWatcherWhoseConnectionClosedNeedsARead(t *testing.T) {
	conn, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "one")
	timers := &pending{}
	now := newClock()
	w := kvwatch.New("test cache", scripted(kv, stallsAfter(0)).handle(), newSeen(), kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithNow(now.Now), kvwatch.WithStreamProbeInterval(0), kvwatch.WithRereadBackoff(backoff))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's scan idle wait", func() bool { return len(timers.delays()) > 0 })
	now.advance(natsFirstHeartbeatCheck)
	timers.first(t).fire()
	eventually(t, "the re-read of the timed-out scan to be armed", func() bool { return len(timers.armed(backoff.Wait(0))) > 0 })
	if w.NeedsRead() {
		t.Fatal("the watcher needs a read while its re-read is armed and its connection is open")
	}

	conn.Close()
	if !w.NeedsRead() {
		t.Fatal("the retired watcher whose connection closed does not need a read; its re-read would only meet the closed connection")
	}
}
