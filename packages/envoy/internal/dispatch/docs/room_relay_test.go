package docs

import (
	"testing"
)

func TestADroppedRelayOfADocumentWithNoRoomHereQueuesNothing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	lane := newRoomSyncLane(roomSyncHandler{})
	service.catchUps.attach(lane)
	service.RelayDropped(artifactID)
	if lane.pop() != nil {
		t.Fatal("a dropped relay queued a catch-up of a document that has no room here")
	}
}
