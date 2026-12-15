package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A window created after the owner repair read its source set belongs to its own writer, not to
// the repair. The repair holds the owner's key exclusively (20261215120225), so the window's insert
// waits in its vector trigger until the repair commits, and then copies its own vector. With the
// key try taken out of the repair, the repair still writes only the sources it read, so a window
// written meanwhile keeps its writer's vector; the control, which also rescans the whole owner,
// overwrites that window's newer vector with the one it read.
func TestMeaningVectorRepairDoesNotOverwriteNewWindow(t *testing.T) {
	t.Parallel()
	for _, variant := range []struct {
		name           string
		keyed, rescans bool
	}{
		{name: "owner key", keyed: true},
		{name: "locked source set without the key"},
		{name: "owner-wide rescan control without the key", rescans: true},
	} {
		t.Run(variant.name, func(t *testing.T) {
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
			if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_repair_owner(text,text)'::regprocedure)`).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			const marker = "  select * into v_metadata from public.meaning_vectors_owner(p_kind, v_probe);"
			if strings.Count(definition, marker) != 1 {
				t.Fatal("repair source-set barrier marker missing or repeated")
			}
			definition = strings.Replace(definition, marker, "  perform pg_advisory_xact_lock(hashtext(current_database()), 9101);\n"+marker, 1)
			const keyTry = `  if not pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || p_kind || '/' || p_owner, 0)) then
    raise exception 'meaning vector owner %/% is held by a writer or the fill', p_kind, p_owner
      using errcode = '55P03', detail = p_kind || '/' || p_owner;
  end if;
`
			const lockedFrom = `    from unnest(v_kinds, v_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null`
			const oldFrom = `    from public.embeddings e
   where e.kind = p_kind and (p_kind = 'issue' and e.id = p_owner
          or e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and split_part(e.id, '#', 1) = p_owner)
     and e.embedding is not null and e.model is not null`
			if !variant.keyed {
				if strings.Count(definition, keyTry) != 1 {
					t.Fatal("could not take the owner key try out of the repair")
				}
				definition = strings.Replace(definition, keyTry, "", 1)
			}
			if variant.rescans {
				if strings.Count(definition, lockedFrom) != 1 {
					t.Fatal("control could not replace the read source set")
				}
				definition = strings.Replace(definition, lockedFrom, oldFrom, 1)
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
			testwait.Eventually(t, "repair reads its sources before the new window", func() bool {
				var blocked bool
				return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, barrierPID, repairPID).Scan(&blocked) == nil && blocked
			})
			const insertWindow = `insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('document_block',$1 || '#b2','test','v1','v1',
				('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'v1',now())`
			var count int
			var model string
			var isV1, isV2 bool
			readCopy := func() {
				t.Helper()
				if err := db.Pool.QueryRow(ctx, `select count(*), coalesce(min(model), ''),
					coalesce(bool_and(embedding=('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec), false),
					coalesce(bool_and(embedding=('[' || array_to_string(array_fill(0.02::real,array[1536]),',') || ']')::halfvec), false)
					from meaning_vectors where kind='document_block' and id=$1 and project_key='LABL'`, artifact+"#b2").Scan(&count, &model, &isV1, &isV2); err != nil {
					t.Fatal(err)
				}
			}
			if variant.keyed {
				inserter, err := db.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer inserter.Release()
				var inserterPID int
				if err := inserter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&inserterPID); err != nil {
					t.Fatal(err)
				}
				inserted := make(chan error, 1)
				go func() {
					_, err := inserter.Exec(ctx, insertWindow, artifact)
					inserted <- err
				}()
				insertReceived := false
				defer func() {
					if !insertReceived {
						_, _ = db.Pool.Exec(context.Background(), `select pg_cancel_backend($1)`, inserterPID)
						<-inserted
					}
				}()
				testwait.Eventually(t, "the new window's insert waits in its trigger for the repair's key", func() bool {
					var blocked bool
					return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2)) and exists (
						select 1 from pg_locks where pid = $2 and locktype = 'advisory' and not granted)`, repairPID, inserterPID).Scan(&blocked) == nil && blocked
				})
				if err := barrier.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				repairErr := testwait.Receive(t, "repair after the barrier", done)
				received = true
				if repairErr != nil {
					t.Fatal(repairErr)
				}
				insertErr := testwait.Receive(t, "the new window's insert after the repair commits", inserted)
				insertReceived = true
				if insertErr != nil {
					t.Fatal(insertErr)
				}
				readCopy()
				t.Logf("rows=%d model=%s vector-v1=%t", count, model, isV1)
				if count != 1 || model != "v1" || !isV1 {
					t.Fatalf("the new window's copy is not its writer's own after the repair")
				}
				return
			}
			if _, err := db.Pool.Exec(ctx, insertWindow, artifact); err != nil {
				t.Fatal(err)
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
			readCopy()
			t.Logf("blocked=%t rows=%d model=%s vector-v1=%t vector-v2=%t", blocked, count, model, isV1, isV2)
			if variant.rescans {
				if !blocked || count != 1 || model != "v1" || !isV1 || isV2 {
					t.Fatalf("rescan control did not overwrite v2 with v1")
				}
			} else if count != 1 || model != "v2" || isV1 || !isV2 {
				t.Fatalf("repair overwrote the new window's v2 vector")
			}
		})
	}
}
