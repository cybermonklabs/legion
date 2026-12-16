package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A statement can read the old owner before it has assigned a transaction ID.
func TestMeaningVectorRepairWaitsForSnapshotBeforeCopyGetsXID(t *testing.T) {
	// Not parallel: the XID-rule control reads the cluster-wide transaction horizon.
	for _, xidControl := range []bool{false, true} {
		t.Run(map[bool]string{false: "seen_at barrier", true: "xid-rule control"}[xidControl], func(t *testing.T) {
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			if _, err := db.Pool.Exec(ctx, `insert into projects(key,name,default_assignee) values ('MVTO','Destination','alice@example.test');
				insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'test',now())`); err != nil {
				t.Fatal(err)
			}
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			// Attaching the seeded vector queues a repair. Clear that setup entry before
			// staging the move, so this test measures the move's own repair.
			tag, err := db.Pool.Exec(ctx, `delete from meaning_vectors_owner_repairs where kind='issue' and owner_id='LABL-1'`)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("remove the attach's setup repair: rows=%d error=%v", tag.RowsAffected(), err)
			}
			blocker, err := db.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Release()
			const gate = 672253571
			if _, err := blocker.Exec(ctx, `select pg_advisory_lock($1)`, gate); err != nil {
				t.Fatal(err)
			}
			defer blocker.Exec(context.Background(), `select pg_advisory_unlock($1)`, gate)
			if _, err := db.Pool.Exec(ctx, `create function public.test_copy_old_project(p_gate bigint) returns void language plpgsql as $$
				declare old_project text;
				begin
				 select project_key into old_project from public.issues where key='LABL-1';
				 perform pg_advisory_lock(p_gate);
				 perform pg_advisory_unlock(p_gate);
				 insert into public.meaning_vectors(project_key,kind,id,owner_id,author_kind,model,embedding)
				 select old_project,'issue','LABL-1','LABL-1','user',model,embedding::halfvec(1536)
				 from public.embeddings where kind='issue' and id='LABL-1'
				 on conflict(project_key,kind,id) do nothing;
				end $$`); err != nil {
				t.Fatal(err)
			}
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			written := make(chan error, 1)
			started, received := false, false
			defer func() {
				if started && !received {
					_, _ = blocker.Exec(context.Background(), `select pg_advisory_unlock($1)`, gate)
					<-written
				}
				_ = writer.Rollback(context.Background())
			}()
			var writerPID int
			if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
				t.Fatal(err)
			}
			go func() { _, err := writer.Exec(ctx, `select public.test_copy_old_project($1)`, gate); written <- err }()
			started = true
			testwait.Eventually(t, "copy to read the old project and wait before its write", func() bool {
				var blocked bool
				return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, blocker.Conn().PgConn().PID(), writerPID).Scan(&blocked) == nil && blocked
			})
			var assigned bool
			if err := db.Pool.QueryRow(ctx, `select backend_xid is not null from pg_stat_activity where pid=$1`, writerPID).Scan(&assigned); err != nil || assigned {
				t.Fatalf("control: blocked copy already has xid=%t, error=%v", assigned, err)
			}
			if _, err := db.Pool.Exec(ctx, `update issues set project_key='MVTO' where key='LABL-1'`); err != nil {
				t.Fatal(err)
			}
			if err := observeMeaningVectorOwnerRepairs(ctx, db.Pool, 20); err != nil {
				t.Fatal(err)
			}
			var seen bool
			if err := db.Pool.QueryRow(ctx, `select exists(select 1 from meaning_vectors_owner_repairs where kind='issue' and owner_id='LABL-1' and seen_at is not null)`).Scan(&seen); err != nil || !seen {
				t.Fatalf("committed move was not observed: %t %v", seen, err)
			}
			if xidControl {
				var marker string
				if err := db.Pool.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&marker); err != nil {
					t.Fatal(err)
				}
				// The horizon is read over the backends of this test's own database, which it has
				// to itself (openLabelTestStore), as the repair's own read of open transactions
				// is (meaning_vectors_owner_repair.go). The cluster-wide horizon,
				// pg_snapshot_xmin(pg_current_snapshot()), counts every backend of the server, so
				// one transaction of any other database that holds a transaction id keeps it
				// before the marker and fails this control for a reason that has nothing to do
				// with the copy: with one such transaction open in another database of the same
				// server, the cluster-wide reading answers false and this one still answers that
				// nothing of this database holds a transaction id. The copy is blocked with none
				// of its own (the control above), and that is what makes an xid-rule horizon say
				// it has drained while it is still to write its stale row.
				var holding string
				if err := db.Pool.QueryRow(ctx, `select coalesce((select string_agg(distinct backend_xid::text, ',') from pg_stat_activity
					where datid = (select oid from pg_database where datname = current_database())
					  and pid <> pg_backend_pid() and backend_xid is not null), '')`).Scan(&holding); err != nil {
					t.Fatal(err)
				}
				if holding != "" {
					t.Fatalf("xid-rule control did not falsely deem the copy drained: this database holds the open transaction id(s) %s, which an xid-rule horizon would wait for, where the move's marker is %s", holding, marker)
				}
				if _, err := db.Pool.Exec(ctx, `select public.meaning_vectors_repair_owner('issue','LABL-1'); delete from meaning_vectors_owner_repairs where kind='issue' and owner_id='LABL-1'`); err != nil {
					t.Fatal(err)
				}
			} else {
				if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 0 {
					t.Fatalf("old snapshot should delay repair: processed=%d error=%v", n, err)
				}
			}
			if _, err := blocker.Exec(ctx, `select pg_advisory_unlock($1)`, gate); err != nil {
				t.Fatal(err)
			}
			writeErr := testwait.Receive(t, "old-snapshot copy to write", written)
			received = true
			if writeErr != nil {
				t.Fatal(writeErr)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var rawOld, safeOld int
			if err := db.Pool.QueryRow(ctx, `select count(*),count(*) filter(where `+ownerInPartition+`) from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-1'`).Scan(&rawOld, &safeOld); err != nil {
				t.Fatal(err)
			}
			if rawOld != 1 || safeOld != 0 {
				t.Fatalf("stale copy: raw=%d checked=%d; want 1,0", rawOld, safeOld)
			}
			if xidControl {
				if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 0 {
					t.Fatalf("control unexpectedly repaired after dropping its queue: %d %v", n, err)
				}
				return
			}
			if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 1 {
				t.Fatalf("released snapshot repair: processed=%d error=%v", n, err)
			}
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-1'`).Scan(&rawOld); err != nil || rawOld != 0 {
				t.Fatalf("old row after repair=%d error=%v", rawOld, err)
			}
		})
	}
}
