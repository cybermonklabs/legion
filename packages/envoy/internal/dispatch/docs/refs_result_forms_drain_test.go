//go:build testhooks

package docs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const resultFormsResult = "6f1d2c3b-4a5e-4f60-8172-93a4b5c6d7e8"

// resultFormsOwedRows is every row of the result forms queue as "kind id", with its enqueued_at.
func resultFormsOwedRows(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	return owedRowsOf(t, database, "refs_result_forms_owed")
}

// This build indexed a document that cites a result: its refs row and its block's edge. The
// previous release then rewrites the document: it keeps the refs row, deletes the block's result
// edge and settles every forms queue it knows. It also settles a comment it indexed without the
// result edge. Only the result queue keeps the document and the comment owed. One pass of the
// loop, with the drains it runs but the one-source queue's, whose seed's walk asks for the short
// step while it runs (drainsWithoutTheWalk), restores the comment's edge and the document's block
// edge, keeps the document's edge, and leaves every queue empty.
func TestTheFormsDutyRestoresWhatTheReleaseBeforeIndexedAwayFromTheResultFormsQueue(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	address := "dispatch://result/" + resultFormsResult
	comment := createRawComment(t, database, "The result: "+address+".")
	notes := createIndexedNotes(t, database, service, "The result: "+address+".\n")
	holder := holderOf(t, service, notes, address)
	// This build's index of the document: its result edge, its block's result edge, and the settle
	// of every forms queue it is in, the relayed queues in a statement after the first delete.
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into refs (from_kind, from_id, to_kind, to_id, created_at) values ('artifact', $1, 'result', $2, $3)`, []any{notes, resultFormsResult, refsGrammarWritten}},
		{`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		  values ($1::uuid, $2, 'CORE-1/notes#' || $2, 'result', $3, 1)`, []any{notes, holder, resultFormsResult}},
		{`delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid`, []any{notes}},
		{`with decisions as (delete from refs_decisions_forms_owed where kind = 'artifact' and id = $1::uuid),
		       stored as (delete from refs_store_forms_owed where kind = 'artifact' and id = $1::uuid)
		  delete from refs_result_forms_owed where kind = 'artifact' and id = $1::uuid`, []any{notes}},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("index the document as this build does (%s): %v", statement.sql, err)
		}
	}
	for _, queue := range []string{"refs_forms_owed", "refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed"} {
		if _, owed := owedRowsOf(t, database, queue)["artifact "+notes]; owed {
			t.Fatalf("%s owes the document after this build indexed it, want it settled", queue)
		}
	}
	// The previous release's index of the document keeps its refs row and deletes its block's
	// result edge, which owes refs_forms_owed the document again.
	if _, err := database.Pool.Exec(ctx, `delete from block_refs where artifact_id = $1::uuid`, notes); err != nil {
		t.Fatalf("delete the document's block edges as the previous release does: %v", err)
	}
	if forms := formsOwedRows(t, database); len(forms) != 2 || forms["comment "+comment].IsZero() || forms["artifact "+notes].IsZero() {
		t.Fatalf("the forms queue holds %v after the previous release's delete, want the comment and the document", forms)
	}
	for _, statement := range []string{
		`delete from refs_forms_owed`,
		`delete from refs_decisions_forms_owed`,
		`delete from refs_store_forms_owed`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("settle the forms queues as the previous release does (%s): %v", statement, err)
		}
	}
	for _, queue := range []string{"refs_forms_owed", "refs_decisions_forms_owed", "refs_store_forms_owed", "refs_decisions_forms_seed_owed"} {
		if owed := owedRowsOf(t, database, queue); len(owed) != 0 {
			t.Fatalf("%s holds %v after the previous release's settle, want it empty", queue, owed)
		}
	}
	owed := resultFormsOwedRows(t, database)
	if len(owed) != 2 || owed["comment "+comment].IsZero() || owed["artifact "+notes].IsZero() {
		t.Fatalf("the result forms queue holds %v after the previous release's settle, want the comment and the document", owed)
	}
	if pairs := blockPairsOf(t, database, notes); len(pairs) != 0 {
		t.Fatalf("the document keeps the block edges %#v after the previous release's index, want none", pairs)
	}
	if edges := refsFrom(t, database, "comment", comment); len(edges) != 0 {
		t.Fatalf("the comment holds %#v before the tick, want its result edge missing", edges)
	}
	assertRef(t, database, "artifact", notes, "result", resultFormsResult, refsGrammarWritten)

	wait := service.refsDrainsPass(ctx, drainsWithoutTheWalk())

	if wait != BlockIndexReconcileInterval {
		t.Fatalf("the tick asks to wait %v, want the interval %v: no queue was full", wait, BlockIndexReconcileInterval)
	}
	assertRef(t, database, "comment", comment, "result", resultFormsResult, refsGrammarWritten)
	assertRef(t, database, "artifact", notes, "result", resultFormsResult, refsGrammarWritten)
	if !slices.ContainsFunc(blockPairsOf(t, database, notes), func(pair blockPair) bool {
		return pair.BlockID == holder && pair.ToKind == "result" && pair.ToID == resultFormsResult
	}) {
		t.Fatalf("the document's blocks hold %#v, want block %s citing the result", blockPairsOf(t, database, notes), holder)
	}
	for queue, owed := range map[string]map[string]time.Time{
		"refs_forms_owed":                formsOwedRows(t, database),
		"refs_decisions_forms_owed":      decisionsFormsOwedRows(t, database),
		"refs_store_forms_owed":          storeFormsOwedRows(t, database),
		"refs_result_forms_owed":         resultFormsOwedRows(t, database),
		"refs_decisions_forms_seed_owed": decisionsFormsSeedOwedRows(t, database),
	} {
		if len(owed) != 0 {
			t.Fatalf("%s holds %v after the tick, want it empty", queue, owed)
		}
	}
}
