package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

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
	n, err := RepairMeaningVectorOwners(context.Background(), db.Pool, limit, DefaultMeaningVectorOwnerRepairCopies)
	if err != nil || n != want {
		t.Fatalf("repair limit %d: got %d, %v; want %d", limit, n, err, want)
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
	execFixture(t, ctx, db, "seed eligible repairs", `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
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
	execFixture(t, ctx, db, "enqueue repair", `insert into meaning_vectors_owner_repairs(kind,owner_id) values ('issue','missing')`)
	repairRun(t, db, 10, 0)
	if _, err := tx.Exec(ctx, `prepare transaction '`+gid+`'`); err != nil {
		t.Fatal(err)
	}
	prepared := true
	t.Cleanup(func() {
		if prepared {
			execFixture(t, ctx, db, "roll back prepared transaction", `rollback prepared '`+gid+`'`)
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
	execFixture(t, ctx, db, "commit prepared transaction", `commit prepared '`+gid+`'`)
	prepared = false
	repairRun(t, db, 10, 1)
}

func TestMeaningVectorOwnerObservationIsBoundedAndSkipsLocks(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "seed unobserved repairs", `insert into meaning_vectors_owner_repairs(kind,owner_id) values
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
	execFixture(t, ctx, db, "seed earlier repair", `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		values ('issue','older',clock_timestamp()-interval '1 minute')`)
	old, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	if _, err := old.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "enqueue newer repair", `insert into meaning_vectors_owner_repairs(kind,owner_id) values ('issue','newer')`)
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
	execFixture(t, ctx, db, "seed repair", `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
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
	n, err := RepairMeaningVectorOwners(ctx, db.Pool, 10, DefaultMeaningVectorOwnerRepairCopies)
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

// A transaction of the login whose start pg_stat_activity does not show, held open for a moment, is
// waited out: the repair takes the entry once that transaction ends, within
// meaningVectorOwnerUnreadableStartWait, rather than answering that the statistics are unavailable.
// The held transaction turns track_activities off and on again, so its backend shows a virtual
// transaction lock, the state idle in transaction and no start, as a backend whose transaction
// begins between the pick's two reads shows them.
func TestMeaningVectorOwnerRepairWaitsOutABriefUnreadableStart(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "seed repair", `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		values ('issue','missing',clock_timestamp()-interval '1 minute')`)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var pid int
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`set local track_activities = off`, `select 1`, `set local track_activities = on`, `select 1`} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("hold a transaction whose start is not shown (%s): %v", statement, err)
		}
	}
	var unreadable bool
	if err := db.Pool.QueryRow(ctx, `select xact_start is null and state = 'idle in transaction'
		and exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'virtualxid')
		from pg_stat_activity a where pid = $1`, pid).Scan(&unreadable); err != nil || !unreadable {
		t.Fatalf("the held backend %d shows its start or no lock: %t, %v", pid, unreadable, err)
	}
	const held = 250 * time.Millisecond
	type end struct {
		committing time.Time
		err        error
	}
	ended := make(chan end, 1)
	go func() {
		select {
		case <-time.After(held):
		case <-t.Context().Done():
			return
		}
		committing := time.Now()
		ended <- end{committing, tx.Commit(ctx)}
	}()
	n, err := RepairMeaningVectorOwners(ctx, db.Pool, 10, DefaultMeaningVectorOwnerRepairCopies)
	returned := time.Now()
	if err != nil {
		t.Fatalf("with a transaction whose start is not shown held %s: %v; want the repair once it ended", held, err)
	}
	committed := <-ended
	if committed.err != nil {
		t.Fatal(committed.err)
	}
	if n != 1 || returned.Before(committed.committing) {
		t.Fatalf("repaired %d, returning %s after the held transaction's commit began; want 1, after it", n, returned.Sub(committed.committing))
	}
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
	execFixture(t, ctx, db, "seed repair", `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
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

func TestMeaningVectorRepairSkipsLockedSourceAndRetries(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "create destination", `insert into projects(key,name,default_assignee) values ('MVTO','Destination','alice@example.test')`)
	attachMeaningVectorPartitions(t, db)
	execFixture(t, ctx, db, "seed source", `insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now())`)
	execFixture(t, ctx, db, "clear bootstrap repairs", `delete from meaning_vectors_owner_repairs`)
	execFixture(t, ctx, db, "move owner", `update issues set project_key='MVTO' where key='LABL-1'`)
	if err := observeMeaningVectorOwnerRepairs(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	var writerPID int
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, `update embeddings set model='second' where kind='issue' and id='LABL-1'`); err != nil {
		t.Fatal(err)
	}
	var eligible bool
	if err := db.Pool.QueryRow(ctx, `select a.xact_start > q.seen_at from pg_stat_activity a
		cross join meaning_vectors_owner_repairs q where a.pid=$1 and q.kind='issue' and q.owner_id='LABL-1'`, writerPID).Scan(&eligible); err != nil || !eligible {
		t.Fatalf("control: writer starts after observation=%t error=%v", eligible, err)
	}
	_, err = db.Pool.Exec(ctx, `select 1 from embeddings where kind='issue' and id='LABL-1' for share nowait`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("control: source row is not locked: %v", err)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 0 {
		t.Fatalf("locked source: processed=%d error=%v; want a deferred entry", n, err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='LABL-1'`); n != 1 {
		t.Fatalf("locked source lost its queue entry: %d", n)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 1 {
		t.Fatalf("unlocked source: processed=%d error=%v; want one repair", n, err)
	}
	var matches bool
	if err := db.Pool.QueryRow(ctx, `select v.model=e.model and v.embedding=e.embedding::halfvec(1536)
		from meaning_vectors v join embeddings e on e.kind=v.kind and e.id=v.id
		where v.kind='issue' and v.id='LABL-1' and v.project_key='MVTO'`).Scan(&matches); err != nil || !matches {
		t.Fatalf("repaired vector matches source=%t error=%v", matches, err)
	}
}

func TestMeaningVectorRepairRemovesMissingSource(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "clear bootstrap repairs", `delete from meaning_vectors_owner_repairs`)
	execFixture(t, ctx, db, "seed stale vector", `insert into meaning_vectors(project_key,kind,id,owner_id,author_kind,model,embedding)
		values('LABL','issue','LABL-1','LABL-1','user','old',
		('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`)
	execFixture(t, ctx, db, "enqueue owner repair", `select meaning_vectors_sync_owner('issue','LABL-1')`)
	if n := repairCount(t, db, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1'`); n != 1 {
		t.Fatalf("control: missing source has %d vector rows before repair", n)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil || n != 1 {
		t.Fatalf("repair missing source: count=%d error=%v", n, err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1'`); n != 0 {
		t.Fatalf("repair left %d rows without a source", n)
	}
}
