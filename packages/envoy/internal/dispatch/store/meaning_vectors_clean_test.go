package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
)

// labelGraph gives LABL's issue a vector, makes LABL's partition and builds its graph, runs hold
// (where it is not nil), then deletes the issue's copy and marks the partition dirty in one
// transaction, as a hiding write's repair does, so the partition holds one dead row and a dirty row
// whose xid is the delete's. It answers the partition as a search reads it.
func labelGraph(t *testing.T, db *Store, hold func()) MeaningVectorIndex {
	t.Helper()
	ctx := context.Background()
	execFixture(t, ctx, db, "embed the issue", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'text', 'h', 'h', ('[1,' || array_to_string(array_fill(0::real, array[1535]), ',') || ']')::vector, 'model', now())`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "forget the dirty rows the migration and the fixture wrote", `delete from meaning_vectors_dirty`)
	if hold != nil {
		hold()
	}
	execFixture(t, ctx, db, "delete the issue's copy and mark its partition", `with gone as (
		  delete from meaning_vectors where project_key = 'LABL' returning project_key
		)
		insert into meaning_vectors_dirty (project_key) select distinct project_key from gone`)
	// A backend reports its counts to the statistics within a second of going idle.
	for deadline := time.Now().Add(10 * time.Second); deadRows(t, db) == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the statistics never counted the deleted copy as a dead row, so no check here can see a VACUUM")
		}
	}
	return labelIndex(t, db)
}

// labelIndex is LABL's partition as a search reads it.
func labelIndex(t *testing.T, db *Store) MeaningVectorIndex {
	t.Helper()
	read, err := ReadMeaningVectorIndexes(context.Background(), db.Pool, []string{"LABL"})
	if err != nil || len(read) != 1 {
		t.Fatalf("read LABL's graph: %v, %v", read, err)
	}
	return read[0]
}

// deadRows is the dead rows the statistics count in LABL's partition, read in a fresh snapshot of
// them.
func deadRows(t *testing.T, db *Store) int64 {
	t.Helper()
	var dead int64
	if err := pgx.BeginFunc(context.Background(), db.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `select pg_stat_get_dead_tuples('meaning_vectors_p_labl'::regclass)`).Scan(&dead)
	}); err != nil {
		t.Fatal(err)
	}
	return dead
}

// snapshotOf opens a repeatable-read transaction on conn and takes its snapshot, which then keeps
// VACUUM from removing every row deleted after it.
func snapshotOf(t *testing.T, conn *pgx.Conn) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("take the snapshot: %v", err)
	}
	return tx
}

// otherLogin connects to db's database as a login of its own, which the test makes and drops: a
// role with no privilege beyond connecting, as production's read-only login is to the dispatch
// login.
func otherLogin(t *testing.T, db *Store) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	role := "meaning_other_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	execFixture(t, ctx, db, "make another login", fmt.Sprintf(`create role %s login password 'other'`, role))
	config := db.Pool.Config().ConnConfig.Copy()
	config.User, config.Password = role, "other"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect as %s: %v", role, err)
	}
	t.Cleanup(func() {
		_ = conn.Close(context.Background())
		_, _ = db.Pool.Exec(context.Background(), fmt.Sprintf(`drop role if exists %s`, role))
	})
	return conn
}

// TestACleanAcceptsAPartitionOnlyOnceVacuumRemovedItsCopies holds CleanMeaningVectorPartition to
// what VACUUM did: with a repeatable-read snapshot open since before the copy was deleted, of the
// dispatch login or of another login (production's read-only login, a standby's
// hot_standby_feedback), VACUUM cannot remove the copy, and the clean answers
// MeaningVectorCleanHeld with a removable cutoff that is not past the dirty row's xid, while the
// partition keeps its dead row. Once the snapshot ends, the same call answers MeaningVectorCleaned
// and the dead row is gone, which is the control that the check can pass.
func TestACleanAcceptsAPartitionOnlyOnceVacuumRemovedItsCopies(t *testing.T) {
	t.Parallel()
	for _, login := range []string{"the dispatch login", "another login"} {
		t.Run(login, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			var conn *pgx.Conn
			if login == "another login" {
				conn = otherLogin(t, db)
			} else {
				pooled, err := db.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(pooled.Release)
				conn = pooled.Conn()
			}
			var old pgx.Tx
			index := labelGraph(t, db, func() { old = snapshotOf(t, conn) })
			defer func() { _ = old.Rollback(ctx) }()
			if index.Resident || len(index.Dirty) != 1 || index.DirtyThrough == 0 {
				t.Fatalf("after the delete LABL reads resident %t, dirty rows %v through xid %d; want one dirty row", index.Resident, index.Dirty, index.DirtyThrough)
			}
			clean, err := db.CleanMeaningVectorPartition(ctx, index, MeaningVectorCleanWait)
			if err != nil || clean.Outcome != MeaningVectorCleanHeld || clean.Cutoff > index.DirtyThrough {
				t.Fatalf("with %s's snapshot open the clean answered %+v, %v; want MeaningVectorCleanHeld with a cutoff no newer than xid %d", login, clean, err, index.DirtyThrough)
			}
			if dead := deadRows(t, db); dead == 0 {
				t.Errorf("with %s's snapshot open the partition counts no dead row", login)
			}
			if err := old.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			clean, err = db.CleanMeaningVectorPartition(ctx, index, MeaningVectorCleanWait)
			if err != nil || clean.Outcome != MeaningVectorCleaned || clean.Cutoff <= index.DirtyThrough {
				t.Fatalf("control: once the snapshot ended the clean answered %+v, %v; want MeaningVectorCleaned past xid %d", clean, err, index.DirtyThrough)
			}
			if dead := deadRows(t, db); dead != 0 {
				t.Errorf("control: after the clean the partition counts %d dead rows, want none", dead)
			}
		})
	}
}

// TestACleanLeavesAPartitionAnotherProcessIsCleaning holds CleanMeaningVectorPartition to the
// advisory lock a process holds on a partition while it cleans it: with that lock held on another
// connection, the call answers MeaningVectorCleanBusy and runs no VACUUM. The control is the same
// call once the lock is released, which VACUUMs.
func TestACleanLeavesAPartitionAnotherProcessIsCleaning(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	index := labelGraph(t, db, nil)
	other, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	if _, err := other.Exec(ctx, `select pg_advisory_lock($1, $2::oid::int)`, meaningVectorCleanLock, int64(index.Graph.PartitionOID)); err != nil {
		t.Fatalf("take the partition's clean lock: %v", err)
	}
	clean, err := db.CleanMeaningVectorPartition(ctx, index, MeaningVectorCleanWait)
	if err != nil || clean.Outcome != MeaningVectorCleanBusy {
		t.Fatalf("with the partition's clean lock held elsewhere the clean answered %+v, %v; want MeaningVectorCleanBusy", clean, err)
	}
	if dead := deadRows(t, db); dead == 0 {
		t.Errorf("with the lock held elsewhere the partition counts no dead row, so a VACUUM ran")
	}
	if _, err := other.Exec(ctx, `select pg_advisory_unlock($1, $2::oid::int)`, meaningVectorCleanLock, int64(index.Graph.PartitionOID)); err != nil {
		t.Fatal(err)
	}
	clean, err = db.CleanMeaningVectorPartition(ctx, index, MeaningVectorCleanWait)
	if err != nil || clean.Outcome != MeaningVectorCleaned {
		t.Fatalf("control: once the lock was released the clean answered %+v, %v; want MeaningVectorCleaned", clean, err)
	}
	if dead := deadRows(t, db); dead != 0 {
		t.Errorf("control: after the clean the partition counts %d dead rows, want none", dead)
	}
}

// TestACleanHoldsNoConnectionOutsideItsPool holds CleanMeaningVectorPartition to a connection of
// the shared pool, so a clean adds none to ConnectionsPerProcess however long its VACUUM runs. The
// store's pool has two connections, the test holds one, and another login holds LABL's partition
// against VACUUM, so the clean's partition VACUUM waits. While it waits, the pool has nothing to
// lend (an acquire bounded at 500 ms fails), and pg_stat_activity, read on a connection of the
// test's own, lists two of the store's connections. Once the lock is released the clean answers
// MeaningVectorCleaned, which it can read only from its connection's notices; no session named for
// the pass is left in the database, so the clean's connection did not go back to the pool with its
// name; and the pool lends a connection again: the control that the clean worked on the connection
// it took.
func TestACleanHoldsNoConnectionOutsideItsPool(t *testing.T) {
	t.Parallel()
	const budget = 2
	db := seedLabelProject(t, openTestStoreWithPool(t, poolOf(budget)))
	ctx := context.Background()
	index := labelGraph(t, db, nil)
	other := otherLogin(t, db)
	execFixture(t, ctx, db, "let the other login lock LABL's partition", `grant all on meaning_vectors_p_labl to `+other.Config().User)
	blocker, err := other.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err := blocker.Exec(ctx, `lock table meaning_vectors_p_labl in share update exclusive mode`); err != nil {
		t.Fatalf("hold LABL's partition against VACUUM: %v", err)
	}
	own := db.Pool.Config().ConnConfig
	own.RuntimeParams["application_name"] = testOwnConnections
	reader, err := pgx.ConnectConfig(ctx, own)
	if err != nil {
		t.Fatalf("connect a connection of the test's own: %v", err)
	}
	defer func() { _ = reader.Close(context.Background()) }()
	listed := func() int {
		t.Helper()
		var n int
		if err := reader.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and backend_type = 'client backend' and usename = current_user and application_name <> $1`,
			testOwnConnections).Scan(&n); err != nil {
			t.Fatalf("count the store's connections: %v", err)
		}
		return n
	}
	held, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	type outcome struct {
		clean MeaningVectorClean
		err   error
	}
	cleaned := make(chan outcome, 1)
	go func() {
		clean, err := db.CleanMeaningVectorPartition(ctx, index, MeaningVectorCleanWait)
		cleaned <- outcome{clean, err}
	}()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var waiting int
		if err := reader.QueryRow(ctx, `select count(*) from pg_stat_activity
			where application_name = $1 and `+lockwaittest.WaitingOn("relation")+` and query ilike 'vacuum%meaning_vectors_p_labl%'`,
			MeaningVectorPassApplicationName).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the clean's VACUUM of LABL's partition never waited on the other login's lock")
		}
	}
	bounded, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	extra, err := db.Pool.Acquire(bounded)
	cancel()
	if err == nil {
		t.Errorf("while the clean's VACUUM waited, the pool lent a connection beside the test's, and pg_stat_activity listed %d of the store's connections: the clean holds one outside the pool", listed())
		extra.Release()
	} else if n := listed(); n != budget {
		t.Errorf("while the clean's VACUUM waited, pg_stat_activity listed %d of the store's connections, want the pool's %d", n, budget)
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-cleaned; got.err != nil || got.clean.Outcome != MeaningVectorCleaned {
		t.Fatalf("control: once the lock was released the clean answered %+v, %v; want MeaningVectorCleaned", got.clean, got.err)
	}
	// The clean's connection carries the pass's session name, which the owner repair's wait leaves
	// out, so it must not go back to the pool: once its backend ends, no session of that name is
	// left in the database.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var named int
		if err := reader.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and application_name = $1`, MeaningVectorPassApplicationName).Scan(&named); err != nil {
			t.Fatal(err)
		}
		if named == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the clean %d sessions named %q are left in the database: its connection went back to the pool", named, MeaningVectorPassApplicationName)
		}
	}
	bounded, cancel = context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	again, err := db.Pool.Acquire(bounded)
	if err != nil {
		t.Fatalf("control: after the clean the pool lent no connection: %v", err)
	}
	again.Release()
}

// TestVacuumRemovableCutoffReadsOnlyAReportThatShowsTheCopiesGone holds the reading of VACUUM
// (VERBOSE)'s report, in PostgreSQL 18's words, to the partition's own message: the TOAST table's
// message beside it is not the partition's, and a report that names no cutoff for the partition,
// says dead rows were left on pages VACUUM could not lock, says the wraparound failsafe bypassed
// the index pass, or names no index pass at all reads as no cutoff. The first two cases are the
// controls that a report can be read, with an index pass that ran and one that was not needed.
func TestVacuumRemovableCutoffReadsOnlyAReportThatShowsTheCopiesGone(t *testing.T) {
	t.Parallel()
	partition := `finished vacuuming "dispatch.public.meaning_vectors_p_labl": index scans: 1
pages: 0 removed, 67 remain, 3 scanned (4.48% of total), 0 eagerly scanned
tuples: 100 removed, 2900 remain, 0 are dead but not yet removable
removable cutoff: 7812, which was 2 XIDs old when operation ended
index scan needed: 3 pages from table (4.48% of total) had 100 dead item identifiers removed
system usage: CPU: user: 0.00 s, system: 0.00 s, elapsed: 0.01 s`
	toast := `finished vacuuming "dispatch.pg_toast.pg_toast_19721": index scans: 0
tuples: 0 removed, 12000 remain, 0 are dead but not yet removable
removable cutoff: 9999, which was 0 XIDs old when operation ended`
	missed := strings.Replace(partition, "removable cutoff:", "tuples missed: 4 dead from 1 pages not removed due to cleanup lock contention\nremovable cutoff:", 1)
	for _, tc := range []struct {
		name    string
		reports []string
		cutoff  uint32
		ok      bool
	}{
		{"the partition's report", []string{toast, partition}, 7812, true},
		{"the TOAST table's report alone", []string{toast}, 0, false},
		{"another partition's report", []string{strings.Replace(partition, "meaning_vectors_p_labl", "meaning_vectors_p_lab", 1)}, 0, false},
		{"rows missed on locked pages", []string{missed}, 0, false},
		{"an index pass not needed", []string{strings.Replace(partition, "index scan needed: 3 pages from table (4.48% of total) had 100", "index scan not needed: 0 pages from table (0.00% of total) had 0", 1)}, 7812, true},
		{"the failsafe's bypass", []string{strings.Replace(partition, "index scan needed: 3 pages from table (4.48% of total) had 100 dead item identifiers removed", "index scan bypassed by failsafe: 3 pages from table (4.48% of total) have 100 dead item identifiers", 1)}, 0, false},
		{"no index pass named", []string{strings.Replace(partition, "index scan needed: 3 pages from table (4.48% of total) had 100 dead item identifiers removed\n", "", 1)}, 0, false},
		{"a report in another language", []string{strings.Replace(partition, "removable cutoff", "limite de suppression", 1)}, 0, false},
	} {
		cutoff, ok := vacuumRemovableCutoff(tc.reports, "meaning_vectors_p_labl")
		if cutoff != tc.cutoff || ok != tc.ok {
			t.Errorf("%s: read cutoff %d, %t; want %d, %t", tc.name, cutoff, ok, tc.cutoff, tc.ok)
		}
	}
}

// TestFullTransactionIDWidensAcrossTheEpoch holds the widening of VACUUM's 32-bit cutoff to the
// full id the dirty rows' xids are compared with: in next's epoch, and in the epoch before it
// where next's low 32 bits wrapped past the cutoff.
func TestFullTransactionIDWidensAcrossTheEpoch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		next uint64
		xid  uint32
		want uint64
	}{
		{next: 5<<32 | 1000, xid: 900, want: 5<<32 | 900},
		{next: 5<<32 | 1000, xid: 1000, want: 5<<32 | 1000},
		{next: 5<<32 | 10, xid: 4294967200, want: 4<<32 | 4294967200},
	} {
		if got := fullTransactionID(tc.next, tc.xid); got != tc.want {
			t.Errorf("fullTransactionID(%d, %d) = %d, want %d", tc.next, tc.xid, got, tc.want)
		}
	}
}

// heldByOtherLogin connects as another login, lets it read LABL's partition, and answers its
// repeatable-read transaction, its snapshot taken.
func heldByOtherLogin(t *testing.T, db *Store) pgx.Tx {
	t.Helper()
	other := otherLogin(t, db)
	execFixture(t, context.Background(), db, "let the other login read LABL's partition", `grant select on meaning_vectors_p_labl to `+other.Config().User)
	return snapshotOf(t, other)
}

// repairAll runs the owner repairs until none is queued.
func repairAll(t *testing.T, db *Store) {
	t.Helper()
	ctx := context.Background()
	queued := func() int {
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for deadline := time.Now().Add(2 * time.Minute); queued() != 0; time.Sleep(100 * time.Millisecond) {
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the repairs never finished: %d queued", queued())
		}
	}
}

// cleanHeldThenCleaned holds the clean of LABL, whose deleted copy held's snapshot can still see,
// to MeaningVectorCleanHeld with the dead row left; then, once held ends, to MeaningVectorCleaned
// with no dead row, the control that the clean can pass.
func cleanHeldThenCleaned(t *testing.T, db *Store, held pgx.Tx, seen func() int) {
	t.Helper()
	ctx := context.Background()
	if n := seen(); n != 1 {
		t.Fatalf("the other login's snapshot sees %d copies in LABL, want 1, so this reads nothing", n)
	}
	for deadline := time.Now().Add(10 * time.Second); deadRows(t, db) == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the statistics never counted the deleted copy as a dead row")
		}
	}
	index := labelIndex(t, db)
	if index.RepairsPending {
		t.Fatalf("LABL still waits on a repair: %+v", index)
	}
	clean, err := db.CleanMeaningVectorPartition(ctx, index, MeaningVectorCleanWait)
	if err != nil || clean.Outcome != MeaningVectorCleanHeld {
		t.Errorf("with the other login's snapshot still seeing the deleted copy, LABL (dirty rows %v through xid %d) cleaned to %+v, %v with %d dead rows; want MeaningVectorCleanHeld",
			index.Dirty, index.DirtyThrough, clean, err, deadRows(t, db))
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	clean, err = db.CleanMeaningVectorPartition(ctx, labelIndex(t, db), MeaningVectorCleanWait)
	if err != nil || clean.Outcome != MeaningVectorCleaned || deadRows(t, db) != 0 {
		t.Fatalf("control: once the snapshot ended the clean answered %+v, %v with %d dead rows", clean, err, deadRows(t, db))
	}
}

// TestAReEmbedAfterADeletedMarkKeepsItsPartitionDirtyWhileASnapshotSeesTheCopy holds a pass to
// leaving LABL out of search while a snapshot can still see a copy the embed worker's write deleted
// for a document marked deleted: a document is edited, then marked deleted, which marks LABL dirty
// and queues the repair; another login takes a snapshot; the embed worker writes the edit's new
// vector, and meaning_vectors_sync, finding no readable owner, deletes the copy LABL's label names;
// the repair then deletes nothing. The write committed before the pass's read, so the read's xmax
// is past it, and the clean must leave LABL held while that snapshot can see the copy, and clean it
// once the snapshot ends. Before the reading snapshot's xmax was required, the clean accepted LABL
// with the dead row left, the copy's xmax being newer than LABL's only dirty row.
func TestAReEmbedAfterADeletedMarkKeepsItsPartitionDirtyWhileASnapshotSeesTheCopy(t *testing.T) {
	t.Parallel()
	const document = "60606060-6060-4606-8606-606060606060"
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	exec("seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
	exec("embed the document's window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('document_block', $1 || '#b1', 'text', 'h', 'h', ('[1,' || array_to_string(array_fill(0::real, array[1535]), ',') || ']')::vector, 'model', now())`, document)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	exec("forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
	if label, _ := projectKeyOf(t, db, "document_block", document+"#b1"); label != "LABL" {
		t.Fatalf("the document's window is labelled %q, want LABL", label)
	}
	exec("edit the document's window", `update embeddings set text_snapshot = 'text, edited', content_hash = 'h2' where kind = 'document_block' and id = $1 || '#b1'`, document)
	exec("mark the document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, document)
	held := heldByOtherLogin(t, db)
	defer func() { _ = held.Rollback(ctx) }()
	exec("write the edit's new vector, as the embed worker does", `update embeddings
		set embedding = ('[0,1,' || array_to_string(array_fill(0::real, array[1534]), ',') || ']')::vector, embedded_hash = 'h2', embedded_at = now()
		where kind = 'document_block' and id = $1 || '#b1'`, document)
	var left int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where kind = 'document_block'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after the new vector LABL holds %d copies of the document (error %v), want 0", left, err)
	}
	repairAll(t, db)
	cleanHeldThenCleaned(t, db, held, func() int {
		var n int
		if err := held.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where kind = 'document_block'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	})
}

