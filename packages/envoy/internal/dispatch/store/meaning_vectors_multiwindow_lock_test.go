package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorOwnerSyncDoesNotDeadlockMultiWindowWriter(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "queue only", true: "inline vector writes control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			const artifact = "11111111-1111-4111-8111-111111111111"
			if _, err := db.Pool.Exec(ctx, `insert into artifacts(id,project_key,slug,name,kind,created_by)
				values ($1::uuid,'LABL','doc','Document','doc','{"kind":"user","id":"alice"}')`, artifact); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `insert into embeddings_given(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				select 'document_block',$1 || '#b' || n,'test','v1','v1',
				('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now()
				from generate_series(1,2) n`, artifact); err != nil {
				t.Fatal(err)
			}
			if control {
				if _, err := db.Pool.Exec(ctx, `create or replace function public.meaning_vectors_sync_owner(p_kind text,p_owner text)
					returns void language plpgsql as $$ declare r record; begin
					  for r in select e.kind,e.id from embeddings e where e.kind=p_kind and split_part(e.id,'#',1)=p_owner order by e.id loop
					    update meaning_vectors set author_kind='agent' where kind=r.kind and id=r.id;
					  end loop;
					end $$`); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Pool.Exec(ctx, `drop trigger meaning_vectors_artifact_changed on artifacts;
					create trigger meaning_vectors_artifact_changed after update of created_by on artifacts
					for each row execute function meaning_vectors_owner_changed()`); err != nil {
					t.Fatal(err)
				}
			}
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			owner, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Rollback(context.Background())
			var writerPID, ownerPID int
			if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
				t.Fatal(err)
			}
			if err := owner.QueryRow(ctx, `select pg_backend_pid()`).Scan(&ownerPID); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Exec(ctx, storedVectors("document_block", "0.02", "second", artifact+"#b2")); err != nil {
				t.Fatal(err)
			}
			ownerDone := make(chan error, 1)
			writerDone := make(chan error, 1)
			ownerReceived, writerStarted, writerReceived := false, false, false
			go func() {
				_, err := owner.Exec(ctx, `update artifacts set created_by='{"kind":"agent","id":"session"}' where id=$1::uuid`, artifact)
				ownerDone <- err
			}()
			defer func() {
				if writerStarted && !writerReceived {
					_, _ = db.Pool.Exec(context.Background(), `select pg_cancel_backend($1)`, writerPID)
					<-writerDone
					_ = writer.Rollback(context.Background())
				}
				if !ownerReceived {
					_ = writer.Rollback(context.Background())
					<-ownerDone
				}
			}()
			if !control {
				ownerErr := testwait.Until(t, "queue-only owner update", func() (error, bool) {
					select {
					case err := <-ownerDone:
						ownerReceived = true
						return err, true
					default:
					}
					var blocked bool
					if db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, writerPID, ownerPID).Scan(&blocked) == nil && blocked {
						t.Fatal("queue-only owner update waited on a vector writer")
					}
					return nil, false
				})
				if ownerErr != nil {
					t.Fatal(ownerErr)
				}
				if err := owner.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Exec(ctx, storedVectors("document_block", "0.02", "second", artifact+"#b1")); err != nil {
					t.Fatal(err)
				}
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
					t.Fatal(err)
				}
				return
			}
			testwait.Eventually(t, "unsafe owner sync to wait on the second vector", func() bool {
				var blocked bool
				return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, writerPID, ownerPID).Scan(&blocked) == nil && blocked
			})
			go func() {
				_, err := writer.Exec(ctx, storedVectors("document_block", "0.02", "second", artifact+"#b1"))
				writerDone <- err
			}()
			writerStarted = true
			ownerErr := testwait.Receive(t, "unsafe owner update to finish", ownerDone)
			ownerReceived = true
			if ownerErr == nil {
				if err := owner.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				_ = owner.Rollback(context.Background())
			}
			writeErr := testwait.Receive(t, "second embedding update", writerDone)
			writerReceived = true
			ownerDeadlocked := ReadSQLState(ownerErr).Is(pgerrcode.DeadlockDetected)
			writerDeadlocked := ReadSQLState(writeErr).Is(pgerrcode.DeadlockDetected)
			if !ownerDeadlocked && !writerDeadlocked {
				t.Fatalf("control did not deadlock: owner=%v writer=%v", ownerErr, writeErr)
			}
		})
	}
}

