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

func writeOwedShapes(t *testing.T, database *store.Store, document string) {
	t.Helper()
	ctx := context.Background()
	address := refKeyOf(t, database, document)
	now := time.Now().UTC()
	alice := model.Actor{Kind: "user", ID: "alice"}
	decision := func(block, state string) graphstore.Node {
		return graphstore.Node{
			Type: graphstore.TypeDecision, ID: address + "#" + block,
			Visibility: graphstore.VisibilityProject, State: state, Project: "CORE",
			MadeAt: now, MadeBy: alice, SourceEvent: graphstore.NoEvent,
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx,
			[]graphstore.Node{decision("decided", graphstore.StateLive), decision("removed", graphstore.StateGone)},
			[]graphstore.Tuple{{
				FromKind: refs.BlockNodeKind, FromID: address + "#moved", Kind: graphstore.LinkMovedTo,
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

func refKeyOf(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var ref string
	if err := database.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1::uuid`, id).Scan(&ref); err != nil {
		t.Fatalf("read the address of artifact %s: %v", id, err)
	}
	return ref
}
