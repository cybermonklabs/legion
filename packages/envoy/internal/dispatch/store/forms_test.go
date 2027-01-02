package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type openedAs struct {
	isolation, readOnly, statementTimeout, idleTimeout string
	rows                                               int
}

const openedAsSQL = `select current_setting('transaction_isolation'), current_setting('transaction_read_only'),
	current_setting('statement_timeout'), current_setting('idle_in_transaction_session_timeout'), (select count(*) from forms_rows)`

func scanOpenedAs(t *testing.T, name string, row pgx.Row) (state openedAs) {
	t.Helper()
	if err := row.Scan(&state.isolation, &state.readOnly, &state.statementTimeout, &state.idleTimeout, &state.rows); err != nil {
		t.Fatalf("%s: read the transaction's state: %v", name, err)
	}
	return state
}

func TestEachFormOpensTheTransactionItNames(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	execFixture(t, ctx, database, "make the table that the forms read", `create table forms_rows (n int primary key)`)
	pool, separate := database.Pool, SeparatePool{pool: database.Pool.pool}
	dedicated, err := ConnectSnapshots(ctx, pool.Config().ConnString(), "forms test")
	if err != nil {
		t.Fatalf("connect for snapshots: %v", err)
	}
	t.Cleanup(func() { _ = dedicated.Close(context.Background()) })
	exporter, err := pool.Snapshot(ctx)
	if err != nil {
		t.Fatalf("open the snapshot to export: %v", err)
	}
	t.Cleanup(func() { _ = exporter.Rollback(context.Background()) })
	var id string
	if err := exporter.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&id); err != nil {
		t.Fatalf("export the snapshot: %v", err)
	}
	execFixture(t, ctx, database, "write a row after the export", `insert into forms_rows values (1)`)

	opened := func(name string, open func() (pgx.Tx, error)) openedAs {
		t.Helper()
		tx, err := open()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		return scanOpenedAs(t, name, tx.QueryRow(ctx, openedAsSQL))
	}
	plain := opened("a plain begin", func() (pgx.Tx, error) { return pool.Begin(ctx) })
	alone := opened("a plain begin alone", func() (pgx.Tx, error) { return dedicated.conn.Begin(ctx) })
	with := func(state openedAs, change func(*openedAs)) openedAs { change(&state); return state }
	reads := func(s *openedAs) { s.isolation, s.readOnly = "repeatable read", "on" }
	limited := func(s *openedAs) { s.statementTimeout = "7s" }
	limit := StatementTimeoutSetting(7 * time.Second)
	snapshot := with(plain, reads)
	imported := with(snapshot, func(s *openedAs) { s.rows = 0 })
	for _, form := range []struct {
		name string
		open func() (pgx.Tx, error)
		want openedAs
	}{
		{"Pool.BeginSet", func() (pgx.Tx, error) { return pool.BeginSet(ctx, pgx.TxOptions{}, limit) }, with(plain, limited)},
		{"Pool.Snapshot", func() (pgx.Tx, error) { return pool.Snapshot(ctx) }, snapshot},
		{"SnapshotConn.Snapshot", func() (pgx.Tx, error) { return dedicated.Snapshot(ctx) }, with(alone, reads)},
		{"Pool.ImportSnapshot", func() (pgx.Tx, error) { return pool.ImportSnapshot(ctx, id) }, imported},
		{"Pool.ImportSnapshotWithin", func() (pgx.Tx, error) { return pool.ImportSnapshotWithin(ctx, time.Minute, id, limit) }, with(imported, limited)},
		{"SeparatePool.Begin", func() (pgx.Tx, error) { return separate.Begin(ctx) }, plain},
		{"SeparatePool.Snapshot", func() (pgx.Tx, error) { return separate.Snapshot(ctx, 0) }, snapshot},
		{
			"SeparatePool.Snapshot that may sit idle", func() (pgx.Tx, error) { return separate.Snapshot(ctx, 9*time.Second) },
			with(snapshot, func(s *openedAs) { s.idleTimeout = (9*time.Second + IdleTransactionTimeout).String() }),
		},
	} {
		if got := opened(form.name, form.open); got != form.want {
			t.Errorf("%s opened %+v, want %+v", form.name, got, form.want)
		}
	}
	var refused *ImportSnapshotError
	if tx, err := pool.ImportSnapshot(ctx, "'; select 1"); tx != nil || !errors.As(err, &refused) {
		t.Errorf("an import of no snapshot's id: %v, want an ImportSnapshotError", err)
	}

	if options := withSettings(readSnapshotOptions, ""); options.BeginQuery != "" {
		t.Errorf("a begin with no settings carries the text %q, want none", options.BeginQuery)
	}

	stop := errors.New("the read ends")
	if err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		if got := scanOpenedAs(t, "Pool.InSnapshot", tx.QueryRow(ctx, openedAsSQL)); got != snapshot {
			t.Errorf("Pool.InSnapshot opened %+v, want %+v", got, snapshot)
		}
		return stop
	}); err != stop {
		t.Errorf("Pool.InSnapshot answers %v, want the read's own error", err)
	}

	taken, err := pool.TakeReadSnapshot(ctx, AbortedStatementBound)
	if err != nil {
		t.Fatalf("take a snapshot's connection: %v", err)
	}
	defer taken.Release(ctx)
	first := &pgx.Batch{}
	first.Queue(openedAsSQL).QueryRow(func(row pgx.Row) error {
		if got := scanOpenedAs(t, "ReadSnapshot.Begin", row); got != snapshot {
			t.Errorf("ReadSnapshot.Begin opened %+v, want %+v", got, snapshot)
		}
		return nil
	})
	if err := taken.Begin(ctx, first); err != nil {
		t.Fatalf("begin the taken snapshot: %v", err)
	}
	if err := taken.Commit(ctx, &pgx.Batch{}); err != nil {
		t.Errorf("commit the taken snapshot: %v", err)
	}
}

