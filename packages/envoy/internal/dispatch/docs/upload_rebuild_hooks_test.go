//go:build testhooks

package docs

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/google/uuid"
)

func silentMember(t *testing.T, service *Service) func() {
	t.Helper()
	return listenerConnection(t, service, uuid.NewString())
}

func TestAnUploadsRebuildRefusesABrowserHeardWithoutLocalOwnership(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})
	ctx, room := testwait.Context(t), pair.artifactID
	if err := pair.taskA.Evict(ctx, room); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	if err := pair.taskB.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindQuery}}); err != nil {
		t.Fatal(err)
	}
	browser := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, browser, aliceClient, cursorOf("bob", 1))
	testwait.Eventually(t, "task A to hear task B's browser", func() bool {
		return pair.taskA.awarenessRelay.hearsRemote(room)
	})
	for _, owner := range []string{"", uuid.NewString()} {
		if _, err := pair.database.Pool.Exec(ctx, `
			update doc_room_state set owner = nullif($2, '')::uuid, owner_fence = owner_fence + 1
			where artifact_id = $1
		`, room, owner); err != nil {
			t.Fatalf("set the document's owner: %v", err)
		}
		history := historyCountOf(t, pair.taskA, room)

		_, err := attemptRebuild(pair.taskA, room, capRebuildUpload, func() {})

		rebuildRefused(t, pair.taskA, room, "a browser heard without local ownership", err, roomOpenElsewhere, closeThenUpload, history)
	}
}
