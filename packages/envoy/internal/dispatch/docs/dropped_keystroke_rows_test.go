package docs

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const laterKeystrokeText = "typed once the refusal was lifted"

func storedRowsOf(t *testing.T, database *store.Store, artifactID string, client crdt.ClientID) int {
	t.Helper()
	holding := 0
	for _, row := range storedRows(t, database, artifactID) {
		ids, err := crdt.ContentIDsFromUpdateV1(row.update)
		if err != nil {
			t.Fatalf("read the items of stored update %d: %v", row.version, err)
		}
		if len(ids.Inserts.Ranges(client)) > 0 {
			holding++
		}
	}
	return holding
}

func requireNothingOfAliceStored(t *testing.T, parked parkedRefusal) {
	t.Helper()
	artifactID := parked.artifactID
	if stored := storedRowsOf(t, parked.database, artifactID, parked.alice.Doc.ClientID()); stored != 0 {
		t.Fatalf("%d stored updates of %s hold what alice typed into the room whose first keystroke the gate refused (%s): the store holds an update of that room whose predecessor it never took",
			stored, artifactID, parked.refusal.name)
	}
	parked.let()
	parked.waitForClose(t)
	requireEnds(t, parked.alice, "the close of the refused append left alice's browser on the room that took the edits the store refused")
	stored := storedMarkdown(t, parked.database, artifactID)
	if strings.Contains(stored, refusedKeystrokeText) || strings.Contains(stored, laterKeystrokeText) {
		t.Fatalf("the store renders %q, which holds a keystroke of alice's", stored)
	}
	connectCurrentPage(t, parked.database, parked.serverURL, artifactID, "bob", "read-write", stored)
}
