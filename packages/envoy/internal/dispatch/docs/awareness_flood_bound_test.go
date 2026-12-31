//go:build testhooks

package docs

import "testing"

func TestRepeatedAwarenessFloodsDoNotGrowARoomsAwarenessWithoutLimit(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	aw, resident := pair.taskA.srv.GetAwareness(pair.artifactID)
	if !resident {
		t.Fatal("task A's room is not resident, so it has no awareness to flood")
	}
	const sentinel = uint64(999_999)
	setAwareness(t, alice, sentinel, cursorOf("alice", 0))
	requireAwareness(t, bob, holdsAwareness(sentinel, cursorOf("alice", 0)), "the cursor admitted before the flood")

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
		setAwareness(t, alice, sentinel, cursorOf("alice", frame+1))
		requireAwareness(t, bob, holdsAwareness(sentinel, cursorOf("alice", frame+1)), "the admitted cursor's renewal after each flood frame")
	}

	bound := 2 * maxAwarenessClientsPerRoom
	waitFor(t, roomWait(t), "task A's relay to have sent what it relays of the frames", func() bool {
		return relayedClients(pair.taskA, pair.artifactID) == 1
	})
	onA, err := pair.taskA.heldAwarenessClients(pair.artifactID)
	if err != nil {
		t.Fatalf("read the awareness task A's room holds: %v", err)
	}
	if onA > bound {
		t.Errorf("after %d frames of %d invented awareness clients, task A's room tracks %d client entries, want at most %d: each frame grows the room by its clients until a purge two expiries later",
			frames, perFrame, onA, bound)
	}
	setAwareness(t, alice, sentinel, cursorOf("alice", frames+1))
	if err := bob.WaitForAwareness(roomWait(t), holdsAwareness(sentinel, cursorOf("alice", frames+1))); err != nil {
		t.Fatalf("bob on task B never saw the admitted client's renewal after the flood: %v", err)
	}
	onB, err := pair.taskB.heldAwarenessClients(pair.artifactID)
	if err != nil {
		t.Fatalf("read the awareness task B's room holds: %v", err)
	}
	if onB > bound {
		t.Errorf("after %d frames of %d invented awareness clients on task A, task B's room tracks %d client entries, want at most %d: every relayed removal of a client B never held is stored as a tombstone",
			frames, perFrame, onB, bound)
	}
	t.Logf("task A's room tracks %d client entries, task B's %d (bound %d)", onA, onB, bound)
	for name, service := range map[string]*Service{"task A": pair.taskA, "task B": pair.taskB} {
		relay := service.awarenessRelay
		relay.mu.Lock()
		room := relay.heard[pair.artifactID]
		records := map[string]int{
			"states": len(room.states), "owners": len(room.owners), "untold": len(room.untold),
			"local": len(relay.local[pair.artifactID]), "pending": len(relay.pending[pair.artifactID]),
			"inbound": len(relay.inbound[pair.artifactID]),
		}
		relay.mu.Unlock()
		total := 0
		for kind, count := range records {
			total += count
			limit := maxAwarenessRecordsPerRoom
			if kind == "owners" {
				limit *= 2
			}
			if count > limit {
				t.Errorf("%s keeps %d %s coordination records, want at most %d", name, count, kind, limit)
			}
		}
		if total > 7*maxAwarenessRecordsPerRoom {
			t.Errorf("%s keeps %d coordination records, past the combined bound %d", name, total, 7*maxAwarenessRecordsPerRoom)
		}
		t.Logf("%s coordination records: %v, total %d", name, records, total)
	}
	if dropped := pair.taskB.awarenessRelay.recordDrops.Load(); dropped == 0 {
		t.Error("task B counted no new awareness IDs refused at its coordination record bound")
	}
}
