package docs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// The per-socket bound holds on a real websocket upgrade, not only on a connection a test hands
// the filter: a socket that announces ten awareness clients reaches the other readers of its room,
// on its own process and on the other, as maxAwarenessClientsPerSocket of them. gorilla reads an
// upgraded connection through the buffered reader the hijack returns. The gorilla this module's
// go.mod requires resets that reader onto the connection the hijack returns, which
// awarenessLimitWriter's Hijack makes the filter, after it resets the reader onto the filter
// itself, so every frame the socket sends passes through the filter.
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
	// connection the marker crosses.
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
	// filter rewrites each in turn, awareness_limit.go), and the room's changes reach carol in the
	// order the room made them, so once carol holds the marker she holds whatever the ten frames
	// before it left there, and her count reads the room's last word on them, with no span to wait
	// out. The room's changes do not reach bob in that order: the relay sends a client's state as
	// the room holds it at its flush, not in the order the room made the changes
	// (awareness_relay.go), so a batch the relay took while it held the first client alone can
	// bring bob the marker ahead of the clients the room took after it. So bob waits for each of
	// the socket's clients carol holds before his are counted: they are the ones task A's room
	// holds, and bob's states come only from that room, through the relay, so once he holds each of
	// them his count is final too.
	marker := cursorOf("mallory", 1)
	setAwareness(t, mallory, first, marker)
	if err := carol.AwaitAwareness(t, holdsAwareness(first, marker)); err != nil {
		t.Fatalf("carol on task A never held the socket's marker: %v", err)
	}
	if err := bob.AwaitAwareness(t, holdsAwareness(first, marker)); err != nil {
		t.Fatalf("bob on task B never held the socket's marker: %v", err)
	}
	var carolHolds []uint64
	carolStates := carol.AwarenessStates()
	for client := first; client < first+announced; client++ {
		if _, held := carolStates[client]; held {
			carolHolds = append(carolHolds, client)
		}
	}
	if err := bob.AwaitAwareness(t, func(states map[uint64]json.RawMessage) bool {
		for _, client := range carolHolds {
			if _, held := states[client]; !held {
				return false
			}
		}
		return true
	}); err != nil {
		t.Fatalf("bob on task B never held each of the socket's clients carol on task A holds, %v: %v", carolHolds, err)
	}
	onA, onB := len(carolHolds), 0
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