func openForForms(t *testing.T, conns int32) (*Pool, *roundTrips) {
	t.Helper()
	trips := &roundTrips{}
	pool := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns, config.ConnConfig.Tracer = conns, conns, 0, trips
	}).Pool
	for range conns {
		conn, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
	}
	return pool, trips
}

func exportSnapshot(t *testing.T, pool *Pool) string {
	t.Helper()
	exporter, err := pool.Snapshot(t.Context())
	if err != nil {
		t.Fatalf("open the snapshot to export: %v", err)
	}
	t.Cleanup(func() { _ = exporter.Rollback(context.Background()) })
	var id string
	if err := exporter.QueryRow(t.Context(), `select pg_export_snapshot()`).Scan(&id); err != nil {
		t.Fatalf("export the snapshot: %v", err)
	}
	return id
}

func TestASnapshotOfARequestTakesNoneOfItsSteps(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := openTestStore(t).Pool
	id := exportSnapshot(t, pool)
	mark := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `create table forms_mark ()`)
		return err
	}
	request := WithBeforeRequestWriteCommit(WithBeforeCommit(ctx, mark), mark)
	for _, form := range []struct {
		name  string
		open  func() (pgx.Tx, error)
		marks bool
	}{
		{"control: a read-only transaction of the request", func() (pgx.Tx, error) { return pool.BeginTx(request, readSnapshotOptions) }, true},
		{"Pool.Snapshot", func() (pgx.Tx, error) { return pool.Snapshot(request) }, false},
		{"Pool.ImportSnapshot", func() (pgx.Tx, error) { return pool.ImportSnapshot(request, id) }, false},
	} {
		tx, err := form.open()
		if err != nil {
			t.Fatalf("%s: %v", form.name, err)
		}
		var refused *BeforeCommitError
		if err := tx.Commit(request); errors.As(err, &refused) != form.marks || !form.marks && err != nil {
			t.Errorf("%s ends with %v, want a step's refusal: %t", form.name, err, form.marks)
		}
	}
	if err := pool.InSnapshot(request, func(pgx.Tx) error { return nil }); err != nil {
		t.Errorf("Pool.InSnapshot ends with %v, want none", err)
	}
}

