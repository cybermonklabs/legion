package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// An edit writes the index of its version itself, except that of a large document whose pass is still to come: the
// edit would hold the owner's lock while it writes every block.
func TestAnEditLeavesTheOwedIndexOfALargeDocumentToThePass(t *testing.T) {
	t.Parallel()
	const markdown = "One.\n\nTwo.\n\nThree.\n\nFour.\n\nFive.\n\nSix.\n"
	summarized := func(ctx context.Context, service *Service, _ pgx.Tx, document string) (versionWriteResult, error) {
		stored, err := service.NamedVersion(ctx, document, "Reword the second paragraph", lockHoldsAgent)
		return versionWriteResult{version: stored.Version, changes: stored.Changes, blocks: stored.Blocks}, err
	}
	settled := func(ctx context.Context, service *Service, _ pgx.Tx, document string) (versionWriteResult, error) {
		stored, err := service.SettleVersion(ctx, document, lockHoldsAgent)
		return versionWriteResult{version: stored.Version, changes: stored.Changes, blocks: stored.Blocks}, err
	}
	for _, edit := range []struct {
		name   string
		stores storeVersion
	}{{"an edit", storedByAgent}, {"an edit with a summary", summarized}, {"the delete of a comment", settled}} {
		for _, test := range []struct {
			name    string
			bound   int
			indexed bool
			// uploaded says that an upload adds one block to the indexed document, and leaves its index.
			uploaded bool
			leaves   bool
		}{
			// An edit may write a quarter of the bound, rounded up: here the two blocks that this one writes.
			{name: "of a large document whose index is owed", bound: 5, indexed: true, uploaded: true, leaves: true},
			{name: "of a large document whose index is complete", bound: 5, indexed: true},
			// This one writes all six.
			{name: "of a small document whose index is owed", bound: 24},
		} {
			t.Run(edit.name+" "+test.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				database := storetest.Open(t)
				service := blockIndexServiceOn(t, database)
				service.blockIndexBound = 2
				document := writeDocumentThroughTheRequestPath(t, service, database, "large", markdown)
				pass := func() {
					t.Helper()
					if _, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, nil); err != nil {
						t.Fatalf("run the block index: %v", err)
					}
				}
				version := 2
				if test.indexed {
					pass()
				}
				if test.uploaded {
					uploadDocumentVersion(t, database, service, document, markdown+"\nSeven.\n")
					version++
				}
				service.blockIndexBound = test.bound
				requireIndexedAt := func(what string, want bool, version, blocks int) {
					t.Helper()
					var indexed bool
					if err := database.Pool.QueryRow(ctx, `
						select exists (select 1 from document_indexed_versions where artifact_id = $1::uuid and version = $2)`,
						document, version).Scan(&indexed); err != nil {
						t.Fatalf("read whether version %d is indexed: %v", version, err)
					}
					owed, err := service.owesBlockIndex(ctx, database.Pool, document)
					if err != nil {
						t.Fatal(err)
					}
					if rows := countRows(t, database, "document_blocks", document); indexed != want || owed == want || rows != blocks {
						t.Fatalf("%s: version %d is indexed: %t, the document owes its index: %t, and %d blocks stand; want %t, %t and %d",
							what, version, indexed, owed, rows, want, !want, blocks)
					}
				}

				if _, err := commitAgentEdit(service, document, model.EditOp{Op: "replace", Find: "Two.", With: "Another text."}, edit.stores); err != nil {
					t.Fatal(err)
				}
				if !test.leaves {
					requireIndexedAt("after the edit", true, version, 6)
					return
				}
				requireIndexedAt("after the edit", false, version, 6)
				pass()
				requireIndexedAt("after the pass", true, version, 7)
			})
		}
	}
}
