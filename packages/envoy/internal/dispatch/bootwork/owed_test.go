package bootwork

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func settle(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.FillBM25CountsWhen(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.RetireIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	documents := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), BuildCommit: "bootwork-test"})
	defer func() { _ = documents.Shutdown(context.Background()) }()
	if _, err := documents.FillAnchorArtifactSpellings(ctx); err != nil {
		t.Fatal(err)
	}
	if err := texttreefill.RecordBuild(ctx, database.Pool, "bootwork-test"); err != nil {
		t.Fatal(err)
	}
	treeCtx, stopTree := context.WithCancel(ctx)
	treeStopped := make(chan struct{})
	go func() {
		defer close(treeStopped)
		texttreefill.Run(treeCtx, database.Pool, storetest.Leases(t, database.Pool), "bootwork-test", 0)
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
	upkeepCtx, stopUpkeep := context.WithCancel(ctx)
	upkeepStopped := make(chan struct{})
	go func() {
		defer close(upkeepStopped)
		upkeep.Run(upkeepCtx, upkeep.Config{Leases: storetest.RawLeases(t, database.Pool)})
	}()
	testwait.Until(t, "the search upkeep's activation and marks", func() (bool, bool) {
		for _, name := range []string{"search_upkeep", "search_upkeep_marks"} {
			n, err := workNamed(t, name).Owed(ctx, database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				return false, false
			}
		}
		return true, true
	})
	stopUpkeep()
	testwait.Receive(t, "the search upkeep to stop", upkeepStopped)
	for {
		batch, err := refs.SeedOneSourceBatch(ctx, database.Pool, 1000, text.Origins{}, clock.Real())
		if err != nil {
			t.Fatal(err)
		}
		if batch.Done {
			break
		}
	}
	if debts, err := Owed(ctx, database.Pool); err != nil || len(debts) != 0 {
		t.Fatalf("UNKNOWN: the database owes %v (%v) after the server's boot work ran on it", debts, err)
	}
}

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

const (
	plantProject = `insert into projects (key, name, default_assignee) values ('BOOT', 'Boot', 'alice')`
	plantIssue   = `insert into issues (key, project_key, number, title, created_by, rank)
		values ('BOOT-1', 'BOOT', 1, 'Boot', '{"kind":"user","id":"alice"}', 'U')`
	plantDocument = `insert into artifacts (project_key, slug, name, kind, created_by)
		values ('BOOT', 'boot', 'boot.md', 'doc', '{"kind":"user","id":"alice"}')`
	plantComment = `insert into comments (issue_key, author, body)
		values ('BOOT-1', '{"kind":"user","id":"alice"}', 'A comment.')`
	plantMessage = `insert into messages (issue_key, author, body)
		values ('BOOT-1', '{"kind":"user","id":"alice"}', 'A message.')`
	plantAsk = `insert into asks (issue_key, author, question, options)
		values ('BOOT-1', '{"kind":"user","id":"alice"}', 'Which transport?', '[{"label":"REST"}]')`
)

