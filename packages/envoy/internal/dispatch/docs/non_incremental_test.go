package docs

// A layout no splice continues (the no-splice rule): one whose blocks' parses define two labels
// that fold to one key, and one whose first block opens front matter its own bytes leave open.
// Every commit that changes such a document's blocks renders it whole; a browser commit that
// changes only the margin map changes no block, so the room answers it before it would splice or
// render, as for any other document, and renders nothing.
//
// This file is head only: it reads the room's retained rendering (residentRoom), which only the
// head holds, so the edit-cost Job copies it onto no base tree (its copySkipped list).

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestAMarginCommitOnANonIncrementalLayoutRendersNothing holds a margin-only browser commit on a
// resident room whose layout no splice continues: the room's observer counts it untouched and
// renders nothing, and the rendering the room retains equals a fresh RenderWithLayout of the
// document after it.
func TestAMarginCommitOnANonIncrementalLayoutRendersNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, markdown string }{
		{"two labels that fold to one key", "[^n]: one\n\n[^N]: two\n\nA paragraph stands beside them.\n"},
		{"a first block opening front matter its own bytes leave open", "---\n\nA paragraph after the leading rule.\n\nAnother paragraph.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			holdRoomsResident(t, service)
			sh := watchRenders(t, service, artifactID)
			seedServiceText(t, service, artifactID, row.markdown)
			browser := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
			m := sh.measure()
			marks := browser.doc.GetMap(marksMapName)
			browser.send(func(txn *crdt.Transaction) {
				marks.Set(txn, "c-margin", map[string]any{"kind": "comment", "by": "user:bob", "text": "a margin note"})
			})
			waitForLandedAppends(t, service, artifactID)
			sh.check(t)
			m.expect(t, renderPaths{noteUntouched: 1})

			tree, err := service.storedTree(context.Background(), artifactID, pmdoc.CurrentSchemaContext())
			if err != nil {
				t.Fatalf("read the document after the margin commit: %v", err)
			}
			want, _, wantLayout, err := pmdoc.RenderWithLayout(tree)
			if err != nil {
				t.Fatalf("the fresh render of the document: %v", err)
			}
			live, room, err := service.residentRendering(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if live == nil || room == nil {
				t.Fatal("no room of the document is resident")
			}
			var rendering *layoutRendering
			live.View(func(*crdt.ApplyView) { rendering = room.rendering })
			if rendering == nil {
				t.Fatal("the room retains no rendering")
			}
			if rendering.markdown != want {
				t.Errorf("the room retains %q; the fresh render writes %q", rendering.markdown, want)
			}
			if !reflect.DeepEqual(rendering.layout, wantLayout) {
				t.Errorf("the room retains the layout %+v; the fresh render records %+v", rendering.layout, wantLayout)
			}
		})
	}
}
