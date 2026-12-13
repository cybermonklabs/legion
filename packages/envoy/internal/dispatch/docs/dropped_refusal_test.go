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

// A room whose browser update the gate refused, for the delete or for the closed issue, holds an
// edit its stored history does not: the update leaves the room's queue unstored (StoreUpdateStored
// drops it), and the room is closed for it. Until that close has run, the room goes on taking its
// browsers' keystrokes, and each of them can build on the refused one - here alice types over the
// very text her refused keystroke typed. Once the refusal is lifted (the restore, the reopen) the
// gate admits such a keystroke again, so the room's persistence stored it, and the stored history
// held an update whose predecessor it never took: a document every load of which parks the
// keystroke, while the browsers of the room that took both saw them. Here the refused keystroke's
// close is parked (beforeRefusedAppendClose), the refusal is lifted, alice types again and the
// room's persistence is waited out: nothing she typed may be stored, and once the close runs, a
// fresh load reads what the store holds.
func TestARoomThatDroppedARefusedUpdateStoresNoLaterOne(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			parked := parkRefusal(t, refusal, TestHooks{})
			parked.lift(t)

			typeOver(t, parked.alice, refusedKeystrokeText, laterKeystrokeText)
			// The room answers alice's messages in order, so its answer to the request that follows
			// the keystroke says it has taken it and recorded its class.
			requireRoomAnswers(t, parked.alice, "alice's room after her keystroke once the refusal was lifted")
			if markdown := residentRoomMarkdown(t, parked.service, parked.artifactID); !strings.Contains(markdown, laterKeystrokeText) {
				t.Fatalf("the room reads %q, without alice's keystroke once the refusal was lifted, so nothing here is tested", markdown)
			}
			waitForLandedAppends(t, parked.service, parked.artifactID)
			requireNothingOfAliceStored(t, parked)
		})
	}
}