var owe = map[string][]string{
	"meaning_vectors":               {`update meaning_vectors_fill set done = false, paused = false`},
	"search_items_bm25_terms_fill":  {`update search_items_bm25_terms_fill set done = false`},
	"anchor_artifact_spelling_fill": {`update anchor_artifact_spelling_fill set done = false`},
	"key_fills": {`update key_fill_control set paused = false`,
		`insert into key_fills (table_name) values ('issues') on conflict (table_name) do update set done_at = null`},
	"session_tuple_marks": {`update key_fill_control set paused = false`, `insert into session_tuple_marks (session_id) values ('session')`},
	"search_text_versions_fill": {`insert into events (seq, type, actor, payload, notify)
		values (1, 'bootwork.planted', '{"kind":"user","id":"alice"}', '{}', false)`},
	"search_indexes": {`drop index ` + store.SearchIndexes()[0].Name},
	"index_retirement": {`create index embeddings_cosine on public.embeddings
		using hnsw (embedding vector_cosine_ops) where embedding is not null`},
	"text_tree_rebuild":              {`update text_tree_rebuild set done = false`},
	"search_items_queue":             {`insert into search_items_queue (kind, item_id) values ('issue', 'BOOT-1')`},
	"search_upkeep":                  {`update search_upkeep_state set activated_at = null`},
	"search_upkeep_marks":            {`insert into search_upkeep_marks (source, kind, key, items) values ('count', 'issue', 'm', 1)`},
	"search_coverage_deltas":         {`insert into search_coverage_deltas (kind, model, matched, dead, items) values ('issue', 'm', true, false, 1)`},
	"refs_forms_owed":                {`insert into refs_forms_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_decisions_forms_owed":      {`insert into refs_decisions_forms_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_decisions_forms_seed_owed": {`insert into refs_decisions_forms_seed_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_store_forms_owed":          {`insert into refs_store_forms_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_result_forms_owed":         {`insert into refs_result_forms_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_one_source_seed_cursor":    {`update refs_one_source_seed_cursor set done_at = null`},
	"refs_one_source_owed":           {`insert into refs_one_source_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_one_source_seed_owed":      {`insert into refs_one_source_seed_owed (kind, id) values ('comment', gen_random_uuid())`},
	"refs_grammar_owed":              {`insert into refs_grammar_owed (kind, id) values ('comment', gen_random_uuid())`},
	"block_grammar_owed":             {`insert into block_grammar_owed (kind, id) values ('comment', gen_random_uuid())`},
	"reference_excerpt_owed":         {`insert into reference_excerpt_owed (artifact_id, version) values (gen_random_uuid(), 1)`},
	"meaning_vectors_owner_repairs":  {`insert into meaning_vectors_owner_repairs (kind, owner_id) values ('issue', 'BOOT-1')`},
	"search_word_projects": {plantProject,
		`insert into search_word_projects (project_key, items, listed) values ('BOOT', 0, true)
			on conflict (project_key) do update set listed = true`},
	"block_index_documents": {plantProject, plantDocument,
		`insert into document_block_versions (artifact_id) select id from artifacts`},
	"document_windows": {plantProject, plantDocument,
		`insert into document_block_versions (artifact_id, version, windows_owed_at) select id, 1, now() from artifacts`},
	"doc_settlements_pending": {plantProject, plantDocument,
		`insert into doc_settlements_pending (artifact_id) select id from artifacts`},
	"comment_block_index": {plantProject, plantIssue, plantComment,
		`update comment_block_state set owed_at = now(), windows_owed_at = null`},
	"message_block_index": {plantProject, plantIssue, plantMessage,
		`update message_block_state set owed_at = now(), windows_owed_at = null`},
	"ask_block_index": {plantProject, plantIssue, plantAsk,
		`update ask_block_state set owed_at = now(), windows_owed_at = null`},
	"comment_windows": {plantProject, plantIssue, plantComment,
		`update comment_block_state set body_sha256 = 'sum', owed_at = null, windows_owed_at = now()`},
	"message_windows": {plantProject, plantIssue, plantMessage,
		`update message_block_state set body_sha256 = 'sum', owed_at = null, windows_owed_at = now()`},
	"ask_windows": {plantProject, plantIssue, plantAsk,
		`update ask_block_state set body_sha256 = 'sum', owed_at = null, windows_owed_at = now()`},
}

// TestOwedNamesEachBootWorkTheDatabaseStillOwes: a database the server's boot work ran on owes
// none, and each Work made owed on it, by the state its read finds owed, is named.
func TestOwedNamesEachBootWorkTheDatabaseStillOwes(t *testing.T) {
	t.Parallel()
	for _, work := range Works {
		if len(owe[work.Name]) == 0 {
			t.Errorf("%s: owe holds no statement that makes it owed", work.Name)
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
	for table, other := range map[string]string{
		"text_tree_rebuild":            "search_items_bm25_terms_fill",
		"search_items_bm25_terms_fill": "text_tree_rebuild",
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
			if _, err := database.Pool.Exec(ctx, `update `+other+` set done = false`); err != nil {
				t.Fatal(err)
			}
			debts, err := Owed(ctx, database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(debts, func(d Debt) bool { return d.Name == table }) {
				t.Errorf("a database without %s owes it: %v", table, debts)
			}
			if !slices.ContainsFunc(debts, func(d Debt) bool { return d.Name == other }) {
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
	for _, table := range []string{"search_items_bm25_terms_fill", "anchor_artifact_spelling_fill"} {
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

// TestAPausedKeyFillOwesNothing: the key fill makes no batch while it is paused or its watch has ended,
// and the walk of the session marks waits for it while everything is public, so no wait ends either.
// A restricted member ends that waiting alone.
func TestAPausedKeyFillOwesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	run := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	run(`delete from key_fills`)
	run(`insert into key_fills (table_name) values ('issues')`)
	run(`insert into session_tuple_marks (session_id) values ('session')`)
	for _, state := range []struct {
		name, prepare string
		fill, marks   int64
	}{
		{"running", `update key_fill_control set paused = false, watched_until = null`, 1, 1},
		{"paused", `update key_fill_control set paused = true`, 0, 0},
		{"no longer watched", `update key_fill_control set paused = false, watched_until = now() - interval '1 minute'`, 0, 0},
		{"no longer watched, beside a restricted member", `insert into people (email, member_kind) values ('guest@example.com', 'restricted')`, 0, 1},
	} {
		run(state.prepare)
		for name, want := range map[string]int64{"key_fills": state.fill, "session_tuple_marks": state.marks} {
			if n, err := workNamed(t, name).Owed(ctx, database.Pool); err != nil || n != want {
				t.Errorf("with a key fill %s, %s owes %d (%v), want %d", state.name, name, n, err, want)
			}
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
