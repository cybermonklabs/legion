package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// bulkRemovalDeletes removes the vectors of 2000 windows of one document by one statement, and answers how many
// statements deleted from meaning_vectors for it.
func bulkRemovalDeletes(t *testing.T, removal, control string) int {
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
	exec(`insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', '33333333-3333-4333-8333-333333333333#b' || g, 'text ' || g, 'h' || g, 'h' || g,
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
		  from generate_series(1, 2000) g`)
	copies := func() int {
		t.Helper()
		return repairCount(t, db, `select count(*) from meaning_vectors where kind = 'document_block'`)
	}
	if n := copies(); n != 2000 {
		t.Fatalf("setup: %d copies, want 2000", n)
	}
	exec(`create table public.test_bulk_deletes (n integer);
		create function public.test_count_bulk_delete() returns trigger language plpgsql as $$
		begin insert into public.test_bulk_deletes values (1); return null; end $$;
		create trigger test_count_bulk_delete after delete on public.meaning_vectors
		for each statement execute function public.test_count_bulk_delete()`)
	if control != "" {
		exec(control)
	}
	exec(removal)
	if n := copies(); n != 0 {
		t.Fatalf("after %q: %d copies, want 0", removal, n)
	}
	return repairCount(t, db, `select count(*) from test_bulk_deletes`)
}

const deleteOfOneVector = `create function public.test_delete_one_vector() returns trigger language plpgsql as $$
	begin
	  delete from public.meaning_vectors where project_key = old.project_key and kind = old.kind and id = old.id;
	  return null;
	end $$;`

func TestMeaningVectorBulkDeleteIsSetBased(t *testing.T) {
	t.Parallel()
	const removal = `delete from embeddings where kind = 'document_block'`
	t.Run("statement level", func(t *testing.T) {
		t.Parallel()
		if deletes := bulkRemovalDeletes(t, removal, ""); deletes != 1 {
			t.Fatalf("the windows' vectors went by %d statements, want one for their project", deletes)
		}
	})
	t.Run("per-row control", func(t *testing.T) {
		t.Parallel()
		control := deleteOfOneVector + `
			drop trigger meaning_vectors_delete on embeddings;
			create trigger meaning_vectors_delete after delete on embeddings
			for each row execute function public.test_delete_one_vector()`
		if deletes := bulkRemovalDeletes(t, removal, control); deletes != 2000 {
			t.Fatalf("control: the windows' vectors went by %d statements, want 2000", deletes)
		}
	})
}

func TestMeaningVectorBulkClearIsSetBased(t *testing.T) {
	t.Parallel()
	const removal = `update embeddings set embedded_hash = null, model = null, embedded_at = null where kind = 'document_block'`
	t.Run("statement level", func(t *testing.T) {
		t.Parallel()
		if deletes := bulkRemovalDeletes(t, removal, ""); deletes != 1 {
			t.Fatalf("the windows' vectors went by %d statements, want one for their project", deletes)
		}
	})
	t.Run("per-row control", func(t *testing.T) {
		t.Parallel()
		control := deleteOfOneVector + `
			drop trigger meaning_vectors_clear on embeddings;
			create trigger meaning_vectors_clear after update on embeddings
			for each row execute function public.test_delete_one_vector()`
		if deletes := bulkRemovalDeletes(t, removal, control); deletes != 2000 {
			t.Fatalf("control: the windows' vectors went by %d statements, want 2000", deletes)
		}
	})
}
