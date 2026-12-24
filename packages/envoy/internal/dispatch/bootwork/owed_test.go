package bootwork

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

// settle runs on database the boot work a server does on a migrated database that holds nothing
// yet, with the server's own functions: the fills, the meaning vector partitions and graphs, the
// search indexes, the index retirement, a pass of the display tree fill and the coverage counts'
// fill. It fails naming each Work the database owes after them.
func settle(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	for _, fill := range []func(context.Context) (int64, error){
		func(ctx context.Context) (int64, error) { return database.FillDocumentSearch(ctx, versions.HeadForm) },
		database.FillSessionTitles, database.FillIssueSessions,
		database.FillEmbeddingProjectKeys, database.FillSearchItems, database.FillPriorityMembers,
		database.FillIssueResolved, database.FillPriorityMembersFields, database.FillPriorityMembersOrder,
		func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, nil) },
	} {
		if _, err := fill(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.RetireIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if err := texttreefill.RecordBuild(ctx, database.Pool, "bootwork-test"); err != nil {
		t.Fatal(err)
	}
	treeCtx, stopTree := context.WithCancel(ctx)
	treeStopped := make(chan struct{})
	go func() {
		defer close(treeStopped)
		texttreefill.Run(treeCtx, database.Pool, storetest.Leases(t, database.Pool), "bootwork-test")
	}()
	testwait.Until(t, "the display tree fill's pass", func() (bool, bool) {
		n, err := workNamed(t, "text_tree_rebuild").Owed(ctx, database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return n == 0, n == 0
	})
	stopTree()
	testwait.Receive(t, "the display tree fill to stop", treeStopped)
	if err := embedqueue.FillCoverage(ctx, database); err != nil {
		t.Fatal(err)
	}
	if debts, err := Owed(ctx, database.Pool); err != nil || len(debts) != 0 {
		t.Fatalf("UNKNOWN: the database owes %v (%v) after the server's boot work ran on it", debts, err)
	}
}

// workNamed is the Work of Works named name.
func workNamed(t *testing.T, name string) Work {
	t.Helper()
	for _, work := range Works {
		if work.Name == name {
			return work
		}
	}
	t.Fatalf("no Work is named %s", name)
	return Work{}
}

// plantedByTheServer are the Works whose debt needs a document or an item the server indexed,
// with the test that plants it on a real server's rows and holds Owed's caller to it.
var plantedByTheServer = map[string]string{
	"block_index_documents":   "cmd/dispatch's TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
	"comment_block_index":     "cmd/dispatch's TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
	"message_block_index":     "cmd/dispatch's TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
	"ask_block_index":         "cmd/dispatch's TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
	"document_windows":        "cmd/dispatch's TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
	"comment_windows":         "cmd/dispatch's TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
	"message_windows":         "cmd/dispatch's TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
	"ask_windows":             "cmd/dispatch's TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
	"doc_settlements_pending": "cmd/dispatch's TestFreezeWarmWaitsForBlockIndexAndWindowDebt",
}

// owe makes each Work owed on a settled database, by the row or the state its read finds owed.
var owe = map[string][]string{
	"document_search_backfill":        {`update document_search_backfill set done = false`},
	"session_titles_backfill":         {`insert into session_titles_backfill default values`},
	"issue_sessions_fill":             {`insert into issue_sessions_fill default values`},
	"embeddings_project_key_backfill": {`update embeddings_project_key_backfill set done = false`},
	"meaning_vectors":                 {`update meaning_vectors_fill set done = false, paused = false`},
	"search_items_fill":               {`update search_items_fill set done = false`},
	"search_items_bm25_terms_fill":    {`update search_items_bm25_terms_fill set done = false`},
	"search_text_versions_fill": {`insert into events (seq, type, actor, payload, notify)
		values (1, 'bootwork.planted', '{"kind":"user","id":"alice"}', '{}', false)`},
	"priority_members_fill":        {`update priority_members_fill set done = false`},
	"issue_resolved_fill":          {`update issue_resolved_fill set done = false`},
	"priority_members_fields_fill": {`update priority_members_fields_fill set done = false`},
	"priority_members_order_fill":  {`update priority_members_order_fill set done = false`},
	"search_indexes":               {`drop index ` + store.SearchIndexes()[0].Name},
	"index_retirement": {`create index embeddings_cosine on public.embeddings
		using hnsw (embedding vector_cosine_ops) where embedding is not null`},
	"text_tree_rebuild":              {`update text_tree_rebuild set done = false`},
	"search_coverage_filled":         {`delete from search_coverage_filled`},
	"search_items_queue":             {`insert into search_items_queue (kind, item_id) values ('issue', 'BOOT-1')`},
	"search_coverage_deltas":         {`insert into search_coverage_deltas (kind, model, matched, dead, items) values ('issue', 'm', true, false, 1)`},
	"refs_forms_owed":                {`insert into refs_forms_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_decisions_forms_owed":      {`insert into refs_decisions_forms_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_decisions_forms_seed_owed": {`insert into refs_decisions_forms_seed_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_store_forms_owed":          {`insert into refs_store_forms_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_result_forms_owed":         {`insert into refs_result_forms_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_grammar_owed":              {`insert into refs_grammar_owed (kind, id) values ('comment', gen_random_uuid())`},
	"block_grammar_owed":             {`insert into block_grammar_owed (kind, id) values ('comment', gen_random_uuid())`},
	"reference_excerpt_owed":         {`insert into reference_excerpt_owed (artifact_id, version) values (gen_random_uuid(), 1)`},
	"meaning_vectors_owner_repairs":  {`insert into meaning_vectors_owner_repairs (kind, owner_id) values ('issue', 'BOOT-1')`},
}

// TestOwedNamesEachBootWorkTheDatabaseStillOwes: a database the server's boot work ran on owes
// none, and each Work made owed on it, by the state its read finds owed, is named. A Work this
// test cannot owe without a server's rows is one plantedByTheServer names.
func TestOwedNamesEachBootWorkTheDatabaseStillOwes(t *testing.T) {
	t.Parallel()
	for _, work := range Works {
		_, planted := owe[work.Name]
		_, elsewhere := plantedByTheServer[work.Name]
		if planted == elsewhere {
			t.Errorf("%s: owe it here or name the test that does in plantedByTheServer, one of the two", work.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(owe)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := testwait.Context(t)
			settle(t, database)
			for _, statement := range owe[name] {
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			debts, err := Owed(ctx, database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(debts, func(d Debt) bool { return d.Name == name && d.Count > 0 }) {
				t.Errorf("Owed answers %v, which does not name %s", debts, name)
			}
		})
	}
}

// TestABuildWithoutAWorksTableOwesNoneOfIt: a database older than the migration that made a
// Work's table owes none of that Work, and reading it is no error, as on the build before it.
func TestABuildWithoutAWorksTableOwesNoneOfIt(t *testing.T) {
	t.Parallel()
	for _, table := range []string{
		"text_tree_rebuild", "document_search_backfill", "embeddings_project_key_backfill", "search_items_fill", "search_items_bm25_terms_fill",
		"priority_members_fill", "issue_resolved_fill", "priority_members_fields_fill", "priority_members_order_fill",
	} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := testwait.Context(t)
			if _, err := database.Pool.Exec(ctx, `drop table `+table); err != nil {
				t.Fatal(err)
			}
			work := workNamed(t, table)
			if present, err := work.Present(ctx, database.Pool); err != nil || present {
				t.Fatalf("a database without %s reads present = %t (%v)", table, present, err)
			}
			if n, err := work.Owed(ctx, database.Pool); err != nil || n != 0 {
				t.Fatalf("a database without %s owes %d (%v), want nothing", table, n, err)
			}
			if table == "document_search_backfill" {
				return
			}
			if _, err := database.Pool.Exec(ctx, `update document_search_backfill set done = false`); err != nil {
				t.Fatal(err)
			}
			debts, err := Owed(ctx, database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(debts, func(d Debt) bool { return d.Name == table }) {
				t.Errorf("a database without %s owes it: %v", table, debts)
			}
			if !slices.ContainsFunc(debts, func(d Debt) bool { return d.Name == "document_search_backfill" }) {
				t.Errorf("the other Works were not read beside the absent one: %v", debts)
			}
		})
	}
}

// TestOwedAnswersTheErrorOfAReadThatFails: a read the database refuses is the caller's error,
// never a Work read as settled.
func TestOwedAnswersTheErrorOfAReadThatFails(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := Owed(ctx, tx); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("Owed on a closed transaction answered %v, want its error", err)
	}
}

// TestAFillWhoseRecordIsMissingOrNullStillOwes: a fill's progress row that is gone, or whose done
// is null, owes the fill as an unfinished one does, through the store's own read of each fill.
func TestAFillWhoseRecordIsMissingOrNullStillOwes(t *testing.T) {
	t.Parallel()
	for _, table := range []string{
		"document_search_backfill", "embeddings_project_key_backfill", "search_items_fill", "search_items_bm25_terms_fill",
		"priority_members_fill", "issue_resolved_fill", "priority_members_fields_fill", "priority_members_order_fill",
	} {
		for _, state := range []struct{ name, prepare string }{
			{"missing", `delete from %s`},
			{"null", `alter table %[1]s alter column done drop not null; update %[1]s set done = null`},
		} {
			t.Run(table+"/"+state.name, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				ctx := testwait.Context(t)
				if _, err := database.Pool.Exec(ctx, fmt.Sprintf(state.prepare, table)); err != nil {
					t.Fatal(err)
				}
				if n, err := workNamed(t, table).Owed(ctx, database.Pool); err != nil || n != 1 {
					t.Fatalf("a %s %s record owes %d (%v), want 1", state.name, table, n, err)
				}
			})
		}
	}
}

// TestAPausedMeaningVectorFillOwesNothing: a meaning vector fill paused for a backup makes no pass
// until an operator records the backup and unpauses it, so no wait ends it; it owes nothing, as the
// server reads it (store.MeaningVectorWorkSettled).
func TestAPausedMeaningVectorFillOwesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done = false, paused = true, requires_backup = true, backup_ref = null`); err != nil {
		t.Fatal(err)
	}
	if n, err := workNamed(t, "meaning_vectors").Owed(ctx, database.Pool); err != nil || n != 0 {
		t.Fatalf("a paused meaning vector fill owes %d (%v), want nothing", n, err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set paused = false, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
	if n, err := workNamed(t, "meaning_vectors").Owed(ctx, database.Pool); err != nil || n != 1 {
		t.Fatalf("an unpaused unfinished meaning vector fill owes %d (%v), want 1", n, err)
	}
}
