package docs

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A peer that sends frame after frame of invented awareness clients - some announced and taken
// away again, some sent as null states straight away - must not grow a room's awareness without
// limit, on the process its socket is on or on the one the relay reaches: each entry, a tombstone
// included, is memory until a purge two expiries later, and the frames cost the peer nothing.
// Here 16 frames of 1,024 clients each reach task A, half taken away again and half sent as nulls.
// Task A's room may track no more than its own readers plus the relay's bound of live clients per
// process: 2 * maxAwarenessClientsPerRoom.
//
// Task B is held to what the product leaves it after each relayed apply, read after every one of
// them from the first frame on, not at one moment: its count peaks while the frames arrive and
// falls once their removals land. received frees every tombstone the apply left
// (reclaimAwarenessSlots, awarenessTombstoneAge of 1 ns), so after each apply task B holds its two
// readers' clients and the live clients of what it has applied, and those are one frame's at most:
// a frame's clients are taken away again before the next frame is announced, and a batch that
// carries one frame's removals and a later frame's states sends them in client order
// (awarenessNotifications), the earlier frame's lower ids, and so its removals, first. That bound,
// perFrame + 2, is below the room's cap (maxAwarenessClientsPerRoom), so a task B that kept the
// tombstones of the relayed removals fails it under production's cap and not only without it.
//
// Both processes run on a fake that stands where it starts and that the test never moves, so the
// bound on each send of their relays (roomSyncSendTimeout, relayClock) never ends one: every frame
// task A's relay sends reaches task B, however long Postgres takes to carry it. Their listener hubs
// run on a held clock (clocktest.Held, pglisten.Hub.Clock), which nothing moves, so the hub's idle
// wait and ping never end the connection a relayed frame crosses.
func TestRepeatedAwarenessFloodsDoNotGrowARoomsAwarenessWithoutLimit(t *testing.T) {
	t.Parallel()
	// Set ygo's wall-clock awareness expiry before either room loads, so it does not race
	// the marker's delivery while the service and listener clocks are held.
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.New(time.Now()), stagedAhead)
	hubClock := clocktest.Held()
	runAwarenessOnClock(t, pair.taskA, hubClock)
	mostOnB := runAwarenessRecordingHeldClients(t, pair.taskB, pair.artifactID, hubClock)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	aw, resident := pair.taskA.srv.GetAwareness(pair.artifactID)
	if !resident {
		t.Fatal("task A's room is not resident, so it has no awareness to flood")
	}

	const frames, perFrame = 16, 1024
	next := uint64(1_000_000)
	for frame := range frames {
		if frame%2 == 0 {
			if err := aw.ApplyUpdate(awarenessStates(next, perFrame, 1, floodState), "a peer of task A"); err != nil {
				t.Fatalf("frame %d: %v", frame, err)
			}
			if err := aw.ApplyUpdate(awarenessStates(next, perFrame, 1, "null"), "a peer of task A"); err != nil {
				t.Fatalf("frame %d's removal: %v", frame, err)
			}
		} else if err := aw.ApplyUpdate(awarenessStates(next, perFrame, 1, "null"), "a peer of task A"); err != nil {
			t.Fatalf("frame %d: %v", frame, err)
		}
		next += perFrame
	}

	bound := 2 * maxAwarenessClientsPerRoom
	testwait.Until(t, "task A's relay to have sent every batch of the frames", func() (string, bool) {
		relayed, sent := relayedClients(pair.taskA, pair.artifactID), relaySentAll(pair.taskA, pair.artifactID)
		return fmt.Sprintf("%d clients relayed, every batch sent: %t", relayed, sent), relayed == 0 && sent
	})
	onA, err := pair.taskA.heldAwarenessClients(pair.artifactID)
	if err != nil {
		t.Fatalf("read the awareness task A's room holds: %v", err)
	}
	if onA > bound {
		t.Errorf("after %d frames of %d invented awareness clients, task A's room tracks %d client entries, want at most %d: each frame grows the room by its clients until a purge two expiries later",
			frames, perFrame, onA, bound)
	}

	// Task B has applied every notification of the frames once it has applied alice's cursor, set
	// on task A after task A's relay sent the last of them: a room's batches are sent one flush at
	// a time (flush), each notification committed on task A's one NOTIFY connection before the
	// next is sent (send, roomSyncSender), Postgres delivers notifications in the order they
	// committed, and task B's one listener queues each on its awareness lane, which runs them one
	// after another, the record of the count after each (runAwarenessRecordingHeldClients) before
	// the next. Bob's reader, on task B, holds the cursor once task B's room has applied it.
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	if err := bob.AwaitAwareness(t, holdsAwareness(aliceClient, cursorOf("alice", 1))); err != nil {
		t.Fatalf("alice's cursor, set on task A after every batch of the frames, reaching bob on task B: %v", err)
	}
	onB, boundB := int(mostOnB.Load()), perFrame+2
	if onB > boundB {
		t.Errorf("after %d frames of %d invented awareness clients on task A, task B's room tracked up to %d client entries after one relayed apply, want at most %d, its two readers and one frame's live clients: every relayed removal of a client B never held is stored as a tombstone",
			frames, perFrame, onB, boundB)
	}
	t.Logf("task A's room tracks %d client entries; task B's tracked at most %d after any relayed apply (bound %d)", onA, onB, boundB)
}

// runAwarenessRecordingHeldClients runs service's room sync on a listener hub whose waits run on
// hubClock, as runAwarenessOnClock does, and returns the most client entries service's room of room
// has held after any awareness notification its relay handled: read once received has returned, so
// after the purge it runs after each apply (reclaimAwarenessSlots), and before the lane runs the
// next notification.
func runAwarenessRecordingHeldClients(t *testing.T, service *Service, room string, hubClock clock.Clock) *atomic.Int64 {
	t.Helper()
	rs := newRoomSync(service)
	relay := rs.awareness
	var most atomic.Int64
	rs.awareness = func(ctx context.Context, payload string) {
		relay(ctx, payload)
		held, err := service.heldAwarenessClients(room)
		if err != nil {
			t.Errorf("read the awareness the room holds after a relayed notification: %v", err)
			return
		}
		// The awareness lane is the one writer, and the test's goroutine the reader.
		if int64(held) > most.Load() {
			most.Store(int64(held))
		}
	}
	runRoomSyncOnClock(t, rs, hubClock)
	return &most
}

// relaySentAll reports whether service's relay has sent every batch it took of room's changes:
// none is pending (awarenessRelay.pending) and no flush of the room is still sending one
// (awarenessRelay.flushing), which a flush leaves only once its last send has returned (flush,
// nextBatch).
func relaySentAll(service *Service, room string) bool {
	relay := service.awarenessRelay
	relay.mu.Lock()
	defer relay.mu.Unlock()
	_, sending := relay.flushing[room]
	return len(relay.pending[room]) == 0 && !sending
}
