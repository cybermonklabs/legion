package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A window created after repair locks its source set belongs to its own writer,
// not to a later owner-wide rescan by the repair. Since migration 20261215200438 the
// repair also skips a window whose current copy already holds its vector, which on its
// own keeps a rescan off the new window while the window's copy holds its committed
// vector, so the first control takes out both. In the last two cases the new window's
// copy is not yet made when the repair rescans (here deleted after the insert copied it),
// so the copied-window filter does not skip it and only the locked source set keeps the
// repair off it: their control takes out the locked source set alone.
func TestMeaningVectorRepairDoesNotOverwriteNewWindow(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name                        string
		control, keepFilter, nocopy bool
	}{
		{name: "locked source set"},
		{name: "owner-wide rescan control", control: true},
		{name: "locked source set, copy not yet made", nocopy: true},
		{name: "owner-wide rescan control, copy not yet made", control: true, keepFilter: true, nocopy: true},
	} {
		control := mode.control
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			const artifact = "33333333-3333-4333-8333-333333333333"
			if _, err := db.Pool.Exec(ctx, `insert into artifacts(id,project_key,slug,name,kind,created_by)
				values ($1::uuid,'LABL','doc','Document','doc','{"kind":"user","id":"alice"}')`, artifact); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('document_block',$1 || '#b1','test','v1','v1',
				('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'v1',now())`, artifact); err != nil {
				t.Fatal(err)
			}
			var definition string
			if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_repair_owner_batch(text,text,integer)'::regprocedure)`).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			const marker = "  select * into v_metadata from public.meaning_vectors_owner(p_kind, v_probe);"
			if strings.Count(definition, marker) != 1 {
				t.Fatal("repair source-lock barrier marker missing or repeated")
			}
			definition = strings.Replace(definition, marker, "  perform pg_advisory_xact_lock(hashtext(current_database()), 9101);\n"+marker, 1)
			const lockedFrom = `    from unnest(v_locked_kinds, v_locked_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null`
			const oldFrom = `    from public.embeddings e
   where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
          or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
     and e.embedding is not null and e.model is not null`
			if control {
				// The repair's skip of a window already copied with its vector.
				const copiedFilter = `
     and not exists (
       select 1 from public.meaning_vectors c
        where c.project_key = v_metadata.project_key and c.kind = e.kind and c.id = e.id
          and c.model = e.model and c.embedding = e.embedding::public.halfvec(1536))`
				if strings.Count(definition, lockedFrom+copiedFilter) != 1 {
					t.Fatal("control could not replace the locked source set and its copied-window filter")
				}
				if mode.keepFilter {
					definition = strings.Replace(definition, lockedFrom+copiedFilter, oldFrom+copiedFilter, 1)
				} else {
					definition = strings.Replace(definition, lockedFrom+copiedFilter, oldFrom, 1)
				}
			}
			if _, err := db.Pool.Exec(ctx, definition); err != nil {
				t.Fatal(err)
			}
			barrier, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer barrier.Rollback(context.Background())
			var barrierPID int
			if err := barrier.QueryRow(ctx, `select pg_backend_pid()`).Scan(&barrierPID); err != nil {
				t.Fatal(err)
			}
			if _, err := barrier.Exec(ctx, `select pg_advisory_xact_lock(hashtext(current_database()), 9101)`); err != nil {
				t.Fatal(err)
			}
			repair, err := db.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer repair.Release()
			var repairPID int
			if err := repair.QueryRow(ctx, `select pg_backend_pid()`).Scan(&repairPID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := repair.Exec(ctx, `select public.meaning_vectors_repair_owner('document_block',$1)`, artifact)
				done <- err
			}()
			received := false
			defer func() {
				if !received {
					_, _ = db.Pool.Exec(context.Background(), `select pg_cancel_backend($1)`, repairPID)
					<-done
				}
			}()
			testwait.Eventually(t, "repair source locks before the new window", func() bool {
				var blocked bool
				return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, barrierPID, repairPID).Scan(&blocked) == nil && blocked
			})
			if _, err := db.Pool.Exec(ctx, `insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('document_block',$1 || '#b2','test','v1','v1',
				('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'v1',now())`, artifact); err != nil {
				t.Fatal(err)
			}
			if mode.nocopy {
				if _, err := db.Pool.Exec(ctx, `delete from meaning_vectors where kind = 'document_block' and id = $1 || '#b2'`, artifact); err != nil {
					t.Fatal(err)
				}
			}
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			var writerPID int
			if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Exec(ctx, `update embeddings set model='v2',embedding=('[' || array_to_string(array_fill(0.02::real,array[1536]),',') || ']')::vector
				where kind='document_block' and id=$1`, artifact+"#b2"); err != nil {
				t.Fatal(err)
			}
			if err := barrier.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var repairErr error
			blocked := false
			testwait.Eventually(t, "repair to finish or wait for the new window writer", func() bool {
				select {
				case repairErr = <-done:
					received = true
					return true
				default:
				}
				return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, writerPID, repairPID).Scan(&blocked) == nil && blocked
			})
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !received {
				repairErr = testwait.Receive(t, "repair after writer commits", done)
				received = true
			}
			if repairErr != nil {
				t.Fatal(repairErr)
			}
			var count int
			var model string
			var isV1, isV2 bool
			if err := db.Pool.QueryRow(ctx, `select count(*), min(model),
				bool_and(embedding=('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec),
				bool_and(embedding=('[' || array_to_string(array_fill(0.02::real,array[1536]),',') || ']')::halfvec)
				from meaning_vectors where kind='document_block' and id=$1 and project_key='LABL'`, artifact+"#b2").Scan(&count, &model, &isV1, &isV2); err != nil {
				t.Fatal(err)
			}
			t.Logf("blocked=%t rows=%d model=%s vector-v1=%t vector-v2=%t", blocked, count, model, isV1, isV2)
			if control {
				if !blocked || count != 1 || model != "v1" || !isV1 || isV2 {
					t.Fatalf("rescan control did not overwrite v2 with v1")
				}
			} else if count != 1 || model != "v2" || isV1 || !isV2 {
				t.Fatalf("repair overwrote the new window's v2 vector")
			}
		})
	}
}
