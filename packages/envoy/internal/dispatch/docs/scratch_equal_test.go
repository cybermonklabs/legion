package docs

import (
	"fmt"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestScratchEqualParagraphsAfterTheSettlement(t *testing.T) {
	t.Parallel()
	for _, after := range []string{"the removal stays", "the paragraph is restored", "the paragraph is typed again"} {
		t.Run(after, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database, service := blockIndexService(t)
			holdRoomsResident(t, service)
			document := writeIndexedDocument(t, database, service, "equal", "The same paragraph.\n\nThe same paragraph.\n\nThe last paragraph.\n")
			settle(t, database, document)
			live := func() (ids []string) {
				t.Helper()
				_, blocks, err := service.TextWithBlocks(ctx, document)
				if err != nil {
					t.Fatal(err)
				}
				for _, block := range blocks {
					ids = append(ids, block.ID)
				}
				return ids
			}
			covered := func() (ids []string) {
				t.Helper()
				windows := windowsOf(t, database, refs.DocumentWindowKind, document)
				if len(windows) != 1 {
					t.Fatalf("the document has the windows %v, want one", windows)
				}
				for id, covers := range windows {
					ids = append([]string{id[len(document)+1:]}, covers...)
				}
				return ids
			}
			was := live()
			t.Logf("live IDs at first %v", was)

			// The index still holds an earlier version, whose last paragraph had another text.
			for _, sql := range []string{
				`update document_blocks set text_sha256 = encode(sha256('Another text.'), 'hex') where artifact_id = $1 and position = (select max(position) from document_blocks where artifact_id = $1)`,
				`update document_block_versions set version = null, windows_owed_at = now() where artifact_id = $1`,
			} {
				if _, err := database.Pool.Exec(ctx, sql, document); err != nil {
					t.Fatal(err)
				}
			}
			conn := uint64(0)
			edit := func(change func(tree *pmdoc.Node)) {
				t.Helper()
				conn++
				peer := newRoomPeer(t, service, document, conn, reuseAlice, nil)
				tree, err := treeOf(peer.doc)
				if err != nil {
					t.Fatal(err)
				}
				change(tree)
				var updateErr error
				peer.send(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, peer.fragment, tree) })
				if updateErr != nil {
					t.Fatal(updateErr)
				}
				waitForLandedAppends(t, service, document)
			}
			edit(func(tree *pmdoc.Node) { tree.Children = tree.Children[1:] })
			if windowed, err := service.windowDocument(ctx, document); err != nil || !windowed {
				t.Fatalf("the pass beside the unsettled removal answered %t, %v", windowed, err)
			}
			beside := covered()
			t.Logf("beside the unsettled removal: live %v, window and covers %v, swapped %t", live(), beside, slices.Equal(beside[1:], []string{was[1], was[0], was[2]}))
			if !slices.Equal(beside[1:], []string{was[1], was[0], was[2]}) {
				t.Fatalf("the set-up made no swap: the live IDs were %v, and the window covers %v", was, beside)
			}

			if after != "the removal stays" {
				edit(func(tree *pmdoc.Node) {
					typed, err := pmdoc.Parse("The same paragraph.\n")
					if err != nil {
						t.Fatal(err)
					}
					if after == "the paragraph is restored" {
						typed.Children[0].SetID(was[0])
					}
					tree.Children = append(typed.Children, tree.Children...)
				})
			}
			settleCurrentGeneration(t, service, document)
			var versions int
			var indexed *int
			if err := database.Pool.QueryRow(ctx, `select (select max(number) from artifact_versions where artifact_id = $1), version from document_block_versions where artifact_id = $1`, document).Scan(&versions, &indexed); err != nil {
				t.Fatal(err)
			}
			t.Logf("after the settlement: latest version %d, index at %v, live %v, window and covers %v", versions, fmt.Sprint(indexed != nil), live(), covered())
			for range 3 {
				if _, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{}); err != nil {
					t.Fatal(err)
				}
			}
			now, got := live(), covered()
			t.Logf("after the ticks: live %v, window and covers %v", now, got)
			if want := append([]string{now[0]}, now...); !slices.Equal(got, want) {
				t.Errorf("after the settlement and the ticks the window and its covers are %v, want %v", got, want)
			}
		})
	}
}
