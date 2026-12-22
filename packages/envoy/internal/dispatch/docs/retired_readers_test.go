package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The store census's owed tests (graphcensus' typedNodeOwed, typedRowOwed and storeOnlyRead), the
// readers of a document's debt marks on document_block_versions (a null version, store_owed_at
// and store_owed_rule) that excuse a document's owed work, leave a retired document out
// (artifact_retirements, RetireDocument): it takes no new version (retiredWriteRefusal), the graph
// backfill, rebuild-refs and its settlement write none of its rows, and the block index's owed
// pass is to leave it too, so what its marks say it owes is no work a pass is to do. The test
// below sets a live document with the same marks and the same shapes beside the retired one, so
// what the live twin reads says the reader ran over the shape, and what the retired document reads
// is the retirement's.

// The store census (`census --store`) excuses no difference of a retired document by its debt
// marks: each of its owed tests excuses a difference of a document whose block index is owed,
// whose rows the index will write or delete, and leaves a retired document out, whose index the
// block index's owed pass is to leave undone, so its difference stays as it stands.
//
// Two documents of CORE-1 each hold every debt mark - a null version, store_owed_at and
// store_owed_rule - and the same shapes (writeOwedShapes): a decision node with no row, which
// typedNodeOwed excuses; a row naming a decision the store holds gone, which typedRowOwed
// excuses; and a moved_to whose chain ends at a block address of the document no row holds, which
// storeOnlyRead's owing arm counts left out rather than unresolved. One of them is then retired
// with RetireDocument. The census excuses each shape of the live twin, and reports each of the
// retired document's: its node and its row as differences of the block kind, and its moved_to
// unresolved. With the retirement test taken out of any one owed test, that test excuses the
// retired document's shape too.
func TestTheCensusExcusesNoDifferenceOfARetiredDocumentThatHoldsDebtMarks(t *testing.T) {
	t.Parallel()
	database, _ := blockIndexService(t)
	retired := markableDocument(t, database, "census-retired")
	live := markableDocument(t, database, "census-live")
	for _, document := range []string{retired, live} {
		writeOwedShapes(t, database, document)
		setDebtMarks(t, database, document, true)
	}
	retireCommitted(t, database, retired)
	retiredAt, liveAt := refKeyOf(t, database, retired), refKeyOf(t, database, live)

	report := takeStoreCensus(t, database)

	blocks := censusOfBlocks(t, report)
	for _, owed := range []struct {
		test, cause, at string
		differences     []graphcensus.Difference
	}{
		{"typedNodeOwed", "a live node no row projects", "block %s#decided", blocks.ReportedNodes},
		{"typedRowOwed", "the row names a node the store holds gone", "block %s#removed", blocks.ReportedRows},
	} {
		if at := fmt.Sprintf(owed.at, retiredAt); !slices.Contains(owed.differences, graphcensus.Difference{Cause: owed.cause, At: at}) {
			t.Errorf("the census reads the block kind's differences %+v, want %s under %q: a retired document's debt marks excuse nothing (%s)",
				owed.differences, at, owed.cause, owed.test)
		}
		if at := fmt.Sprintf(owed.at, liveAt); slices.Contains(owed.differences, graphcensus.Difference{Cause: owed.cause, At: at}) {
			t.Errorf("the census reads %s under %q, want the live twin's shape excused by its debt marks (%s)", at, owed.cause, owed.test)
		}
	}
	var moved *graphcensus.StoreOnlyReport
	for index := range report.StoreOnly {
		if report.StoreOnly[index].Kind == graphstore.TupleMovedTo {
			moved = &report.StoreOnly[index]
		}
	}
	if moved == nil || moved.Tuples != 2 || moved.Unresolved != 1 || moved.LeftOut != 1 {
		t.Errorf("the census reads the moved_to tuples %+v, want 2 of them, the retired document's unresolved and the live twin's left out (storeOnlyRead)", moved)
	}
}

// setDebtMarks gives document's row of document_block_versions the marks of a debt of this build:
// store_owed_at, of this build's marking rule (store_owed_rule), and, where versionNull, a null
// version beside it, as oweDocumentIndex marks a document owed an index; where not, the row keeps
// its version, as the backfill's stale mark leaves it.
func setDebtMarks(t *testing.T, database *store.Store, document string, versionNull bool) {
	t.Helper()
	marked, err := database.Pool.Exec(context.Background(), `
		update document_block_versions
		set version = case when $2::boolean then null else version end, store_owed_at = now(), store_owed_rule = $3
		where artifact_id = $1
	`, document, versionNull, refs.BlockIndexMarkingRule)
	if err != nil || marked.RowsAffected() != 1 {
		t.Fatalf("mark %s owed: %d rows (%v), want its one row", document, marked.RowsAffected(), err)
	}
}

// writeOwedShapes writes, in document, each shape a census owed test excuses in a document that
// owes its block index, at the document's address: the decision node #decided, live, with no row
// (typedNodeOwed); the row of block removed, naming the decision node #removed, which the store
// holds gone (typedRowOwed); and a moved_to from #moved to #later, a block no row holds, whose far
// end storeOnlyRead follows.
func writeOwedShapes(t *testing.T, database *store.Store, document string) {
	t.Helper()
	ctx := context.Background()
	address := refKeyOf(t, database, document)
	now := time.Now().UTC()
	alice := model.Actor{Kind: "user", ID: "alice"}
	decision := func(block, state string) graphstore.Node {
		return graphstore.Node{
			Kind: refs.BlockNodeKind, ID: address + "#" + block, Supertag: refs.DecisionSupertag,
			Visibility: graphstore.VisibilityProject, State: state, Project: "CORE",
			MadeAt: now, MadeBy: alice, SourceEvent: graphstore.NoEvent,
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx,
			[]graphstore.Node{decision("decided", graphstore.StateLive), decision("removed", graphstore.StateGone)},
			[]graphstore.Tuple{{
				FromKind: refs.BlockNodeKind, FromID: address + "#moved", Kind: graphstore.TupleMovedTo,
				ToKind: refs.BlockNodeKind, ToID: address + "#later",
				At: now, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
			}})
	}); err != nil {
		t.Fatalf("write the store's shapes of %s: %v", address, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt,
		                             changed_version, changed_at)
		values ($1::uuid, 'removed', $2, 'block', $2, 'decision', '', 'Keep one.', 1, now())
	`, document, address+"#removed"); err != nil {
		t.Fatalf("write the row of the removed decision of %s: %v", address, err)
	}
}
