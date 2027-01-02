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

func resultFormsOwedRows(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	return owedRowsOf(t, database, "refs_result_forms_owed")
}

func TestTheFormsDutyRestoresWhatTheReleaseBeforeIndexedAwayFromTheResultFormsQueue(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	address := "dispatch://result/" + resultFormsResult
	comment := createRawComment(t, database, "The result: "+address+".")
	notes := createIndexedNotes(t, database, service, "The result: "+address+".\n")
	holder := holderOf(t, service, notes, address)
	if _, err := database.Pool.Exec(ctx, `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		values ('artifact', $1, '', 'mentions', 'result', $2, $3)
	`, notes, resultFormsResult, refsGrammarWritten); err != nil {
		t.Fatalf("leave the document the link of its whole text alone, as the previous release does: %v", err)
	}
	if forms := formsOwedRows(t, database); len(forms) != 2 || forms["comment "+comment].IsZero() || forms["artifact "+notes].IsZero() {
		t.Fatalf("the forms queue holds %v before the previous release settles it, want the comment and the document", forms)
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

	runFormsDutyToItsEnd(ctx, t, service)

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
		"refs_one_source_owed":           oneSourceOwedRows(t, database),
		"refs_one_source_seed_owed":      oneSourceSeedOwedRows(t, database),
		"refs_decisions_forms_seed_owed": decisionsFormsSeedOwedRows(t, database),
	} {
		if len(owed) != 0 {
			t.Fatalf("%s holds %v once the duty is idle, want it empty", queue, owed)
		}
	}
}
