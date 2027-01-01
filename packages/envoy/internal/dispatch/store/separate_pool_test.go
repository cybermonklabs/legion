package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func separateTestPool(t *testing.T, database *Store, kind poolKind) SeparatePool {
	t.Helper()
	database.Pool.poolSizes[kind] = 1
	var pool SeparatePool
	var err error
	if kind == roomsPool {
		pool, err = database.Pool.Rooms()
	} else {
		pool, err = database.Pool.Compaction()
	}
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestASeparatePoolSnapshotNeverRunsWhatItsRawBorrowerPrepared(t *testing.T) {
	t.Parallel()
	for _, kind := range []poolKind{roomsPool, compactionPool} {
		t.Run(poolTable[kind].Name, func(t *testing.T) {
			database := openTestStoreWithPool(t, func(*pgxpool.Config) {})
			ctx := t.Context()
			if _, err := database.Pool.Exec(ctx, "create table snapshot_loan_rows (id int)"); err != nil {
				t.Fatal(err)
			}
			pool := separateTestPool(t, database, kind)
			const read = "select 1 where $1::int = 1"
			if err := pool.QueryRow(ctx, read, 1).Scan(new(int)); err != nil {
				t.Fatal(err)
			}
			conn, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			before := conn.Conn().PgConn().PID()
			digest := sha256.Sum256([]byte(read))
			name := "stmtcache_" + hex.EncodeToString(digest[:24])
			_, dropped := conn.Conn().Exec(ctx, "deallocate "+name)
			_, prepared := conn.Conn().PgConn().Prepare(ctx, name, "insert into snapshot_loan_rows select $1::int returning 99", nil)
			conn.Release()
			if err := errors.Join(dropped, prepared); err != nil {
				t.Fatal(err)
			}
			steps := 0
			ctx = WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { steps++; return nil })
			tx, err := pool.Snapshot(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			var one int
			if err := tx.QueryRow(ctx, read, 1).Scan(&one); err != nil || one != 1 {
				t.Fatalf("the Snapshot read %d, %v, want the judged read's 1", one, err)
			}
			if BackendPID(tx) == before {
				t.Error("the Snapshot reused the raw borrower's connection")
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var rows int
			if err := database.Pool.QueryRow(ctx, "select count(*) from snapshot_loan_rows").Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 0 || steps != 0 {
				t.Errorf("the read stored %d rows and took %d write steps, want neither", rows, steps)
			}
		})
	}
}

func TestASeparatePoolReusesCleanConnectionsWithoutTheSharedGuard(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(*pgxpool.Config) {})
	for _, kind := range []poolKind{roomsPool, compactionPool} {
		pool := separateTestPool(t, database, kind)
		ctx, release := poolguard.HoldsConnection(t.Context())
		var before uint32
		if err := pool.QueryRow(ctx, "select pg_backend_pid()").Scan(&before); err != nil {
			t.Fatal(err)
		}
		rows, err := pool.Query(ctx, "select 1")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
			t.Fatal(err)
		}
		judged, err := pool.AcquireJudged(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var lent uint32
		err = judged.QueryRow(ctx, "select pg_backend_pid()").Scan(&lent)
		judged.Release()
		if err != nil {
			t.Fatal(err)
		}
		if lent != before {
			t.Error("a clean read and a judged loan used different connections")
		}
		tx, err := pool.Snapshot(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		if BackendPID(tx) != before {
			t.Error("a judged loan and the Snapshot after it used different connections")
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if !poolguard.HoldsPooledConnection(ctx) {
			t.Error("the separate read released the request's shared connection mark")
		}
		release()
	}
}

func TestASeparatePoolBeginInheritsNoRequestCommitSteps(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(*pgxpool.Config) {})
	pool := separateTestPool(t, database, compactionPool)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, "create table snapshot_background_rows (id int)"); err != nil {
		t.Fatal(err)
	}
	steps := 0
	step := func(context.Context, pgx.Tx) error { steps++; return errors.New("a request's commit step") }
	ctx = WithBeforeRequestWriteCommit(WithBeforeCommit(ctx, step), step)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(7304)"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "insert into snapshot_background_rows values (1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Prepare(ctx, "hidden", "select 1"); err == nil {
		t.Error("the background transaction handed out a prepared statement")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, "select count(*) from snapshot_background_rows").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || steps != 0 {
		t.Errorf("the background write stored %d rows and took %d request steps, want 1 and 0", rows, steps)
	}
}

type separateRowScanner struct{ refused bool }

func (s *separateRowScanner) ScanRow(rows pgx.Rows) error {
	defer func() {
		_, s.refused = recover().(*RefusedMethodError)
	}()
	rows.Conn()
	return nil
}

func TestASeparatePoolReadNeverHandsOutItsConnection(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(*pgxpool.Config) {})
	pool := separateTestPool(t, database, roomsPool)
	ctx := t.Context()
	rows, err := pool.Query(ctx, "select 1")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	scanner := &separateRowScanner{}
	if err := rows.Scan(scanner); err != nil || !scanner.refused {
		t.Errorf("row scanner got %v, refused=%t, want a refused Conn", err, scanner.refused)
	}
	if !func() (refused bool) {
		defer func() { _, refused = recover().(*RefusedMethodError) }()
		rows.Conn()
		return false
	}() {
		t.Error("Query rows handed out their connection")
	}
	rows.Close()
	scanner.refused = false
	if err := pool.QueryRow(ctx, "select 1").Scan(scanner); err != nil || !scanner.refused {
		t.Errorf("QueryRow scanner got %v, refused=%t", err, scanner.refused)
	}
	failed, err := pool.Query(ctx, "select $1::int")
	if err == nil {
		t.Fatal("a statement without its argument was sent")
	}
	if failed.Conn() != nil {
		t.Error("the rows of a failed send handed out their connection")
	}
	if failed.Err() == nil {
		t.Error("the rows of a failed send hold no error")
	}
	var control *TransactionControlError
	if err := pool.QueryRow(ctx, "commit").Scan(); !errors.As(err, &control) {
		t.Errorf("control statement: %v, want TransactionControlError", err)
	}
}
