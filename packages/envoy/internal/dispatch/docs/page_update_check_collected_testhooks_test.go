//go:build testhooks

package docs

import (
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"
)

// A page update that carries a block its Yjs client added and then deleted, as a reconnect's
// SyncStep2 does to a room that lacks that block, inserts nothing: the page update check refuses
// only what an update inserts, and such an update applies with no refusal and no close. A browser
// page's Y.Doc collects what other clients deleted at once, and what its own edits deleted once
// the server answers them (proof-editor's transport.ts, gcFilter), so it carries such a block as
// deleted content.
func TestAPageUpdateCarryingACollectedDeletedBlockApplies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, seed, parent string
		gc, step2, value   bool
	}{
		{name: "collected paragraph at the top level in an Update", gc: true},
		{name: "collected paragraph at the top level in a SyncStep2", gc: true, step2: true},
		{name: "collected paragraph in a requirement in an Update", parent: "requirement", gc: true},
		{name: "collected paragraph in an ask in a SyncStep2", seed: ":::ask{#ask}\nQuestion?\n:::\n", parent: "ask", gc: true, step2: true},
		// The same paragraph, not collected, arrives as a deleted element, which the check skips.
		{name: "uncollected paragraph at the top level in an Update"},
		{name: "uncollected paragraph in a requirement in a SyncStep2", parent: "requirement", step2: true},
		// An ask's urgency set twice: the replaced value is deleted, and collected where gc is on.
		{name: "collected replaced attribute value of an ask in a SyncStep2", seed: ":::ask{#ask}\nQuestion?\n:::\n", parent: "ask", gc: true, step2: true, value: true},
		{name: "uncollected replaced attribute value of an ask in a SyncStep2", seed: ":::ask{#ask}\nQuestion?\n:::\n", parent: "ask", step2: true, value: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, row.seed)
			state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
			var update []byte
			if row.value {
				update = collectedAttributeUpdate(t, state, row.gc)
			} else {
				update = collectedDeletedBlockUpdate(t, state, row.parent, row.gc)
			}
			collected := false
			for _, content := range insertedUnder(t, state, update, row.parent) {
				if _, ok := content.(*crdt.ContentDeleted); ok {
					collected = true
				}
			}
			if collected != row.gc {
				t.Fatalf("the update carries deleted content under %q as collected content: %t, want %t", row.parent, collected, row.gc)
			}
			if row.step2 {
				page.sendSync(encodeSyncStep2Update(update))
			} else {
				page.sendSync(ygsync.EncodeUpdate(update))
			}
			page.readTheAnswers("the room's answer to the page's update")
			if last := len(page.statuses) - 1; page.ended != nil || page.statuses[last] != 1 {
				t.Fatalf("the room refused an update that inserts nothing: statuses %v, close %v, stateless %q, log %s",
					page.statuses, page.ended, page.stateless, logs.Lines("dispatch: refuse"))
			}
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatalf("refusal logged: %s", lines)
			}
			waitForLandedAppends(t, s, room)
			if !pageHolds(t, s.srv.GetDoc(room), update) {
				t.Fatal("the room does not hold the update")
			}
		})
	}
}
