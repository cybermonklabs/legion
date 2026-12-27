package outbox

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// confirmsBetweenReads is a connection that reports two changes: pending, and then confirmed at the
// moment between the watcher's wake and its next ConnectionChanged.
type confirmsBetweenReads struct {
	Publisher
	connected atomic.Bool
	reads     atomic.Int32
	pending   chan struct{}
	settled   chan struct{}
	beforeTwo func()
}

func (p *confirmsBetweenReads) Connected() bool { return p.connected.Load() }

func (p *confirmsBetweenReads) ConnectionChanged() <-chan struct{} {
	switch p.reads.Add(1) {
	case 1:
		return p.pending
	case 2:
		p.beforeTwo()
		p.connected.Store(true)
	}
	return p.settled
}

func TestAStandbyWhoseConnectionConfirmsBetweenTheWatchersReadsTakesTheHold(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	box := scene.outbox
	var parks atomic.Int64
	box.afterStandbyWait = func() {
		if len(box.standbyWake) == 0 {
			parks.Add(1)
		}
	}
	listening := make(chan struct{}, 1)
	box.afterListening = notify(listening)
	connection := &confirmsBetweenReads{Publisher: scene.publisher, pending: make(chan struct{}), settled: make(chan struct{})}
	var parked int64
	connection.beforeTwo = func() {
		testwait.Until(t, "the standby waiting again after the pending report", func() (int64, bool) { now := parks.Load(); return now, now > parked })
	}
	box.deps.Publisher = connection
	stop := runOn(t, box)
	defer stop()
	testwait.Receive(t, "the outbox listening", listening)
	testwait.Until(t, "the standby waiting while its connection is not confirmed", func() (int64, bool) { now := parks.Load(); return now, now > 0 && len(box.standbyWake) == 0 })
	time.Sleep(200 * time.Millisecond)
	parked = parks.Load()
	close(connection.pending)
	testwait.Until(t, "the connection confirmed", func() (bool, bool) { now := connection.Connected(); return now, now })

	written := scene.append(t, 3, 0, 0, 0)
	for _, event := range written {
		scene.broker.Publish(event)
	}
	published := func() bool {
		for _, event := range written {
			if publishedAt(t, scene.database, event.ID) == nil {
				return false
			}
		}
		return true
	}
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end) && !published(); {
		time.Sleep(50 * time.Millisecond)
	}
	if !published() {
		t.Errorf("15s after the connection was confirmed and 3 events were committed, nothing is published: the standby still waits, with Connected %t", connection.Connected())
		box.signalStandby()
		waitFor(t, "control: the events published once the standby is woken by hand", published)
	}
}