// TestAStaleCopyDeletedByAnotherWriteKeepsItsPartitionDirty holds a pass to leaving LABL out of
// search while a snapshot can still see a hidden owner's copy the windows' delete trigger deleted:
// LABL-1 moves to OTHR, which marks LABL dirty and queues the repairs; another login takes a
// snapshot; the issue's comment is then soft-deleted with its windows, and the delete trigger
// deletes the comment's copy from LABL, the partition its windows' label names, while the soft
// delete marks only OTHR. The clean must leave LABL held while that snapshot can see the copy: the
// delete committed before the pass's read, so the read's xmax is past it.
func TestAStaleCopyDeletedByAnotherWriteKeepsItsPartitionDirty(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	exec("seed the other project", `insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice@d.example')`)
	var comment string
	if err := db.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('LABL-1', '{"kind":"user","id":"alice"}', 'A remark.') returning id::text`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	exec("take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
	exec("embed the comment's window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('comment_block', 'comment/' || $1 || '#b1', 'text', 'h', 'h', ('[1,' || array_to_string(array_fill(0::real, array[1535]), ',') || ']')::vector, 'model', now())`, comment)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	exec("forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
	if label, _ := projectKeyOf(t, db, "comment_block", "comment/"+comment+"#b1"); label != "LABL" {
		t.Fatalf("the comment's window is labelled %q, want LABL", label)
	}
	exec("move the issue to OTHR", `update issues set project_key = 'OTHR' where key = 'LABL-1'`)
	held := heldByOtherLogin(t, db)
	defer func() { _ = held.Rollback(ctx) }()
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, comment)
		return err
	}); err != nil {
		t.Fatalf("soft-delete the comment with its windows: %v", err)
	}
	repairAll(t, db)
	cleanHeldThenCleaned(t, db, held, func() int {
		var n int
		if err := held.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where kind = 'comment_block'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	})
}

