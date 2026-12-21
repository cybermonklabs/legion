package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Restore the old unconditional trigger predicates as a mutation control. The
// instrumented sync still performs its real work, while the counter exposes calls
// that produce no vector and would otherwise be invisible in the result.
func TestMeaningVectorEmbeddingTriggersSkipNullVectors(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		name := "filtered"
		if control {
			name = "control with unfiltered triggers"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			exec := func(sql string) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			// Instrument meaning_vectors_sync to count per-row calls. The statement-level delete
			// and clear triggers do not call it, so a sync call count on a delete or a clear
			// measures whether the per-row path ran.
			exec(`create table public.test_vector_sync_calls (n integer)`)
			var definition string
			if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_sync(text,text,text)'::regprocedure)`).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			const entry = "begin\n  if p_kind"
			if !strings.Contains(definition, entry) {
				t.Fatal("cannot instrument meaning_vectors_sync at its entry")
			}
			exec(strings.Replace(definition, entry, "begin\n  insert into public.test_vector_sync_calls values (1);\n  if p_kind", 1))
			if control {
				// Restore unconditional per-row triggers: the insert fires on every kind, the
				// update fires on every write of a vector or model, and the delete uses a per-row
				// function that calls meaning_vectors_sync; the statement-level clear is dropped.
				exec(`drop trigger meaning_vectors_insert on public.embeddings;
					create trigger meaning_vectors_insert after insert on public.embeddings for each row
					when (new.kind in ('issue','document_block','comment_block','message_block','ask_part'))
					execute function public.meaning_vectors_embedding_insert();
					drop trigger meaning_vectors_clear on public.embeddings;
					drop trigger meaning_vectors_update on public.embeddings;
					create trigger meaning_vectors_update after update of embedding, model on public.embeddings for each row
					when (new.kind in ('issue','document_block','comment_block','message_block','ask_part'))
					execute function public.meaning_vectors_embedding_update();
					create or replace function public.meaning_vectors_embedding_delete_control() returns trigger
					language plpgsql as $f$ begin perform public.meaning_vectors_sync(old.kind, old.id, old.project_key); return old; end; $f$;
					drop trigger meaning_vectors_delete on public.embeddings;
					create trigger meaning_vectors_delete after delete on public.embeddings
					for each row when (old.kind in ('issue','document_block','comment_block','message_block','ask_part'))
					execute function public.meaning_vectors_embedding_delete_control()`)
			}
			calls := func() int { return repairCount(t, db, `select count(*) from test_vector_sync_calls`) }
			copies := func() int {
				return repairCount(t, db, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1'`)
			}
			wantNullInsertCalls := 0
			wantNullDeleteCalls := 0
			if control {
				wantNullInsertCalls = 1
				wantNullDeleteCalls = 1 // per-row delete trigger calls sync
			}
			exec(`insert into embeddings(kind,id,text_snapshot,content_hash) values ('issue','LABL-1','test','hash')`)
			if got := calls(); got != wantNullInsertCalls || copies() != 0 {
				t.Fatalf("null insert: sync calls=%d copies=%d, want %d and 0", got, copies(), wantNullInsertCalls)
			}
			exec(`delete from embeddings where kind='issue' and id='LABL-1'`)
			// The statement-level trigger does not call meaning_vectors_sync, so the call count
			// stays at the insert's count unless the control's per-row trigger is active.
			if got := calls(); got != wantNullInsertCalls+wantNullDeleteCalls || copies() != 0 {
				t.Fatalf("null delete: sync calls=%d copies=%d, want %d and 0", got, copies(), wantNullInsertCalls+wantNullDeleteCalls)
			}
			exec(`insert into embeddings(kind,id,text_snapshot,content_hash,embedding,model,embedded_at)
				values ('issue','LABL-1','test','hash', ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now())`)
			wantAfterVecInsert := wantNullInsertCalls + wantNullDeleteCalls + 1
			if calls() != wantAfterVecInsert || copies() != 1 {
				t.Fatalf("vector insert: sync calls=%d copies=%d, want %d and 1", calls(), copies(), wantAfterVecInsert)
			}
			exec(`delete from embeddings where kind='issue' and id='LABL-1'`)
			wantAfterVecDelete := wantAfterVecInsert
			if control {
				wantAfterVecDelete += 1
			}
			if calls() != wantAfterVecDelete || copies() != 0 {
				t.Fatalf("vector delete: sync calls=%d copies=%d, want %d and 0", calls(), copies(), wantAfterVecDelete)
			}
			exec(`insert into embeddings(kind,id,text_snapshot,content_hash,embedding,model,embedded_at)
				values ('issue','LABL-1','test','hash', ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now())`)
			wantAfterReinsert := wantAfterVecDelete + 1
			if calls() != wantAfterReinsert || copies() != 1 {
				t.Fatalf("vector reinsert: sync calls=%d copies=%d, want %d and 1", calls(), copies(), wantAfterReinsert)
			}
			// A clear runs the statement-level trigger, which calls no sync; the control's per-row
			// update trigger calls it once.
			exec(`update embeddings set embedding = null where kind='issue' and id='LABL-1'`)
			wantAfterClear := wantAfterReinsert
			if control {
				wantAfterClear += 1
			}
			if calls() != wantAfterClear || copies() != 0 {
				t.Fatalf("vector clear: sync calls=%d copies=%d, want %d and 0", calls(), copies(), wantAfterClear)
			}
			exec(`delete from embeddings where kind='issue' and id='LABL-1'`)
			wantAfterClearedDelete := wantAfterClear
			if control {
				wantAfterClearedDelete += 1
			}
			if calls() != wantAfterClearedDelete || copies() != 0 {
				t.Fatalf("delete after clear: sync calls=%d copies=%d, want %d and 0", calls(), copies(), wantAfterClearedDelete)
			}
		})
	}
}
