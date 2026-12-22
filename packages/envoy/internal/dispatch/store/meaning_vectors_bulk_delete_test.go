package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// bulkRemovalSyncCalls writes 2,000 embedded windows of one document, runs control (if any) and
// then removal, checks that no copy remains, and answers how many times the per-row sync ran.
// Instrumentation uses a counter table, not pg_stat_user_functions (which needs track_functions).
func bulkRemovalSyncCalls(t *testing.T, removal, control string) int {
	t.Helper()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	exec(`insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ('33333333-3333-4333-8333-333333333333'::uuid, 'LABL', 'bulk', 'Bulk', 'doc', '{"kind":"user","id":"alice"}')`)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', '33333333-3333-4333-8333-333333333333#b' || g, 'text ' || g, 'h' || g, 'h' || g,
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
		  from generate_series(1, 2000) g`)
	copies := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'document_block'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := copies(); n != 2000 {
		t.Fatalf("setup: %d copies, want 2000", n)
	}
	exec(`create table public.test_bulk_sync_calls (n integer)`)
	var definition string
	if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_sync(text,text,text)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	const entry = "begin\n  if p_kind"
	if !strings.Contains(definition, entry) {
		t.Fatal("cannot instrument meaning_vectors_sync at its entry")
	}
	exec(strings.Replace(definition, entry, "begin\n  insert into public.test_bulk_sync_calls values (1);\n  if p_kind", 1))
	if control != "" {
		exec(control)
	}
	exec(removal)
	if n := copies(); n != 0 {
		t.Fatalf("after %q: %d copies, want 0", removal, n)
	}
	var syncCalls int
	if err := db.Pool.QueryRow(ctx, `select count(*) from test_bulk_sync_calls`).Scan(&syncCalls); err != nil {
		t.Fatal(err)
	}
	t.Logf("per-row sync calls=%d", syncCalls)
	return syncCalls
}

// A bulk delete of 2,000 embedded windows runs the statement-level trigger, which calls the per-row
// sync zero times and removes all copies. The control replaces the trigger with a per-row function
// that calls meaning_vectors_sync, so the same delete calls it 2,000 times.
func TestMeaningVectorBulkDeleteIsSetBased(t *testing.T) {
	t.Parallel()
	const removal = `delete from embeddings where kind = 'document_block'`
	t.Run("statement level", func(t *testing.T) {
		t.Parallel()
		if calls := bulkRemovalSyncCalls(t, removal, ""); calls != 0 {
			t.Fatalf("statement trigger: per-row sync called %d times, want 0", calls)
		}
	})
	t.Run("per-row control", func(t *testing.T) {
		t.Parallel()
		control := `create or replace function public.meaning_vectors_embedding_delete_per_row_control() returns trigger
			language plpgsql as $f$ begin perform public.meaning_vectors_sync(old.kind, old.id, old.project_key); return old; end; $f$;
			drop trigger meaning_vectors_delete on embeddings;
			create trigger meaning_vectors_delete after delete on embeddings
			for each row when (old.embedding is not null and old.kind in ('issue','document_block','comment_block','message_block','ask_part'))
			execute function meaning_vectors_embedding_delete_per_row_control()`
		if calls := bulkRemovalSyncCalls(t, removal, control); calls != 2000 {
			t.Fatalf("control: per-row sync called %d times, want 2000", calls)
		}
	})
}

// A bulk clear of 2,000 vectors, written as the coverage pass's dropForeignVectors writes it, runs
// the statement-level clear trigger, which calls the per-row sync zero times and removes all
// copies. The control restores the per-row update trigger for clears and drops the statement-level
// one, so the same clear calls the sync 2,000 times.
func TestMeaningVectorBulkClearIsSetBased(t *testing.T) {
	t.Parallel()
	const removal = `update embeddings set embedding = null, model = null, embedded_hash = null, embedded_at = null
		where kind = 'document_block'`
	t.Run("statement level", func(t *testing.T) {
		t.Parallel()
		if calls := bulkRemovalSyncCalls(t, removal, ""); calls != 0 {
			t.Fatalf("statement trigger: per-row sync called %d times, want 0", calls)
		}
	})
	t.Run("per-row control", func(t *testing.T) {
		t.Parallel()
		control := `drop trigger meaning_vectors_clear on embeddings;
			drop trigger meaning_vectors_update on embeddings;
			create trigger meaning_vectors_update after update of embedding, model on embeddings
			for each row when (old.kind in ('issue','document_block','comment_block','message_block','ask_part'))
			execute function meaning_vectors_embedding_update()`
		if calls := bulkRemovalSyncCalls(t, removal, control); calls != 2000 {
			t.Fatalf("control: per-row sync called %d times, want 2000", calls)
		}
	})
}