// commentWithAWindow seeds a comment on LABL-1 with one window embedded at a vector whose first
// axis is first, makes LABL's partition and builds its graph, then forgets the dirty rows and repairs
// the fixture wrote. It answers the comment's id and its window's id.
func commentWithAWindow(t *testing.T, db *Store, first string) (comment, window string) {
	t.Helper()
	ctx := context.Background()
	if err := db.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('LABL-1', '{"kind":"user","id":"alice"}', 'A remark.') returning id::text`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	window = "comment/" + comment + "#b1"
	execFixture(t, ctx, db, "take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
	execFixture(t, ctx, db, "embed the comment's window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('comment_block', $1, 'text', 'h', 'h', `+firstAxisVector(first)+`, 'model', now())`, window)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
	return comment, window
}

// firstAxisVector is a 1,536-axis vector literal whose first axis is first and every other axis 0.
func firstAxisVector(first string) string {
	return `('[` + first + `,' || array_to_string(array_fill(0::real, array[1535]), ',') || ']')::vector`
}

// xidOf is the top-level transaction id tx holds, taking one where it holds none.
func xidOf(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var xid string
	if err := tx.QueryRow(context.Background(), `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
		t.Fatal(err)
	}
	return xid
}

// heldWhileThenCleaned holds the clean of LABL, read while inFlight (another login's write
// transaction, xid taken between the hide's and the copy delete's) is open, to
// MeaningVectorCleanHeld; then, once inFlight ends, a fresh read of LABL to MeaningVectorCleaned with
// no dead row, the control that a partition still cleans once the transaction in flight ends.
func heldWhileThenCleaned(t *testing.T, db *Store, inFlight pgx.Tx, xids string) {
	t.Helper()
	ctx := context.Background()
	repairAll(t, db)
	for deadline := time.Now().Add(10 * time.Second); deadRows(t, db) == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the statistics never counted the deleted copy as a dead row")
		}
	}
	index := labelIndex(t, db)
	if index.RepairsPending || len(index.Dirty) == 0 {
		t.Fatalf("LABL reads %+v; want dirty rows and no repair pending", index)
	}
	clean, err := db.CleanMeaningVectorPartition(ctx, index, MeaningVectorCleanWait)
	if err != nil || clean.Outcome != MeaningVectorCleanHeld {
		t.Errorf("with a transaction in flight that took its xid between the hide's and the copy delete's (%s), LABL (dirty rows %v through xid %d, read at xmax %d) cleaned to %+v, %v with %d dead rows; want MeaningVectorCleanHeld",
			xids, index.Dirty, index.DirtyThrough, index.SnapshotXmax, clean, err, deadRows(t, db))
	}
	if err := inFlight.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	clean, err = db.CleanMeaningVectorPartition(ctx, labelIndex(t, db), MeaningVectorCleanWait)
	if err != nil || clean.Outcome != MeaningVectorCleaned || deadRows(t, db) != 0 {
		t.Fatalf("control: once the transaction in flight ended the clean answered %+v, %v with %d dead rows", clean, err, deadRows(t, db))
	}
}

// TestAnOlderHideCommittedAfterANewerReEmbedKeepsItsPartitionHeld holds the clean where xids are
// not taken in commit order. A soft delete H takes its xid first; another login's
// write transaction T takes the next one and stays open; the embed worker's write W replaces the
// comment's copy while H is uncommitted, so the comment is still readable to it and its replacement
// delete writes no dirty row, and commits; H then deletes the windows, marks LABL dirty under its
// own, older xid, and commits. The cutoff T holds is past H, the newest dirty xid, but not past W,
// so W's dead copy stays. The clean must answer held, by the xmax of the snapshot the dirty rows
// were read in, which is past W. The control: once T ends, a fresh read cleans LABL and no dead
// row is left.
func TestAnOlderHideCommittedAfterANewerReEmbedKeepsItsPartitionHeld(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	comment, window := commentWithAWindow(t, db, "1")
	execFixture(t, ctx, db, "edit the comment: its window owes a new vector", `update embeddings set text_snapshot = 'new text', content_hash = 'h2' where kind = 'comment_block' and id = $1`, window)
	hide, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hide.Rollback(ctx) }()
	hideXID := xidOf(t, hide)
	if _, err := hide.Exec(ctx, `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment); err != nil {
		t.Fatal(err)
	}
	inFlight, err := otherLogin(t, db).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inFlight.Rollback(ctx) }()
	inFlightXID := xidOf(t, inFlight)
	var embedXID string
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		embedXID = xidOf(t, tx)
		_, err := tx.Exec(ctx, `update embeddings set embedding = `+firstAxisVector("0.5")+`, embedded_hash = 'h2', embedded_at = now() where kind = 'comment_block' and id = $1`, window)
		return err
	}); err != nil {
		t.Fatalf("the embed worker's write: %v", err)
	}
	if _, err := hide.Exec(ctx, `delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, comment); err != nil {
		t.Fatal(err)
	}
	if err := hide.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// The other login's next statement takes a snapshot after the hide's commit, so it holds its
	// xid and no older snapshot.
	if _, err := inFlight.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	heldWhileThenCleaned(t, db, inFlight, fmt.Sprintf("hide %s, in flight %s, embed write %s", hideXID, inFlightXID, embedXID))
}

// TestAHideCommittedBetweenTheSyncsCheckAndItsDeleteKeepsItsPartitionHeld builds a race
// deterministically: meaning_vectors_sync reads the owner's project in one statement and deletes
// the replaced copy in a later one. The embed worker's write W reads the comment as readable (the
// soft delete H, xid older, is uncommitted), then waits for its replacement delete on a row lock a
// third transaction holds on the copy; H commits, marking LABL dirty under its older xid; the lock
// is released and W deletes the copy, its insert of a new copy now finding the comment hidden, and
// commits with no dirty row. Another login's transaction T, xid between H's and W's, stays open.
// The clean must answer held; without the reading snapshot's xmax it answered cleaned with W's dead
// copy left. The control: once T ends, a fresh read cleans LABL and no dead row is left.
func TestAHideCommittedBetweenTheSyncsCheckAndItsDeleteKeepsItsPartitionHeld(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	comment, window := commentWithAWindow(t, db, "1")
	hide, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hide.Rollback(ctx) }()
	hideXID := xidOf(t, hide)
	if _, err := hide.Exec(ctx, `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment); err != nil {
		t.Fatal(err)
	}
	locker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback(ctx) }()
	var locked int
	if err := locker.QueryRow(ctx, `select count(*) from (select 1 from meaning_vectors_p_labl where kind = 'comment_block' and id = $1 for update) l`, window).Scan(&locked); err != nil || locked != 1 {
		t.Fatalf("lock the comment's copy: %d rows, %v", locked, err)
	}
	inFlight, err := otherLogin(t, db).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inFlight.Rollback(ctx) }()
	inFlightXID := xidOf(t, inFlight)
	embed, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer embed.Release()
	var embedPID int32
	if err := embed.QueryRow(ctx, `select pg_backend_pid()`).Scan(&embedPID); err != nil {
		t.Fatal(err)
	}
	type written struct {
		xid string
		err error
	}
	done := make(chan written, 1)
	go func() {
		var w written
		w.err = pgx.BeginFunc(ctx, embed, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&w.xid); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update embeddings set embedding = `+firstAxisVector("0.5")+`, embedded_at = now() where kind = 'comment_block' and id = $1`, window)
			return err
		})
		done <- w
	}()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select coalesce((select (`+lockwaittest.WaitingOn("transactionid")+` or `+lockwaittest.WaitingOn("tuple")+`)
			and query like 'update embeddings%' from pg_stat_activity where pid = $1), false)`, embedPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the embed write never waited on the copy's row lock, so this reads nothing of the sync's delete")
		}
	}
	if err := hide.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	w := <-done
	if w.err != nil {
		t.Fatalf("the embed worker's write: %v", w.err)
	}
	var left, dirtyByEmbed int
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from meaning_vectors_p_labl where kind = 'comment_block'),
		(select count(*) from meaning_vectors_dirty where xid::text = $1)`, w.xid).Scan(&left, &dirtyByEmbed); err != nil {
		t.Fatal(err)
	}
	if left != 0 || dirtyByEmbed != 0 {
		t.Fatalf("after the embed write LABL holds %d copies of the comment and the write marked %d dirty rows; want 0 and 0, the interleaving N2 names", left, dirtyByEmbed)
	}
	if _, err := inFlight.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	heldWhileThenCleaned(t, db, inFlight, fmt.Sprintf("hide %s, in flight %s, embed write %s", hideXID, inFlightXID, w.xid))
}

// TestACopyDeleteInFlightKeepsItsOwnersRepairUnswept holds why the embeddings triggers that delete a
// hidden owner's copy (meaning_vectors_sync, and the statement triggers of a windows delete and of
// a cleared vector) need to write no dirty row: such a delete runs in a write to the owner's
// embeddings rows, which holds their row locks and the deleted copy's until it commits, so the
// repair the hiding write queued cannot sweep while it is in flight, and a pass, which skips the
// partition until that sweep, reads the dirty rows only after the write has committed, at an xmax
// past it. For each of the three triggers, written as the dispatch login and as another login
// (whose write the repair's wait for older transactions of the dispatch login does not cover, so
// the row locks alone hold the sweep): a comment is soft-deleted, then the write deletes its copy
// and stays open. A repair pass leaves the repair unswept, and the read finds it pending. Once the
// write commits, the repair sweeps, the read's xmax is past the write's xid, and the clean removes
// the deleted copy.
func TestACopyDeleteInFlightKeepsItsOwnersRepairUnswept(t *testing.T) {
	t.Parallel()
	for _, path := range []struct{ name, write string }{
		{"sync", `update embeddings set embedding = ` + firstAxisVector("0.5") + `, embedded_at = now() where kind = 'comment_block' and id = $1`},
		{"delete_stmt", `delete from embeddings where kind = 'comment_block' and id = $1`},
		{"clear_stmt", `update embeddings set embedding = null, model = null where kind = 'comment_block' and id = $1`},
	} {
		for _, login := range []string{"the dispatch login", "another login"} {
			t.Run(path.name+", "+login, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := context.Background()
				comment, window := commentWithAWindow(t, db, "1")
				execFixture(t, ctx, db, "hide the comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment)
				var write pgx.Tx
				var err error
				if login == "another login" {
					other := otherLogin(t, db)
					execFixture(t, ctx, db, "let the other login write", `grant all on all tables in schema public to `+other.Config().User+`; grant all on all sequences in schema public to `+other.Config().User)
					write, err = other.Begin(ctx)
				} else {
					write, err = db.Pool.Begin(ctx)
				}
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = write.Rollback(ctx) }()
				writeXID := xidOf(t, write)
				if _, err := write.Exec(ctx, path.write, window); err != nil {
					t.Fatalf("the write: %v", err)
				}
				var left int
				if err := write.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where owner_id = $1`, comment).Scan(&left); err != nil || left != 0 {
					t.Fatalf("in the write's own view LABL still holds %d copies of the comment (%v), so the write deleted none", left, err)
				}
				if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
					t.Fatal(err)
				}
				if during := labelIndex(t, db); !during.RepairsPending {
					t.Fatalf("while the write (xid %s) is in flight the read finds no repair pending (dirty rows %v): a pass could clean LABL before the write commits", writeXID, during.Dirty)
				}
				if err := write.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				repairAll(t, db)
				for deadline := time.Now().Add(10 * time.Second); deadRows(t, db) == 0; time.Sleep(100 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("the statistics never counted the deleted copy as a dead row")
					}
				}
				after := labelIndex(t, db)
				written, err := strconv.ParseUint(writeXID, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				if after.SnapshotXmax <= written {
					t.Errorf("after the write committed the read's xmax is %d, not past the write's xid %d", after.SnapshotXmax, written)
				}
				clean, err := db.CleanMeaningVectorPartition(ctx, after, MeaningVectorCleanWait)
				if err != nil || clean.Outcome != MeaningVectorCleaned || deadRows(t, db) != 0 {
					t.Fatalf("control: after the write committed and the repair swept, the clean answered %+v, %v with %d dead rows", clean, err, deadRows(t, db))
				}
			})
		}
	}
}

