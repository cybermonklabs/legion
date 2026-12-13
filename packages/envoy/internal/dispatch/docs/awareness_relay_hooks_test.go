//go:build testhooks

package docs

import (
	"context"
	"encoding/base64"
	"testing"
	"time"
)

// One frame inventing far more awareness clients than any room has readers costs the room, and
// the other processes, the bound and no more: the room takes the bound's clients of the frame
// and refuses the rest (maxAwarenessClientsPerRoom), and the relay sends those in the few
// notifications they fill, not one per client. What keeps such a frame from reaching a room at
// all is the bound each socket is held to before ygo applies it (awareness_limit.go); this one
// is applied to the room's awareness directly, as ygo's own expiry and removal paths do.
func TestAnAwarenessFrameOverTheClientBoundRelaysNoMoreThanTheBound(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	handledB := runAwareness(t, pair.taskB)
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	aw, resident := pair.taskA.srv.GetAwareness(pair.artifactID)
	if !resident {
		t.Fatal("task A's room is not resident, so it has no awareness to flood")
	}

	const flood = 8 * maxAwarenessClientsPerRoom
	if err := aw.ApplyUpdate(awarenessStates(1, flood, 1, floodState), "a peer of task A"); err != nil {
		t.Fatalf("apply a frame of %d awareness clients: %v", flood, err)
	}
	waitFor(t, roomWait(t), "task A's relay to be sending the bound's clients of the frame", func() bool {
		return relayedClients(pair.taskA, pair.artifactID) == maxAwarenessClientsPerRoom
	})
	tracked, err := pair.taskA.heldAwarenessClients(pair.artifactID)
	if err != nil {
		t.Fatalf("read the awareness task A's room holds: %v", err)
	}
	if tracked != maxAwarenessClientsPerRoom {
		t.Fatalf("task A's room tracks %d of the frame's %d clients, want the bound's %d", tracked, flood, maxAwarenessClientsPerRoom)
	}

	deadline := time.After(roomWait(t))
	sends, relayed := 0, 0
	for relayed < maxAwarenessClientsPerRoom {
		select {
		case message := <-handledB:
			if message.Room != pair.artifactID || message.Query {
				continue
			}
			sends++
			update, err := base64.StdEncoding.DecodeString(message.Data)
			if err != nil {
				t.Fatalf("decode a relayed awareness update: %v", err)
			}
			entries, err := decodeAwarenessEntries(update)
			if err != nil {
				t.Fatalf("read a relayed awareness update: %v", err)
			}
			relayed += len(entries)
		case <-deadline:
			t.Fatalf("task B heard %d awareness clients in %d notifications within %v, want the bound's %d",
				relayed, sends, roomWait(t), maxAwarenessClientsPerRoom)
		}
	}
	if relayed > maxAwarenessClientsPerRoom || sends > maxAwarenessClientsPerRoom {
		t.Fatalf("a frame of %d clients relayed %d of them in %d notifications, past the %d-client bound",
			flood, relayed, sends, maxAwarenessClientsPerRoom)
	}
	t.Logf("a frame of %d awareness clients relayed %d of them in %d notifications", flood, relayed, sends)
}
