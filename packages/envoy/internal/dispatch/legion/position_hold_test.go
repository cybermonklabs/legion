package legion

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The writes of a project's position that are no observation's: a write of the setting
// (PutSettings), its delete (DeleteSettings) and the judgement of a crowded message (judgeCrowded).
// Each takes the setting's row or the cursor's, which another writer of the project - of this
// build, or of one before it, which holds its position while it waits for the observations' lock
// inside its transaction - may hold. The rows below hold that row in another session.

// positionWrite is one write of a project's position, readied on INFRA, read whole once: the row it
// waits for (taken by the holder), the statement its wait outside its transaction waits on, the
// table whose row lock its writing transaction holds, which binds its protected write (Under), the
// table the write witness holds back a write of (writes, table where empty), and how to ready one
// call of it: the call through a pool, and what it must have written once it answered.
type positionWrite struct {
	name, take, statement, table, writes string
	ready                                func(t *testing.T, database *store.Store) (write func(ctx context.Context, pool *store.Pool) error, wrote func(t *testing.T))
}

func positionWrites() []positionWrite {
	const settingRow = `select 1 from legion_settings where project = 'INFRA' for share`
	const cursorRow = `select 1 from legion_event_cursors where project = 'INFRA' for update`
	const moved = "http://moved.internal.example"
	return []positionWrite{
		{
			name: "setting-write/PutSettings", take: settingRow, statement: settingReadiness[0], table: "legion_settings",
			ready: func(t *testing.T, database *store.Store) (func(context.Context, *store.Pool) error, func(*testing.T)) {
				write := func(ctx context.Context, pool *store.Pool) error {
					_, err := PutSettings(ctx, pool, "INFRA", moved, model.Actor{Kind: "user", ID: "alice"})
					return err
				}
				wrote := func(t *testing.T) {
					t.Helper()
					if setting, err := GetSettings(context.Background(), database.Pool, "INFRA"); err != nil || setting.StateURL != moved {
						t.Fatalf("INFRA's setting = %+v (%v), want it moved to %s", setting, err, moved)
					}
				}
				return write, wrote
			},
		},
		{
			// The delete writes legion_settings in the statement that waits for the row at the
			// pull request's base, so no write of that table can be held back there; the witness
			// holds back its next write, the cursor's (resetCursor), which runs under the same row.
			name: "setting-delete/DeleteSettings", take: settingRow, statement: settingReadiness[0], table: "legion_settings", writes: "legion_event_cursors",
			ready: func(t *testing.T, database *store.Store) (func(context.Context, *store.Pool) error, func(*testing.T)) {
				write := func(ctx context.Context, pool *store.Pool) error {
					deleted, err := DeleteSettings(ctx, pool, "INFRA")
					if err == nil && !deleted {
						err = errors.New("the delete found no setting of INFRA")
					}
					return err
				}
				wrote := func(t *testing.T) {
					t.Helper()
					if setting, err := GetSettings(context.Background(), database.Pool, "INFRA"); !errors.Is(err, ErrNoSettings) {
						t.Fatalf("INFRA's setting after the delete = %+v (%v), want none", setting, err)
					}
				}
				return write, wrote
			},
		},
		{
			name: "crowded/judgeCrowded", take: cursorRow, statement: positionReadiness[1], table: "legion_event_cursors",
			ready: func(t *testing.T, database *store.Store) (func(context.Context, *store.Pool) error, func(*testing.T)) {
				message, size := heldStateMessage(t, 2, "reviewing")
				before := cursorRowText(t, database)
				write := func(ctx context.Context, pool *store.Pool) error {
					_, err := newIntake(pool, nil, StateReaders{}).judgeCrowded(ctx, &messageAttempt{message: message, bytes: size, seq: 2})
					return err
				}
				// The judgement leaves the message's sequence as one the cursor skipped, or owes a
				// read for it: either way it writes the cursor.
				wrote := func(t *testing.T) {
					t.Helper()
					if after := cursorRowText(t, database); after == before {
						t.Fatalf("the judgement left INFRA's cursor as it was: %s", after)
					}
				}
				return write, wrote
			},
		},
	}
}

