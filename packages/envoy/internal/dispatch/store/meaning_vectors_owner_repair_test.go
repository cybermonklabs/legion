package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func repairExec(t *testing.T, db *Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func repairCount(t *testing.T, db *Store, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func repairRun(t *testing.T, db *Store, limit, want int) {
	t.Helper()
	n, err := db.RepairMeaningVectorOwners(context.Background(), limit)
	if err != nil || n != want {
		t.Fatalf("repair limit %d: got %d, %v; want %d", limit, n, err, want)
	}
}

func TestMeaningVectorOwnerRepairWaitsForOldSnapshot(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	repairExec(t, db, `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
	repairExec(t, db, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'test', 'v1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
	old, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	if _, err := old.Exec(ctx, `select project_key from issues where key='LABL-1'`); err != nil {
		t.Fatal(err)
	}
	repairExec(t, db, `update issues set project_key='MVTO' where key='LABL-1'`)
	// Model a stale source copy, independent of the enqueue trigger.
	repairExec(t, db, `update meaning_vectors set project_key='LABL' where kind='issue' and id='LABL-1'`)
	repairExec(t, db, `delete from meaning_vectors_owner_repairs`)
	repairExec(t, db, `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('issue','LABL-1')`)
	repairRun(t, db, 10, 0)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where seen_at is not null`); n != 1 {
		t.Fatalf("observed rows = %d, want 1", n)
	}
	var hasXID bool
	if err := db.Pool.QueryRow(ctx, `select backend_xid is not null from pg_stat_activity where pid=$1`, old.Conn().PgConn().PID()).Scan(&hasXID); err != nil || hasXID {
		t.Fatalf("snapshot stand-in must still have no xid: has xid %t, error %v", hasXID, err)
	}
	if _, err := old.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1' and project_key='LABL'`); n != 1 {
		t.Fatalf("old vector changed while snapshot open: %d", n)
	}
	if err := old.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 10, 1)
	if n := repairCount(t, db, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1' and project_key='MVTO'`); n != 1 {
		t.Fatalf("repaired vectors = %d, want 1", n)
	}
}

// The source starts after enqueue but before commit; using the enqueue's horizon
// instead of the first visible observation would repair too early.
func TestMeaningVectorOwnerRepairObservesAfterEnqueueCommit(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	move, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer move.Rollback(ctx)
	if _, err := move.Exec(ctx, `insert into meaning_vectors_owner_repairs (kind,owner_id) values ('issue','LABL-1')`); err != nil {
		t.Fatal(err)
	}
	old, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	var started time.Time
	var xid string
	if err := old.QueryRow(ctx, `select pg_current_xact_id()::text, transaction_timestamp()`).Scan(&xid, &started); err != nil {
		t.Fatal(err)
	}
	var ordered bool
	if err := move.QueryRow(ctx, `select queued_at < $1 from meaning_vectors_owner_repairs`, started).Scan(&ordered); err != nil || !ordered {
		t.Fatalf("enqueue must precede source transaction: %v, %v", ordered, err)
	}
	if err := move.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 10, 0)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where seen_at is not null`); n != 1 {
		t.Fatalf("observed rows = %d, want 1", n)
	}
	var markerAfterCopy bool
	if err := db.Pool.QueryRow(ctx, `select seen_at > $1 from meaning_vectors_owner_repairs`, started).Scan(&markerAfterCopy); err != nil || !markerAfterCopy {
		t.Fatalf("observation follows the in-flight copy xid=%s: %t, error %v", xid, markerAfterCopy, err)
	}
	if err := old.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 10, 1)
}

func TestMeaningVectorOwnerRepairSkipLockedAndLimit(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	repairExec(t, db, `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		select 'issue', v, clock_timestamp()-interval '1 minute' from unnest(array['missing-1','missing-2','missing-3']) v`)
	lock, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select id from meaning_vectors_owner_repairs where owner_id='missing-1' for update`); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 1, 1)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); n != 2 {
		t.Fatalf("remaining queue = %d, want 2", n)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 1, 1)
	repairRun(t, db, 1, 1)
	repairRun(t, db, 1, 0)
}

