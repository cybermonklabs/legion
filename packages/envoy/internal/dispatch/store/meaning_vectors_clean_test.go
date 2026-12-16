package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
			defer old.Rollback(ctx)
			if index.Resident || len(index.Dirty) != 1 || index.DirtyThrough == 0 {
				t.Fatalf("after the delete LABL reads resident %t, dirty rows %v through xid %d; want one dirty row", index.Resident, index.Dirty, index.DirtyThrough)
			}
			clean, err := db.CleanMeaningVectorPartition(ctx, index)
			if err != nil || clean.Outcome != MeaningVectorCleanHeld || clean.Cutoff > index.DirtyThrough {
				t.Fatalf("with %s's snapshot open the clean answered %+v, %v; want MeaningVectorCleanHeld with a cutoff no newer than xid %d", login, clean, err, index.DirtyThrough)
			}
			if dead := deadRows(t, db); dead == 0 {
				t.Errorf("with %s's snapshot open the partition counts no dead row", login)
			}
			if err := old.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			clean, err = db.CleanMeaningVectorPartition(ctx, index)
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
	clean, err := db.CleanMeaningVectorPartition(ctx, index)
	if err != nil || clean.Outcome != MeaningVectorCleanBusy {
		t.Fatalf("with the partition's clean lock held elsewhere the clean answered %+v, %v; want MeaningVectorCleanBusy", clean, err)
	}
	if dead := deadRows(t, db); dead == 0 {
		t.Errorf("with the lock held elsewhere the partition counts no dead row, so a VACUUM ran")
	}
	if _, err := other.Exec(ctx, `select pg_advisory_unlock($1, $2::oid::int)`, meaningVectorCleanLock, int64(index.Graph.PartitionOID)); err != nil {
		t.Fatal(err)
	}
	clean, err = db.CleanMeaningVectorPartition(ctx, index)
	if err != nil || clean.Outcome != MeaningVectorCleaned {
		t.Fatalf("control: once the lock was released the clean answered %+v, %v; want MeaningVectorCleaned", clean, err)
	}
	if dead := deadRows(t, db); dead != 0 {
		t.Errorf("control: after the clean the partition counts %d dead rows, want none", dead)
	}
}

// TestVacuumRemovableCutoffReadsOnlyAReportThatShowsTheCopiesGone holds the reading of VACUUM
// (VERBOSE)'s report, in PostgreSQL 18's words, to the partition's own message: the TOAST table's
// message beside it is not the partition's, and a report that names no cutoff for the partition,
// says dead rows were left on pages VACUUM could not lock, or carries the wraparound failsafe's
// warning reads as no cutoff. The first case is the control that a report can be read.
func TestVacuumRemovableCutoffReadsOnlyAReportThatShowsTheCopiesGone(t *testing.T) {
	t.Parallel()
	partition := `finished vacuuming "dispatch.public.meaning_vectors_p_labl": index scans: 1
pages: 0 removed, 67 remain, 3 scanned (4.48% of total), 0 eagerly scanned
tuples: 100 removed, 2900 remain, 0 are dead but not yet removable
removable cutoff: 7812, which was 2 XIDs old when operation ended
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
		{"the failsafe", []string{`bypassing nonessential maintenance of table "dispatch.public.meaning_vectors_p_labl" as a failsafe after 0 index scans`, partition}, 0, false},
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