// cursorRowText is INFRA's legion_event_cursors row as text.
func cursorRowText(t *testing.T, database *store.Store) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(),
		`select row_to_json(c)::text from legion_event_cursors c where project = 'INFRA'`).Scan(&row); err != nil {
		t.Fatalf("read INFRA's cursor: %v", err)
	}
	return row
}

// readyPositionWrite readies INFRA, read whole once, for row: the database, the key of row's table
// as the write witness spells a relation's (Under), and the call and what it must have written.
func readyPositionWrite(t *testing.T, row positionWrite) (*store.Store, string, func(context.Context, *store.Pool) error, func(*testing.T)) {
	t.Helper()
	database, _, _ := readyHeldBatch(t)
	var relation uint32
	if err := database.Pool.QueryRow(context.Background(), `select $1::regclass::oid`, row.table).Scan(&relation); err != nil {
		t.Fatalf("read the oid of %s: %v", row.table, err)
	}
	write, wrote := row.ready(t, database)
	return database, fmt.Sprintf("relation/%d", relation), write, wrote
}

// positionLock is row's held row as the write witness takes it: the holder runs row.take, the
// waiter waits on row.statement outside its transaction, and its protected write is a write of
// row.writes (or row.table) whose transaction holds row.table's row lock (key).
func positionLock(row positionWrite, key string) storetest.HeldWaitLock {
	writes := row.writes
	if writes == "" {
		writes = row.table
	}
	return storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, row.take)
			return err
		},
		Statement: row.statement,
	}.Under(key).Writing(writes)
}

// TestThePositionWritesWaitForTheirRowsOutsideTheirTransactions holds each write's row in another
// session for storetest.HeldWaitSpan once the write's backend, the one connection of its pool,
// queues behind it: every sample of that backend shows no transaction older than
// storetest.HeldWaitTransactionBound and a wait on the readiness statement, its wait and its
// protected write ran in different virtualtransactions, and once the row is let go it writes as it
// does with no holder.
func TestThePositionWritesWaitForTheirRowsOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over
	// a hold of 5.5 s.
	for _, row := range positionWrites() {
		t.Run(row.name, func(t *testing.T) {
			database, key, write, wrote := readyPositionWrite(t, row)
			pool, pid := oneConnectionPool(t, database)
			err, samples := storetest.HoldPastTries(t, database, pid, positionLock(row, key), func() error {
				return write(context.Background(), pool)
			})
			samples.RequireOutside(t, row.statement)
			if err != nil {
				t.Fatalf("the write after the hold: %v", err)
			}
			wrote(t)
		})
	}
}

// TestThePositionWritesUnderContentionWaitOutsideTheirWritingTransaction drives each write once
// under contention (storetest.ContendedWrite): its row is held until a sample of pg_locks sees the
// write's backend wait for it, and a SHARE lock on the table the witness watches (positionLock)
// holds the write of it back until a sample sees it. The wait and the write run in different
// virtualtransactions.
func TestThePositionWritesUnderContentionWaitOutsideTheirWritingTransaction(t *testing.T) {
	t.Parallel()
	for _, row := range positionWrites() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, key, write, wrote := readyPositionWrite(t, row)
			pool, _ := oneConnectionPool(t, database)
			err, seen := storetest.ContendedWrite(t, database, positionLock(row, key), func() error {
				return write(context.Background(), pool)
			})
			seen.RequireSeparate(t)
			if err != nil {
				t.Fatalf("the write under contention: %v", err)
			}
			wrote(t)
		})
	}
}