func TestMeaningVectorOwnerRepairPreparedTransaction(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	var maxPrepared int
	if err := db.Pool.QueryRow(ctx, `select current_setting('max_prepared_transactions')::integer`).Scan(&maxPrepared); err != nil {
		t.Fatal(err)
	}
	if maxPrepared == 0 {
		t.Skip("Postgres has prepared transactions disabled")
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	gid := fmt.Sprintf("meaning_owner_repair_%d", tx.Conn().PgConn().PID())
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	repairExec(t, db, `insert into meaning_vectors_owner_repairs(kind,owner_id) values ('issue','missing')`)
	repairRun(t, db, 10, 0)
	if _, err := tx.Exec(ctx, `prepare transaction '`+gid+`'`); err != nil {
		t.Fatal(err)
	}
	prepared := true
	t.Cleanup(func() {
		if prepared {
			repairExec(t, db, `rollback prepared '`+gid+`'`)
		}
	})
	var preparedAfterObservation bool
	if err := db.Pool.QueryRow(ctx, `select p.prepared > q.seen_at from pg_prepared_xacts p
		cross join meaning_vectors_owner_repairs q where p.gid=$1`, gid).Scan(&preparedAfterObservation); err != nil || !preparedAfterObservation {
		t.Fatalf("prepared transaction must postdate observation: %t, %v", preparedAfterObservation, err)
	}
	repairRun(t, db, 10, 0)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); n != 1 {
		t.Fatalf("prepared transaction lost queue row: %d", n)
	}
	repairExec(t, db, `commit prepared '`+gid+`'`)
	prepared = false
	repairRun(t, db, 10, 1)
}

func TestMeaningVectorOwnerObservationIsBoundedAndSkipsLocks(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	repairExec(t, db, `insert into meaning_vectors_owner_repairs(kind,owner_id) values
		('issue','missing-1'), ('issue','missing-2'), ('issue','missing-3')`)
	lock, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select id from meaning_vectors_owner_repairs where owner_id='missing-1' for update`); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 1, 0)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where seen_at is not null and owner_id='missing-2'`); n != 1 {
		t.Fatalf("unlocked observed rows = %d, want 1", n)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where seen_at is null`); n != 2 {
		t.Fatalf("unobserved rows = %d, want 2", n)
	}
}

func TestMeaningVectorOwnerRepairSkipsNewerPinnedHorizon(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	repairExec(t, db, `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		values ('issue','older',clock_timestamp()-interval '1 minute')`)
	old, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	if _, err := old.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	repairExec(t, db, `insert into meaning_vectors_owner_repairs(kind,owner_id) values ('issue','newer')`)
	repairRun(t, db, 1, 1)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where owner_id='newer' and seen_at is not null`); n != 1 {
		t.Fatalf("newer pinned entry count = %d, want 1", n)
	}
	if err := old.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 1, 1)
}

func TestMeaningVectorOwnerRepairRejectsUnknownActivity(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	repairExec(t, db, `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		values ('issue','missing',clock_timestamp()-interval '1 minute')`)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local track_activities = off`); err != nil {
		t.Skipf("cannot disable tracking for control: %v", err)
	}
	if _, err := tx.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	n, err := db.RepairMeaningVectorOwners(ctx, 10)
	if n != 0 || !errors.Is(err, ErrMeaningVectorOwnerRepairStatisticsUnavailable) {
		t.Fatalf("unknown activity: got %d, %v; want statistics sentinel", n, err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); n != 1 {
		t.Fatalf("unknown activity lost queue row: %d", n)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 10, 1)
}

func TestMeaningVectorOwnerRepairIgnoresOtherDatabaseTransactions(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	other := openLabelTestStore(t)
	ctx := context.Background()
	old, err := other.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	var pid int
	if err := old.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	repairExec(t, db, `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		values ('issue','missing',clock_timestamp())`)
	var wouldBlockWithoutDatabaseFilter bool
	if err := db.Pool.QueryRow(ctx, `select exists (
		select 1 from pg_stat_activity a, meaning_vectors_owner_repairs q
		 where a.pid=$1 and a.xact_start < q.seen_at
	)`, pid).Scan(&wouldBlockWithoutDatabaseFilter); err != nil || !wouldBlockWithoutDatabaseFilter {
		t.Fatalf("control: unscoped activity would block=%t, error=%v", wouldBlockWithoutDatabaseFilter, err)
	}
	repairRun(t, db, 10, 1)
}
