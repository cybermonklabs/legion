package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// The per-socket bound holds on a real websocket upgrade, not only on a connection a test hands
// the filter: a socket that announces ten awareness clients reaches the other readers of its room,
// on its own process and on the other, as maxAwarenessClientsPerSocket of them. gorilla reads an
// upgraded connection through the buffered reader the hijack returns, which in the gorilla this
// repository's workspace builds is not reset onto the connection the hijack hands back, so a
// filter that only wraps the connection never sees a frame.
func TestADocumentSocketHoldsItsAwarenessBoundThroughARealUpgrade(t *testing.T) {
	t.Parallel()
	// Both processes run on a fake nothing moves, so the bound on the relay's send that carries
	// the marker below to bob (roomSyncSendTimeout) never ends it. Their rooms forget an awareness
	// client they hear nothing from after stagedAhead, not awarenessExpiry's thirty seconds: that
	// expiry runs on ygo's wall clock, which the fake does not reach, and its end drops the marker
	// the test waits for. ygo reads it as it creates each room, and the pair's settlement of its
	// seed loads task A's room before the pair is returned, so the pair sets it before that
	// settlement (newProcessPairExpiringOnClock).
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)), stagedAhead)
	// Each write to the readers' sockets, and ygo's wait for each socket's first frame (its
	// handshake deadline), ends at the test's give-up, not at ygo's ten and thirty seconds
	// (socketGiveUp). No socket has connected yet.
	pair.taskA.srv.PeerWriteTimeout, pair.taskB.srv.PeerWriteTimeout = socketGiveUp(t), socketGiveUp(t)
	pair.taskA.srv.HandshakeTimeout, pair.taskB.srv.HandshakeTimeout = socketGiveUp(t), socketGiveUp(t)
	// Each listener hub runs on a clock that nothing moves, so its idle wait and ping never end the
	// connection the marker crosses (INFRA-3149's ruling on pglisten's bounds).
	runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	carol := pair.openReader(t, pair.serverA, "carol")
	bob := pair.openReader(t, pair.serverB, "bob")
	mallory := pair.openReader(t, pair.serverA, "mallory")

	const (
		first     uint64 = 500_000
		announced        = 10
	)
	for client := first; client < first+announced; client++ {
		setAwareness(t, mallory, client, map[string]any{"user": map[string]any{"name": "mallory"}})
	}
	// A marker after the ten: the first client, which the bound lets through, once more in a state
	// the room has not held. The socket's frames reach its room in the order mallory sent them (the
	// filter rewrites each in turn, awareness_limit.go), and the room's changes reach carol, and
	// through the relay bob, in the order the room made them (awareness_relay.go). So a reader that
	// holds the marker holds whatever the ten frames before it left there, and the counts below
	// read the room's last word on them, with no span to wait out.
	marker := cursorOf("mallory", 1)
	setAwareness(t, mallory, first, marker)
	if err := carol.AwaitAwareness(t, holdsAwareness(first, marker)); err != nil {
		t.Fatalf("carol on task A never held the socket's marker: %v", err)
	}
	if err := bob.AwaitAwareness(t, holdsAwareness(first, marker)); err != nil {
		t.Fatalf("bob on task B never held the socket's marker: %v", err)
	}
	onA, onB := 0, 0
	for client := range carol.AwarenessStates() {
		if client >= first && client < first+announced {
			onA++
		}
	}
	for client := range bob.AwarenessStates() {
		if client >= first && client < first+announced {
			onB++
		}
	}
	if onA > maxAwarenessClientsPerSocket || onB > maxAwarenessClientsPerSocket {
		t.Fatalf("one document socket announced %d awareness clients and carol on task A holds %d of them, bob on task B %d; want at most %d each (maxAwarenessClientsPerSocket): the filter never read the socket's frames",
			announced, onA, onB, maxAwarenessClientsPerSocket)
	}
	if onA == 0 {
		t.Fatalf("carol on task A holds none of the socket's clients, so the socket's awareness never reached its room")
	}
}