// TestAPositionWriteCancelledWhileItWaitsHoldsNothing cancels each write while its backend waits for
// the held row outside its transaction: it answers the cancellation, its backend holds no lock of
// any kind and its pool has its connection back, and the row is free for another session once the
// holder lets go.
func TestAPositionWriteCancelledWhileItWaitsHoldsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range positionWrites() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, _, write, _ := readyPositionWrite(t, row)
			pool, pid := oneConnectionPool(t, database)
			holder := beginPositionHolder(t, database, row.take)
			waiting, cancel := context.WithCancel(ctx)
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- write(waiting, pool) }()
			if err, early := storetest.WaitForQueuedBehind(t, holder.tx, pid, answered); early {
				t.Fatalf("the write answered %v before it queued behind the held row", err)
			}
			cancel()
			if err := testwait.Receive(t, "the cancelled write to answer", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the cancelled write answered %v, want context.Canceled", err)
			}
			testwait.Until(t, fmt.Sprintf("backend %d to hold no lock and its pool's connection to be back", pid), func() (string, bool) {
				var locks int
				if err := database.Pool.QueryRow(ctx, `select count(*) from pg_locks where pid = $1`, pid).Scan(&locks); err != nil {
					t.Fatal(err)
				}
				acquired := pool.Stat().AcquiredConns()
				return fmt.Sprintf("%d locks, %d connections out", locks, acquired), locks == 0 && acquired == 0
			})
			if err := holder.tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			probe := beginPositionHolder(t, database, "")
			if _, err := probe.tx.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
				t.Fatal(err)
			}
			if _, err := probe.tx.Exec(ctx, row.statement, "INFRA"); err != nil {
				t.Fatalf("the held row is still held once the holder let go (%v): the cancelled write kept it", err)
			}
		})
	}
}

// TestAFirstSettingWaitsForAnotherInsertOfItOutsideItsTransaction: a first write of a project's
// setting finds another transaction inserting that project's setting (a first write of another
// process). It does not wait for that insert inside its transaction (insertSetting): it rolls back
// and waits outside it, in probes of store.SessionLockTry that always roll back
// (awaitSettingInsert). While the other insert stands past storetest.HeldWaitSpan, every sample of
// the write's backend shows no transaction older than storetest.HeldWaitTransactionBound; once that
// insert rolls back, the write inserts the setting it names.
func TestAFirstSettingWaitsForAnotherInsertOfItOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold
	// of 5.5 s.
	ctx := context.Background()
	database := storetest.Open(t)
	seedProject(t, database, "NEWP")
	holder := beginPositionHolder(t, database, "")
	if _, err := holder.tx.Exec(ctx, `
		insert into legion_settings (project, state_url, created_by, updated_at) values ('NEWP', 'http://other.internal.example', '{}', now())
	`); err != nil {
		t.Fatalf("insert NEWP's setting in another session: %v", err)
	}
	pool, pid := oneConnectionPool(t, database)
	const named = "http://first.internal.example"
	answered := make(chan error, 1)
	go func() {
		_, err := PutSettings(ctx, pool, "NEWP", named, model.Actor{Kind: "user", ID: "alice"})
		answered <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder.tx, pid, answered); early {
		t.Fatalf("the first write answered %v before it waited for the other insert", err)
	}
	stop := storetest.SampleHeldWait(t, database, pid)
	timer := time.NewTimer(storetest.HeldWaitSpan)
	<-timer.C
	samples := stop()
	if err := holder.tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the first write to answer", answered); err != nil {
		t.Fatalf("the first write after the other insert: %v", err)
	}
	t.Logf("the first write waited %v; its oldest transaction %v over %d samples", samples.Span, samples.Longest, samples.Samples)
	if samples.Samples == 0 || samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Fatalf("the first write's oldest transaction was %v over %d samples, want under %v: it waited for the other insert inside its transaction",
			samples.Longest, samples.Samples, storetest.HeldWaitTransactionBound)
	}
	if setting, err := GetSettings(ctx, database.Pool, "NEWP"); err != nil || setting.StateURL != named {
		t.Fatalf("NEWP's setting = %+v (%v), want the first write's %s", setting, err, named)
	}
}

// positionHolder is a transaction of a connection of its own that holds a row of a project's
// position, as another writer of it does, and its backend.
type positionHolder struct {
	tx  pgx.Tx
	pid uint32
}

// beginPositionHolder begins a positionHolder on database's pool and, where lock is not empty,
// runs lock in it; the test's end rolls it back where the test did not end it.
func beginPositionHolder(t *testing.T, database *store.Store, lock string) positionHolder {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	var pid uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if lock != "" {
		if _, err := tx.Exec(ctx, lock); err != nil {
			t.Fatalf("hold the position row (%s): %v", lock, err)
		}
	}
	return positionHolder{tx: tx, pid: pid}
}
