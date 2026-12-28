package outbox

import (
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// confirmsAsItIsRead is a connection whose ConnectionChanged answers every caller the channel that
// is current. Once armed, it is pending, and the next Connected answers false and is confirmed
// before it returns, with no change after that. A caller of ConnectionChanged that comes between
// waits for that read, at most a second, as a goroutine that was not scheduled yet does.
type confirmsAsItIsRead struct {
	Publisher
	mu        sync.Mutex
	changed   chan struct{}
	confirmed chan struct{}
	connected bool
	armed     bool
	asked     int
	read      int
}

func (p *confirmsAsItIsRead) change() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *confirmsAsItIsRead) Connected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.read++
	if p.connected {
		return true
	}
	if p.armed {
		p.armed, p.connected = false, true
		p.change()
		close(p.confirmed)
	}
	return false
}

func (p *confirmsAsItIsRead) ConnectionChanged() <-chan struct{} {
	p.mu.Lock()
	armed := p.armed
	p.mu.Unlock()
	if armed {
		select {
		case <-p.confirmed:
		case <-time.After(time.Second):
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked++
	return p.changed
}

func TestAStandbyWhoseConnectionConfirmsBetweenTheWatchersReadsTakesTheHold(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	box := scene.outbox
	listening := make(chan struct{}, 1)
	box.afterListening = notify(listening)
	connection := &confirmsAsItIsRead{Publisher: scene.publisher, changed: make(chan struct{}), confirmed: make(chan struct{})}
	box.deps.Publisher = connection
	written := scene.append(t, 3, 0, 0, 0)
	stop := runOn(t, box)
	defer stop()
	testwait.Receive(t, "the outbox listening", listening)
	testwait.Until(t, "the connection watched, and read as unconnected", func() (int, bool) {
		connection.mu.Lock()
		defer connection.mu.Unlock()
		return connection.read, connection.asked > 0 && connection.read > 0
	})
	time.Sleep(300 * time.Millisecond)
	connection.mu.Lock()
	connection.armed = true
	connection.change()
	connection.mu.Unlock()
	testwait.Receive(t, "the connection confirmed as the standby read it", connection.confirmed)

	published := func() bool {
		for _, event := range written {
			if publishedAt(t, scene.database, event.ID) == nil {
				return false
			}
		}
		return true
	}
	start := time.Now()
	for end := start.Add(15 * time.Second); time.Now().Before(end) && !published(); {
		time.Sleep(50 * time.Millisecond)
	}
	if published() {
		t.Logf("the %d waiting events published within %s of the confirmation", len(written), time.Since(start).Round(time.Millisecond))
		return
	}
	t.Errorf("15s after the connection was confirmed, none of the waiting events is published: the standby still waits, with Connected %t", connection.Connected())
	connection.mu.Lock()
	connection.change()
	connection.mu.Unlock()
	waitFor(t, "control: the events published once the connection changes once more", published)
	t.Log("control: one more change of the connection published them")
}
