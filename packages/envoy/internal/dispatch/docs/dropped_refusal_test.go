package docs

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// laterKeystrokeText is what alice types over the refused keystroke's text, once the refusal has
// been lifted.
const laterKeystrokeText = "typed once the refusal was lifted"

// storedRowsOf is how many of artifactID's stored updates insert items of client. The items are
// read off each update without integrating it (crdt.ContentIDsFromUpdateV1), so an update whose
// items build on items the store never took counts as well: a state vector read from an update
// counts a client only from its clock zero (crdt.EncodeStateVectorFromUpdate), which such an
// update's items do not start at.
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

// requireNothingOfAliceStored fails unless no stored update of the document holds anything alice
// typed, and then that, once the refused instance's close has run, alice's socket is ended and a
// browser that opens the document next loads the text the store holds, which holds neither of
// her keystrokes.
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
	connectWithScope(t, parked.serverURL, artifactID, "bob", "read-write", stored)
}
