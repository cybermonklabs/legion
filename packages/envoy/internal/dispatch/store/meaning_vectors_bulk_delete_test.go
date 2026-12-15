package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A bulk delete of 2,000 embedded windows calls the statement-level trigger once and the per-row
// sync zero times, removing all copies. The control replaces the trigger with a per-row function
// that calls meaning_vectors_sync, so the same delete calls the per-row sync 2,000 times.
// Instrumentation uses a counter table, not pg_stat_user_functions (which needs track_functions).
func TestMeaningVectorBulkDeleteIsSetBased(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "statement level", true: "per-row control"}[control], func(t *testing.T) {
			t.Parallel()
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
			const doc = "33333333-3333-4333-8333-333333333333"
			exec(`insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ('` + doc + `'::uuid, 'LABL', 'bulk', 'Bulk', 'doc', '{"kind":"user","id":"alice"}')`)
			exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				select 'document_block', '` + doc + `#b' || g, 'text ' || g, 'h' || g, 'h' || g,
				       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
				  from generate_series(1, 2000) g`)
			var copies int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'document_block'`).Scan(&copies); err != nil || copies != 2000 {
				t.Fatalf("setup: %d copies (%v), want 2000", copies, err)
			}
			// Instrument per-row sync with a counter table.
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
			if control {
				exec(`create or replace function public.meaning_vectors_embedding_delete_per_row_control() returns trigger
					language plpgsql as $f$ begin perform public.meaning_vectors_sync(old.kind, old.id, old.project_key); return old; end; $f$;
					drop trigger meaning_vectors_delete on embeddings;
					create trigger meaning_vectors_delete after delete on embeddings
					for each row when (old.embedding is not null and old.kind in ('issue','document_block','comment_block','message_block','ask_part'))
					execute function meaning_vectors_embedding_delete_per_row_control()`)
			}
			exec(`delete from embeddings where kind = 'document_block' and id like '` + doc + `#b%'`)
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'document_block'`).Scan(&copies); err != nil || copies != 0 {
				t.Fatalf("after delete: %d copies (%v), want 0", copies, err)
			}
			var syncCalls int
			if err := db.Pool.QueryRow(ctx, `select count(*) from test_bulk_sync_calls`).Scan(&syncCalls); err != nil {
				t.Fatal(err)
			}
			t.Logf("per-row sync calls=%d", syncCalls)
			if control {
				if syncCalls != 2000 {
					t.Fatalf("control: per-row sync called %d times, want 2000", syncCalls)
				}
			} else {
				if syncCalls != 0 {
					t.Fatalf("statement trigger: per-row sync called %d times, want 0", syncCalls)
				}
			}
		})
	}
}
