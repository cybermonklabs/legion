package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A multi-window embed transaction can take rows in the opposite order to an owner sync.
func TestMeaningVectorOwnerSyncDoesNotDeadlockMultiWindowWriter(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "queue only", true: "inline vector writes control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			const artifact = "11111111-1111-4111-8111-111111111111"
			if _, err := db.Pool.Exec(ctx, `insert into projects(key,name,default_assignee) values ('MVTO','Destination','alice@example.test')`); err != nil {
				t.Fatal(err)
			}
			attachMeaningVectorPartitions(t, db)
			if _, err := db.Pool.Exec(ctx, `insert into artifacts(id,project_key,slug,name,kind,created_by)
				values ($1::uuid,'LABL','doc','Document','doc','{"kind":"user","id":"alice"}')`, artifact); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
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
			if _, err := writer.Exec(ctx, `update embeddings set model='second' where kind='document_block' and id=$1`, artifact+"#b2"); err != nil {
				t.Fatal(err)
			}
			ownerDone := make(chan error, 1)
			writerDone := make(chan error, 1)
			ownerReceived, writerStarted, writerReceived := false, false, false
			go func() {
				_, err := owner.Exec(ctx, `update artifacts set project_key='MVTO', created_by='{"kind":"agent","id":"session"}' where id=$1::uuid`, artifact)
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
				if _, err := writer.Exec(ctx, `update embeddings set model='second' where kind='document_block' and id=$1`, artifact+"#b1"); err != nil {
					t.Fatal(err)
				}
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil {
					t.Fatal(err)
				}
				return
			}
			testwait.Eventually(t, "unsafe owner sync to wait on the second vector", func() bool {
				var blocked bool
				return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, writerPID, ownerPID).Scan(&blocked) == nil && blocked
			})
			go func() {
				_, err := writer.Exec(ctx, `update embeddings set model='second' where kind='document_block' and id=$1`, artifact+"#b1")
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
			var ownerPG, writerPG *pgconn.PgError
			ownerDeadlocked := errors.As(ownerErr, &ownerPG) && ownerPG.Code == "40P01"
			writerDeadlocked := errors.As(writeErr, &writerPG) && writerPG.Code == "40P01"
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
	if _, err := db.Pool.Exec(ctx, `insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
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
	if _, err := writer.Exec(ctx, `update embeddings set model='second' where kind='document_block' and id=$1`, artifact+"#b2"); err != nil {
		t.Fatal(err)
	}
	var writerPID int
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	probe, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback(context.Background())
	var probePID int
	if err := probe.QueryRow(ctx, `select pg_backend_pid()`).Scan(&probePID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := probe.Exec(ctx, `select meaning_vectors_repair_owner('document_block',$1)`, artifact)
		result <- err
	}()
	received := false
	defer func() {
		if !received {
			_ = writer.Rollback(context.Background())
			<-result
		}
	}()
	var probeErr error
	testwait.Eventually(t, "repair to refuse the locked source without waiting", func() bool {
		select {
		case probeErr = <-result:
			received = true
			return true
		default:
		}
		var blocked bool
		if db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, writerPID, probePID).Scan(&blocked) == nil && blocked {
			t.Fatal("repair waited for the writer instead of refusing its locked source")
		}
		return false
	})
	var pgErr *pgconn.PgError
	if !errors.As(probeErr, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("locked-source control returned %v, want 55P03", probeErr)
	}
	if err := probe.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 0 {
		t.Fatalf("busy owner: repaired=%d error=%v", n, err)
	}
	if _, err := writer.Exec(ctx, `update embeddings set model='second' where kind='document_block' and id=$1`, artifact+"#b1"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 1 {
		t.Fatalf("released owner: repaired=%d error=%v", n, err)
	}
	var mismatches int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors v join embeddings e on e.kind=v.kind and e.id=v.id
		where v.kind='document_block' and v.owner_id=$1 and (v.model,v.embedding) is distinct from (e.model,e.embedding::halfvec(1536))`, artifact).Scan(&mismatches); err != nil || mismatches != 0 {
		t.Fatalf("repaired source mismatches=%d error=%v", mismatches, err)
	}
}
