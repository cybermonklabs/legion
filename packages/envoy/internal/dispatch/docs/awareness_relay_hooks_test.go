//go:build testhooks

package docs

import (
	"context"
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAnAwarenessFrameOverTheClientBoundRelaysNoMoreThanTheBound(t *testing.T) {
	t.Parallel()
	pair := newProcessPairOnClock(t, nil, clocktest.New(time.Now()))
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

	relayed := make(map[uint64]struct{}, maxAwarenessClientsPerRoom)
	sends := 0
	for len(relayed) < maxAwarenessClientsPerRoom {
		message := testwait.Receive(t, fmt.Sprintf("task B to hear the bound's %d awareness clients of the frame, having heard %d in %d notifications",
			maxAwarenessClientsPerRoom, len(relayed), sends), handledB)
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
		for _, entry := range entries {
			if entry.removed {
				continue
			}
			if _, twice := relayed[entry.client]; twice {
				t.Fatalf("task B heard awareness client %d of the frame twice, in %d notifications", entry.client, sends)
			}
			relayed[entry.client] = struct{}{}
		}
	}
	if len(relayed) > maxAwarenessClientsPerRoom || sends > maxAwarenessClientsPerRoom {
		t.Fatalf("a frame of %d clients relayed %d of them in %d notifications, past the %d-client bound",
			flood, len(relayed), sends, maxAwarenessClientsPerRoom)
	}
	t.Logf("a frame of %d awareness clients relayed %d of them in %d notifications", flood, len(relayed), sends)
}
