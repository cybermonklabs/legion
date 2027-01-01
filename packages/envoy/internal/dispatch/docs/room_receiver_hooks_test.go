//go:build testhooks

package docs

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAHeadHeardOnTheBusQueuesItsUnopenedOwnersCompaction(t *testing.T) {
	t.Parallel()
	pair := newRereadPair(t)
	room := createDocument(t, pair.database, "# Unopened")
	seedServiceText(t, pair.taskB, room, "Task A owns this and has no room of it.\n")
	waitForLandedAppends(t, pair.taskB, room)
	takeQueryOwner(t, pair.taskA, room)
	if pair.taskA.currentLoad(room) != nil || queueHolds(pair.taskA, room) {
		t.Fatal("the owner loaded the room or queued its compaction before the signal")
	}

	pair.taskA.Signalled(testwait.Context(t), roombus.Signal{Room: room, Change: roombus.ChangeHead, Head: 2})

	if !queueHolds(pair.taskA, room) {
		t.Fatal("the owner did not queue the unopened document's compaction after its head arrived")
	}
}