func TestMeaningVectorRepairDoesNotDeadlockMultiWindowWriter(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const artifact = "22222222-2222-4222-8222-222222222222"
	if _, err := db.Pool.Exec(ctx, `insert into artifacts(id,project_key,slug,name,kind,created_by)
		values ($1::uuid,'LABL','doc','Document','doc','{"kind":"user","id":"alice"}')`, artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into embeddings_given(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		select 'document_block',$1 || '#b' || n,'test','v1','v1',
		('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now()
		from generate_series(1,2) n`, artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from meaning_vectors_owner_repairs`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		values('document_block',$1,clock_timestamp()-interval '1 minute')`, artifact); err != nil {
		t.Fatal(err)
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if _, err := writer.Exec(ctx, storedVectors("document_block", "0.02", "second", artifact+"#b2")); err != nil {
		t.Fatal(err)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 0 {
		t.Fatalf("busy owner: repaired=%d error=%v", n, err)
	}
	if _, err := writer.Exec(ctx, storedVectors("document_block", "0.02", "second", artifact+"#b1")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 1 {
		t.Fatalf("released owner: repaired=%d error=%v", n, err)
	}
	var mismatches int
	if err := db.Pool.QueryRow(ctx, `select count(*) from embeddings e left join meaning_vectors v on v.kind=e.kind and v.id=e.id
		where e.kind='document_block' and split_part(e.id,'#',1)=$1 and (v.model,v.embedding,e.model) is distinct from
		('second', ('[' || array_to_string(array_fill(0.02::real,array[1536]),',') || ']')::halfvec(1536), 'second')`, artifact).Scan(&mismatches); err != nil || mismatches != 0 {
		t.Fatalf("repaired source mismatches=%d error=%v", mismatches, err)
	}
}

// A store has the row of its text before it asks for the owner's key, and a repair has the key before it comes to the
// row. So the repair copies without the row, and the store writes its vector over the copy. The control waits for the
// row.
func TestARepairPassesAWindowThatAStoreHolds(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "the row not asked for", true: "control: the row awaited"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			const artifact = "22222222-2222-4222-8222-222222222222"
			const window = artifact + "#b1"
			execFixture(t, ctx, db, "make the document", `insert into artifacts(id,project_key,slug,name,kind,created_by)
				values ($1::uuid,'LABL','doc','Document','doc','{"kind":"user","id":"alice"}')`, artifact)
			execFixture(t, ctx, db, "embed its window", `insert into embeddings_given(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('document_block',$1,'test','v1','v1',`+readableCopiesVector+`,'first',now())`, window)
			if control {
				var definition string
				if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_owner_copy(text,text,text)'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				const start = "\nbegin\n"
				if strings.Count(definition, start) != 1 {
					t.Fatalf("meaning_vectors_owner_copy does not begin once:\n%s", definition)
				}
				execFixture(t, ctx, db, "wait for the row", strings.Replace(definition, start, start+"perform from public.embeddings where kind = p_kind and id = p_id for update;\n", 1))
			}
			repair, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer repair.Rollback(context.Background())
			if _, err := repair.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('meaning_vectors:document_block/' || $1::text, 0))`, artifact); err != nil {
				t.Fatal(err)
			}
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			stored := make(chan error, 1)
			go func() {
				_, err := writer.Exec(ctx, storedVectors("document_block", "0.02", "second", window))
				stored <- err
			}()
			if err, early := awaitBlockedBy(t, db, BackendPID(repair), BackendPID(writer), stored); early {
				t.Fatalf("the store ended with %v before it waited for the key", err)
			}
			_, repairErr := repair.Exec(ctx, `select meaning_vectors_owner_copy('document_block', $1, $2)`, artifact, window)
			if control {
				_ = repair.Rollback(ctx)
				storeErr := testwait.Receive(t, "the store once the repair ended", stored)
				if !ReadSQLState(repairErr).Is(pgerrcode.DeadlockDetected) && !ReadSQLState(storeErr).Is(pgerrcode.DeadlockDetected) {
					t.Fatalf("control did not deadlock: repair=%v store=%v", repairErr, storeErr)
				}
				return
			}
			if repairErr != nil {
				t.Fatal(repairErr)
			}
			if err := repair.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the store once the repair committed", stored); err != nil {
				t.Fatal(err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireSwitchText(t, db.Pool, "the window's vector", "LABL second 0.02", vectorsThatStand, "document_block", window)
		})
	}
}
