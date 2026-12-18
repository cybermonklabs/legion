package store

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A statement can read the old owner before it has assigned a transaction ID.
func TestMeaningVectorRepairWaitsForSnapshotBeforeCopyGetsXID(t *testing.T) {
	t.Parallel()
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
			// A DO block, not a function the test creates: the store classes a call of a function no
			// migration defines as a Read, so the transaction would record no write for the copy's
			// insert. Its statements each take a snapshot of their own, as a volatile function's do.
			copyOldProject := fmt.Sprintf(`do $$
				declare old_project text;
				begin
				 select project_key into old_project from public.issues where key='LABL-1';
				 perform pg_advisory_lock(%[1]d);
				 perform pg_advisory_unlock(%[1]d);
				 insert into public.meaning_vectors(project_key,kind,id,owner_id,author_kind,model,embedding)
				 select old_project,'issue','LABL-1','LABL-1','user',model,embedding::halfvec(1536)
				 from public.embeddings where kind='issue' and id='LABL-1'
				 on conflict(project_key,kind,id) do nothing;
				end $$`, gate)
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
			go func() { _, err := writer.Exec(ctx, copyOldProject); written <- err }()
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
				// The XID rule weighed over the transactions of the test's own database: has every
				// transaction of it whose xid is at or below the marker ended? The copy, blocked with
				// no xid, is not among them, which is the rule's blind spot this control shows. It
				// was the server's snapshot horizon, pg_snapshot_xmin(pg_current_snapshot()), which
				// every transaction of every database on the server holds back, so on a test server
				// other suites share - a dev box's - any transaction of another database older than
				// the marker kept the rule from deeming anything drained, and the control failed
				// whatever the rule's blind spot
				// (TestMeaningVectorRepairWaitsForSnapshotBeforeCopyGetsXIDsControlIgnoresOtherDatabases).
				var eligible bool
				if err := db.Pool.QueryRow(ctx, xidRuleDrainedInThisDatabase, marker).Scan(&eligible); err != nil || !eligible {
					t.Fatalf("xid-rule control did not falsely deem the copy drained: eligible=%t error=%v", eligible, err)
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

// xidRuleDrainedInThisDatabase is the XID rule a repair could have used, weighed over the
// transactions of the querying database alone: true when no other backend of that database holds
// an xid at or below $1, an xid8 marker as text (pg_current_xact_id). An xid is ordered against the
// marker by its age, the distance back from the server's next xid, which orders the 32-bit xids
// still in use however the epoch stands: an older xid has the greater age.
const xidRuleDrainedInThisDatabase = `select not exists (
	select 1 from pg_stat_activity
	where datid = (select oid from pg_database where datname = current_database())
	  and pid <> pg_backend_pid() and backend_xid is not null
	  and age(backend_xid) >= age($1::xid8::xid))`

// The XID-rule control weighs the test database's own transactions: a transaction of another
// database on the same server, holding an xid older than the marker, leaves its answer drained,
// while the server-wide snapshot horizon the control read before stays at or below that xid and so
// answers not drained, which is how the control failed on main at 300d9b4d on a dev box whose test
// server other suites share. A transaction of the test's own database holding such an xid still
// makes the rule answer not drained, the case it exists to see.
func TestMeaningVectorRepairWaitsForSnapshotBeforeCopyGetsXIDsControlIgnoresOtherDatabases(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	other := openLabelTestStore(t)
	held := func(t *testing.T, store *Store) func() {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// The rollback is registered before anything else can fail with the transaction open: a
		// pool closed while it stands waits for it, and the test's own deadline would be the first
		// thing to end that wait.
		rollback := sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
		t.Cleanup(rollback)
		if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
			t.Fatal(err)
		}
		return rollback
	}
	// rules answers, for a marker taken after the held transaction began, whether the rule weighed
	// over this database deems it drained and whether the server-wide horizon has passed it.
	rules := func(t *testing.T) (thisDatabase, serverWide bool) {
		t.Helper()
		var marker string
		if err := db.Pool.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&marker); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, xidRuleDrainedInThisDatabase, marker).Scan(&thisDatabase); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot()) > $1::xid8`, marker).Scan(&serverWide); err != nil {
			t.Fatal(err)
		}
		return thisDatabase, serverWide
	}

	release := held(t, other)
	thisDatabase, serverWide := rules(t)
	release()
	if !thisDatabase {
		t.Error("a transaction of another database kept the rule weighed over this database from deeming it drained")
	}
	if serverWide {
		t.Error("control: the server-wide horizon passed a marker while another database held an older xid; this test cannot tell the two rules apart")
	}

	release = held(t, db)
	defer release()
	if thisDatabase, _ := rules(t); thisDatabase {
		t.Error("a transaction of the test's own database holding an older xid still read as drained")
	}
	release()

	// A transaction of this database that took its xid after the marker: the rule reads drained,
	// since it weighs an xid against the marker by age and that one is newer. A rule that waited
	// for every xid of the database, with no comparison, would read not drained here.
	var marker string
	if err := db.Pool.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&marker); err != nil {
		t.Fatal(err)
	}
	defer held(t, db)()
	var drained bool
	if err := db.Pool.QueryRow(ctx, xidRuleDrainedInThisDatabase, marker).Scan(&drained); err != nil {
		t.Fatal(err)
	}
	if !drained {
		t.Error("a transaction of this database that took its xid after the marker read as not drained")
	}
}
