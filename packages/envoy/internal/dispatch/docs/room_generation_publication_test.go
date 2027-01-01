//go:build testhooks

package docs

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAReplacementGenerationDoesNotReportStoredTextLost(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	waitForLandedAppends(t, service, artifactID)
	server := newTestServer(t, service)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", lostEditDocument)
	setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
	runCatchUps(t, service)
	awaitCatchUpLane(t, service)
	resume := holdCatchUpLane(t, service)
	generation, head := docRoomStateRow(t, service.store, artifactID)
	resident := service.srv.GetDoc(artifactID)
	if resident == nil {
		t.Fatal("the original history has no resident room")
	}
	replaceHistoryAtSameHead(t, service.store, artifactID, generation+1, head, lostEditDocument)
	if got := storedMarkdown(t, service.store, artifactID); got != lostEditDocument {
		t.Fatalf("independent replacement renders %q, want %q", got, lostEditDocument)
	}
	if gotGeneration, gotHead := docRoomStateRow(t, service.store, artifactID); gotGeneration != generation+1 || gotHead != head {
		t.Fatalf("independent replacement left (%d, %d), want (%d, %d)", gotGeneration, gotHead, generation+1, head)
	}
	if service.srv.GetDoc(artifactID) != resident {
		t.Fatal("the old room ended before the replacement's edit could publish")
	}
	edit := startEditInFlight(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	if _, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent); err != nil {
		t.Fatalf("snapshot the edit on the replacement: %v", err)
	}
	if err := edit.ledger.writes.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("commit the edit: %v", err)
	}
	edit.ledger.publish()
	const want = "Alpha paragraph edited.\n\nBravo paragraph.\n"
	stored := storedMarkdown(t, service.store, artifactID)
	lost, known := edit.ledger.LostOps(artifactID)
	t.Logf("replacement=(%d,%d) stored=%q lost=%v known=%t old-room-still-resident=%t", generation+1, head, stored, lost, known, service.srv.GetDoc(artifactID) == resident)
	if stored != want {
		t.Fatalf("stored text = %q, want %q", stored, want)
	}
	if !known || len(lost) != 0 {
		t.Fatalf("published verdict = %v (known %t) despite stored text %q, want an empty verdict", lost, known, stored)
	}
	if captured, _ := latestVersionOf(t, service.store, artifactID); captured != want {
		t.Fatalf("the replacement edit's captured version = %q, want %q", captured, want)
	}
	resume()
	requireSocketEndedAndReloads(t, service, server.URL, artifactID, alice, "publication from a replacement generation", want, "Alpha paragraph.\n")
}
