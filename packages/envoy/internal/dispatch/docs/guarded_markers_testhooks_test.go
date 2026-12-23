//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A page's collected deleted paragraph parks with its missing parent, then inserts nothing when
// the predecessor lets it land. A stored-history load must make the same decision as the live room.
func TestAGuardedLandingCarryingACollectedDeletedBlockApplies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		load bool
	}{
		// The live room judges the parked page structs only after their predecessor arrives.
		{name: "live room"},
		// LoadDocument restores the parked structs through restoreGuardedScratch before they land.
		{name: "stored history load", load: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, "Earlier.\n")
			f := withCollectedDeletion(t, makeGuardedHistory(t, false))
			// The room has its own seed; the predecessor brings this history's base with it.
			predecessor, err := mergeUpdates([][]byte{f.base, f.predecessor})
			if err != nil {
				t.Fatal(err)
			}
			collected := false
			for _, content := range insertedUnder(t, predecessor, f.update, "requirement") {
				if _, ok := content.(*crdt.ContentDeleted); ok {
					collected = true
				}
			}
			if !collected {
				t.Fatal("the guarded fixture carries no collected deleted paragraph")
			}
			page.sendSync(ygsync.EncodeUpdate(f.update))
			page.readTheAnswers("the room's answer to the guarded page update")
			live := s.srv.GetDoc(room)
			if page.ended != nil || page.statuses[len(page.statuses)-1] != 1 || live.PendingStats().Guarded == 0 {
				t.Fatalf("the update did not park: statuses %v, close %v, pending %+v",
					page.statuses, page.ended, live.PendingStats())
			}
			waitForLandedAppends(t, s, room)
			if guardedMarkerCount(t, s.store, room) == 0 {
				t.Fatal("the parked page structs have no stored markers")
			}
			if row.load {
				loaded, err := s.persistence.pgVersioned().LoadDocument(context.Background(), room)
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, loaded.Doc.Destroy)
				if loaded.Doc.PendingStats().Guarded == 0 {
					t.Fatal("the stored history load did not restore the guarded structs")
				}
				if err := decodeStoredState(loaded.Doc, predecessor); err != nil {
					t.Fatal(err)
				}
				if parksOrGuards(loaded.Doc) || !pageHolds(t, loaded.Doc, f.update) {
					t.Fatalf("the loaded document does not hold the landing: pending %+v", loaded.Doc.PendingStats())
				}
			}
			page.sendSync(ygsync.EncodeUpdate(predecessor))
			page.readTheAnswers("the room's answer to the predecessor")
			if page.ended != nil || page.statuses[len(page.statuses)-1] != 1 || parksOrGuards(live) || !pageHolds(t, live, f.update) {
				t.Fatalf("the room does not hold the landing: statuses %v, close %v, pending %+v, log %s",
					page.statuses, page.ended, live.PendingStats(), logs.Lines("dispatch: refuse"))
			}
			waitForLandedAppends(t, s, room)
			if guardedMarkerCount(t, s.store, room) != 0 {
				t.Fatal("the accepted landing left guarded markers")
			}
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatalf("refusal logged: %s", lines)
			}
		})
	}
}