// meaningVectorWritesSQL answers, in the transaction that runs it, how many rows that transaction
// has deleted, updated and inserted in the partitions of meaning_vectors, and inserted in
// meaning_vectors_dirty (pg_stat_get_xact_*, exact and current within the transaction).
const meaningVectorWritesSQL = `select coalesce(sum(pg_stat_get_xact_tuples_deleted(h.inhrelid) + pg_stat_get_xact_tuples_updated(h.inhrelid)), 0)::bigint,
	       coalesce(sum(pg_stat_get_xact_tuples_inserted(h.inhrelid)), 0)::bigint,
	       pg_stat_get_xact_tuples_inserted('public.meaning_vectors_dirty'::regclass)
	  from pg_inherits h where h.inhparent = 'public.meaning_vectors'::regclass`

// TestAWriteAfterTheSweepDeletesNoCopyOfAHiddenOwner holds why a copy delete outside the repair needs
// no dirty row once the hiding write's repair has swept, the case the five dirty-row inserts of an
// earlier round covered: H soft-deletes a comment and queues its repair, the repair sweeps the
// comment's copy out of LABL, and a pass cleans LABL, which a search then walks. Then, while
// another login holds a snapshot taken before it, a write W to the comment's window runs: a
// re-embed through meaning_vectors_sync, the windows' delete (meaning_vectors_embedding_delete_stmt)
// or the vector's clear (meaning_vectors_embedding_clear_stmt). No partition holds a copy of the
// comment after the sweep, in the other login's snapshot or in W's view; W deletes, replaces and
// inserts no copy, in any partition, and writes no dirty row; and after W commits LABL is still
// clean. So W leaves no dead graph entry for that snapshot to keep, and nothing to mark. The test
// fails where a copy of the hidden owner survives the sweep or W writes one. The control, before H:
// a re-embed of the readable comment through the same sync replaces its copy, and the counters W
// reads count that write.
func TestAWriteAfterTheSweepDeletesNoCopyOfAHiddenOwner(t *testing.T) {
	t.Parallel()
	for _, path := range []struct{ name, write string }{
		{"sync", `update embeddings set embedding = ` + firstAxisVector("0.5") + `, embedded_at = now() where kind = 'comment_block' and id = $1`},
		{"delete_stmt", `delete from embeddings where kind = 'comment_block' and id = $1`},
		{"clear_stmt", `update embeddings set embedding = null, model = null where kind = 'comment_block' and id = $1`},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			comment, window := commentWithAWindow(t, db, "1")
			copies := func(q interface {
				QueryRow(context.Context, string, ...any) pgx.Row
			}) int {
				t.Helper()
				var n int
				if err := q.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'comment_block' and owner_id = $1`, comment).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			// writes runs statement in a transaction and answers what it wrote to the partitions and
			// to meaning_vectors_dirty, with the comment's copies in its own view, then commits.
			writes := func(statement string) (changed, inserted, dirty int64, seen int) {
				t.Helper()
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.Exec(ctx, statement, window); err != nil {
					t.Fatalf("the write: %v", err)
				}
				if err := tx.QueryRow(ctx, meaningVectorWritesSQL).Scan(&changed, &inserted, &dirty); err != nil {
					t.Fatal(err)
				}
				seen = copies(tx)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				return changed, inserted, dirty, seen
			}
			if changed, inserted, _, seen := writes(`update embeddings set embedding = ` + firstAxisVector("0.9") + `, embedded_at = now() where kind = 'comment_block' and id = $1`); changed+inserted == 0 || seen != 1 {
				t.Fatalf("control: a re-embed of the readable comment changed %d and inserted %d copies and left %d in its view; want its copy replaced", changed, inserted, seen)
			}
			execFixture(t, ctx, db, "hide the comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment)
			repairAll(t, db)
			if n := copies(db.Pool); n != 0 {
				t.Fatalf("after the hide's repair %d copies of the comment survive the sweep", n)
			}
			for deadline := time.Now().Add(10 * time.Second); deadRows(t, db) == 0; time.Sleep(100 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the statistics never counted the swept copy as a dead row")
				}
			}
			index := labelIndex(t, db)
			if clean, err := db.CleanMeaningVectorPartition(ctx, index, MeaningVectorCleanWait); err != nil || clean.Outcome != MeaningVectorCleaned {
				t.Fatalf("the clean after the sweep answered %+v, %v; want MeaningVectorCleaned", clean, err)
			}
			if err := db.ForgetMeaningVectorDirtyRows(ctx, index); err != nil {
				t.Fatal(err)
			}
			if after := labelIndex(t, db); len(after.Dirty) != 0 {
				t.Fatalf("after the pass LABL reads dirty rows %v, so no search walks it", after.Dirty)
			}
			other := otherLogin(t, db)
			execFixture(t, ctx, db, "let the other login read", `grant select on all tables in schema public to `+other.Config().User)
			held := snapshotOf(t, other)
			defer func() { _ = held.Rollback(ctx) }()
			if n := copies(held); n != 0 {
				t.Fatalf("the other login's snapshot from before the write sees %d copies of the comment", n)
			}
			changed, inserted, dirty, seen := writes(path.write)
			if changed != 0 || inserted != 0 || dirty != 0 || seen != 0 {
				t.Errorf("the write after the sweep deleted or replaced %d copies, inserted %d and %d dirty rows, and left %d copies of the hidden comment in its view; want none of each",
					changed, inserted, dirty, seen)
			}
			if n := copies(db.Pool); n != 0 {
				t.Errorf("after the write %d copies of the hidden comment stand", n)
			}
			if after := labelIndex(t, db); len(after.Dirty) != 0 || after.RepairsPending {
				t.Errorf("after the write LABL reads dirty rows %v and a repair pending %t; want it still clean", after.Dirty, after.RepairsPending)
			}
		})
	}
}

// TestThePassesOwnSessionsHoldNoRepair holds the owner repair's wait for older transactions of the
// dispatch login to leaving out the prewarm pass's own sessions (MeaningVectorPassApplicationName):
// LABL is dirty, and its clean (CleanMeaningVectorPartition) reaches the partition's VACUUM, which
// waits on a lock another login holds, so the VACUUM's backend stays in its transaction of the
// dispatch login. A repair queued and observed while it waits is claimed and done. The control, in
// the same run: an ordinary transaction of the dispatch login, older than a second repair's
// observation, still holds that repair until it ends.
func TestThePassesOwnSessionsHoldNoRepair(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	comment, _ := commentWithAWindow(t, db, "1")
	execFixture(t, ctx, db, "mark LABL dirty", `insert into meaning_vectors_dirty (project_key) values ('LABL')`)
	other := otherLogin(t, db)
	execFixture(t, ctx, db, "let the other login lock LABL's partition", `grant all on all tables in schema public to `+other.Config().User)
	blocker, err := other.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err := blocker.Exec(ctx, `lock table meaning_vectors_p_labl in share update exclusive mode`); err != nil {
		t.Fatalf("hold LABL's partition against VACUUM: %v", err)
	}
	type outcome struct {
		clean MeaningVectorClean
		err   error
	}
	cleaned := make(chan outcome, 1)
	index := labelIndex(t, db)
	go func() {
		clean, err := db.CleanMeaningVectorPartition(ctx, index, MeaningVectorCleanWait)
		cleaned <- outcome{clean, err}
	}()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var waiting int
		if err := db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where application_name = $1 and `+lockwaittest.WaitingOn("relation")+` and query ilike 'vacuum%meaning_vectors_p_labl%'`,
			MeaningVectorPassApplicationName).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the clean's VACUUM of LABL's partition never waited on the other login's lock")
		}
	}
	queued := func() bool {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n != 0
	}
	repair := func(what string) {
		t.Helper()
		execFixture(t, ctx, db, what, `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('comment_block', 'comment/' || $1)`, comment)
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
			t.Fatal(err)
		}
	}
	repair("queue a repair while the pass's VACUUM waits")
	if queued() {
		t.Error("a repair observed while the pass's own VACUUM ran is still queued: the pass's session held it")
	}
	older, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = older.Rollback(ctx) }()
	if _, err := older.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	repair("queue a repair after an ordinary transaction began")
	if !queued() {
		t.Error("control: a repair observed after an ordinary transaction of the dispatch login began was claimed while that transaction stayed open")
	}
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
		t.Fatal(err)
	}
	if queued() {
		t.Error("control: once the ordinary transaction ended the repair is still queued")
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-cleaned; got.err != nil {
		t.Fatalf("the clean once the lock was released: %v", got.err)
	}
}
