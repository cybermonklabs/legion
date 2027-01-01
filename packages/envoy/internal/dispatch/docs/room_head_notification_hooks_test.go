//go:build testhooks

package docs

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/reearth/ygo/persistence"
)

func TestAHeadSignalIsJudgedByItsGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	t.Run("this process's own append raises the kept head and not the cursor", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# Own append")
		service, _ := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Base line.\n")
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)
		setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
		notes := runCatchUps(t, service)
		awaitCatchUpLane(t, service)
		drain(notes.reads)

		live := service.srv.GetDoc(artifactID)
		if live == nil {
			t.Fatal("the service holds no room of the document")
		}
		cursor := service.cursorOf(live)
		if cursor == nil {
			t.Fatal("the room lists no cursor")
		}
		through := cursor.heldThrough()

		writer := newProofHistory(t, 971, storedUpdatesInOrder(t, database, artifactID)...)
		if _, err := service.persistence.AppendUpdate(ctx, artifactID, writer.write("Base line.\n\nThis process wrote.\n")); err != nil {
			t.Fatalf("append as this process: %v", err)
		}
		generation, head := docRoomStateRow(t, database, artifactID)
		if head <= through {
			t.Fatalf("this process's append left the row at (%d, %d), want a head past the room's cursor %d", generation, head, through)
		}
		requireKeptRoomHead(t, service, artifactID, generation, head, "after this process's own append")
		signalWireOf(database).Fence(t, service.roomBus)
		awaitCatchUpLane(t, service)
		if now := cursor.heldThrough(); now != through {
			t.Fatalf("this process's own append moved the room's cursor from %d to %d", through, now)
		}
		if reads := countNotes(notes.reads, artifactID); reads != 0 {
			t.Fatalf("this process's own append asked for %d catch-ups, want none", reads)
		}
	})

	t.Run("a late signal of an older generation changes nothing", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# Late signal")
		service, _ := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Base line.\n")
		waitForLandedAppends(t, service, artifactID)

		persist := NewPgVersioned(database)
		writer := newProofHistory(t, 972, storedUpdatesInOrder(t, database, artifactID)...)
		appendUpdates(t, persist, artifactID, writer.write("Base line.\n\nBefore the prune.\n"))
		staleGeneration, head := docRoomStateRow(t, database, artifactID)

		if err := persist.PruneAfter(ctx, artifactID, persistence.Version(head-1), nil); err != nil {
			t.Fatalf("prune the document's history: %v", err)
		}
		generation, prunedHead := docRoomStateRow(t, database, artifactID)
		if generation <= staleGeneration || prunedHead >= head {
			t.Fatalf("the prune left the row at (%d, %d), want a raised generation at a head below %d", generation, prunedHead, head)
		}
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load the document's room on the pruned history: %v", err)
		}
		setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
		notes := runCatchUps(t, service)
		awaitCatchUpLane(t, service)
		drain(notes.reads)
		drain(notes.decided)
		live := service.srv.GetDoc(artifactID)
		if live == nil {
			t.Fatal("the service holds no room of the pruned document")
		}
		cursor := service.cursorOf(live)
		if cursor == nil {
			t.Fatal("the room lists no cursor")
		}
		through := cursor.heldThrough()

		signalFromAnotherProcess(t, database, headSignal(artifactID, staleGeneration, head))
		waitNote(t, notes.decided, artifactID, "the late signal to be decided")
		awaitCatchUpLane(t, service)

		if reads := countNotes(notes.reads, artifactID); reads != 0 {
			t.Fatalf("the late signal asked for %d catch-ups, want none", reads)
		}
		if service.srv.GetDoc(artifactID) != live {
			t.Fatal("the late signal closed the room")
		}
		if now := cursor.heldThrough(); now != through {
			t.Fatalf("the late signal moved the room's cursor from %d to %d", through, now)
		}
		requireKeptRoomHead(t, service, artifactID, generation, prunedHead, "after the late signal")
	})
}