func TestASnapshotKeepsItsConnectionWhenItsCallerLeaves(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool, trips := openForForms(t, 1)
	separate := SeparatePool{pool: pool.pool}
	left, leave := context.WithCancel(ctx)
	leave()
	before := trips.count.Load()
	idle, err := separate.Snapshot(ctx, 9*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if sent := trips.count.Load() - before; sent != 1 {
		t.Errorf("the begin and its idle bound took %d round trips, want 1", sent)
	}
	backend := BackendPID(idle)
	if err := idle.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func() (pgx.Tx, error){
		"Pool.Snapshot":         func() (pgx.Tx, error) { return pool.Snapshot(ctx) },
		"SeparatePool.Snapshot": func() (pgx.Tx, error) { return separate.Snapshot(ctx, 0) },
		"SeparatePool.Begin":    func() (pgx.Tx, error) { return separate.Begin(ctx) },
	} {
		for _, commits := range []bool{true, false} {
			tx, err := open()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := BackendPID(tx); got != backend {
				t.Errorf("%s runs on backend %d, want %d, whose connection each end gave back", name, got, backend)
				backend = got
			}
			var unsent *CommitNotSentError
			if !commits {
				err = tx.Rollback(left)
			} else if err = tx.Commit(left); errors.As(err, &unsent) {
				err = nil
			}
			if err != nil {
				t.Errorf("%s ends for a caller that left (commit %t) with %v", name, commits, err)
			}
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if got := BackendPID(tx); got != backend {
		t.Errorf("the next transaction runs on backend %d, want %d", got, backend)
	}
}

func TestAnImportWaitsForItsConnectionAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool, _ := openForForms(t, 2)
	id := exportSnapshot(t, pool)
	request := poolguard.WithTransactionTracking(ctx)
	tx, err := pool.ImportSnapshotWithin(request, time.Second, id, `select pg_sleep(1.5)`)
	if err != nil {
		t.Fatalf("an import whose begin outlasts the wait for its connection: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if !poolguard.HoldsPooledConnection(request) {
		t.Error("the import's connection does not count as held")
	}
	if _, err := pool.ImportSnapshotWithin(ctx, 50*time.Millisecond, id, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("an import on a full pool answers %v, want the end of its wait", err)
	}
	if err := tx.Rollback(ctx); err != nil || poolguard.HoldsPooledConnection(request) {
		t.Errorf("after the rollback (%v) the connection counts as held %t, want false", err, poolguard.HoldsPooledConnection(request))
	}
}

type rollbackProbe struct {
	pgx.Tx
	left time.Duration
}

func (p *rollbackProbe) Rollback(ctx context.Context) error {
	ends, _ := ctx.Deadline()
	p.left = time.Until(ends)
	return ctx.Err()
}

func TestATakenSnapshotIsHeldAndRolledBackWithinItsBound(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool, _ := openForForms(t, 1)
	left, leave := context.WithCancel(poolguard.WithTransactionTracking(ctx))
	defer leave()
	taken, err := pool.TakeReadSnapshot(left, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Release(ctx)
	if !poolguard.HoldsPooledConnection(left) {
		t.Error("the taken connection does not count as held")
	}
	if err := taken.Begin(left, &pgx.Batch{}); err != nil {
		t.Fatal(err)
	}
	backend := BackendPID(taken.Tx())
	leave()
	taken.Release(left)
	if poolguard.HoldsPooledConnection(left) {
		t.Error("the released connection counts as held")
	}
	if err := taken.Begin(ctx, &pgx.Batch{}); err != pgx.ErrTxClosed {
		t.Errorf("a begin after the release answers %v, want %v", err, pgx.ErrTxClosed)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if got := BackendPID(tx); got != backend {
		t.Errorf("the next transaction runs on backend %d, want %d, which the release gave back", got, backend)
	}
	probe := &rollbackProbe{}
	if err := (&boundedTx{Tx: probe, rollbackBound: time.Hour}).Rollback(left); err != nil || probe.left <= AbortedStatementBound {
		t.Errorf("the rollback has %s left (%v), want the bound of its caller", probe.left, err)
	}
}

func TestTheNamesOfATransactionsConnection(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	execFixture(t, ctx, database, "make the table that the savepoint writes", `create table forms_rows (n int primary key)`)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := savepoint.Exec(ctx, `insert into forms_rows values (1)`); err != nil {
		t.Fatal(err)
	}
	if err := RollbackAndRelease(ctx, savepoint); err != nil {
		t.Fatalf("end the savepoint: %v", err)
	}
	var pid uint32
	var rows int
	if err := tx.QueryRow(ctx, `select pg_backend_pid(), (select count(*) from forms_rows)`).Scan(&pid, &rows); err != nil || rows != 0 {
		t.Fatalf("after the savepoint the table holds %d rows (%v), want none", rows, err)
	}
	if got, status, closed := BackendPID(tx), TxStatus(tx), ConnClosed(tx); got != pid || status != 'T' || closed {
		t.Errorf("an open transaction answers backend %d, status %q and closed %t, want %d, 'T' and false", got, status, closed, pid)
	}
	if _, err := tx.Exec(ctx, `select 1/0`); err == nil || TxStatus(tx) != 'E' {
		t.Errorf("a transaction whose statement failed (%v) answers status %q, want 'E'", err, TxStatus(tx))
	}
	if err := pgxConnOf(tx).Close(ctx); err != nil || !ConnClosed(tx) {
		t.Errorf("a transaction without its connection (%v) answers closed %t, want true", err, ConnClosed(tx))
	}
	if got, status, closed := BackendPID(nil), TxStatus(nil), ConnClosed(nil); got != 0 || status != 'I' || closed {
		t.Errorf("no transaction answers backend %d, status %q and closed %t, want 0, 'I' and false", got, status, closed)
	}
}

func TestALentConnectionGoesBackWithoutItsSessionLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := openTestStore(t).Pool
	const key = int64(727304)
	announce := advisorystore.TryBuildAnnounceSession()
	requireLocks := func(name string, want int) {
		t.Helper()
		var locks int
		if err := pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory'
			and database = (select oid from pg_database where datname = current_database())`).Scan(&locks); err != nil {
			t.Fatalf("%s: count the advisory locks: %v", name, err)
		}
		if locks != want {
			t.Errorf("%s: %d advisory locks stand, want %d", name, locks, want)
		}
	}
	for name, lock := range map[string]struct {
		take func(*JudgedConn) (bool, error)
		free func(*JudgedConn) error
	}{
		"FreeLockAsNew": {
			func(c *JudgedConn) (taken bool, err error) {
				err = c.QueryRow(ctx, `select pg_try_advisory_lock($1)`, key).Scan(&taken)
				return taken, err
			},
			func(c *JudgedConn) error { return FreeLockAsNew(ctx, c.conn, keyUnlock, key) },
		},
		"FreeUnlockAsNew": {
			func(c *JudgedConn) (bool, error) { return announce.Try(ctx, c) },
			func(c *JudgedConn) error { return FreeUnlockAsNew(ctx, c.conn, announce.Unlock()) },
		},
	} {
		held, err := pool.AcquireJudged(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if taken, err := lock.take(held); err != nil || !taken {
			t.Fatalf("%s: the lock is taken %t (%v), want true", name, taken, err)
		}
		requireLocks(name+" while the lock is held", 1)
		if err := lock.free(held); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		requireLocks(name+" once the connection is back", 0)
	}
	lent, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ReleaseAsNew(ctx, lent)
	if held := pool.Stat().AcquiredConns(); held != 0 {
		t.Errorf("%d connections are still lent, want none", held)
	}
}

func TestAWriteAsideFromTheRequestTakesNoneOfItsSteps(t *testing.T) {
	t.Parallel()
	step := func(context.Context, pgx.Tx) error { return errors.New("a step of the request") }
	ctx := WithBeforeRequestWriteCommit(WithBeforeCommit(context.Background(), step), step)
	if beforeCommitOf(ctx, false) == nil || beforeCommitOf(AsideFromRequest(ctx), false) != nil {
		t.Error("AsideFromRequest leaves a step of the request, or the request had none")
	}
}

func TestWithLiteralsWritesEachArgumentIntoTheText(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	text, err := WithLiterals(`select $1::text, '$1', $2::int, $3::text is null -- $4`, "it's", 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	var first, quoted string
	var number int
	var null bool
	if err := openTestStore(t).Pool.QueryRow(ctx, text).Scan(&first, &quoted, &number, &null); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	if first != "it's" || quoted != "$1" || number != 7 || !null {
		t.Errorf("%s reads %q, %q, %d and null %t", text, first, quoted, number, null)
	}
	if _, err := WithLiterals(`select $2`, "one"); err == nil {
		t.Error("a text that names no argument for $2 is written")
	}
}
