package store

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openWatchedTestStore(t *testing.T, maxConns int32, beforeConnect func(context.Context, *pgx.ConnConfig) error) (*Store, <-chan uint64) {
	t.Helper()
	opened := make(chan uint64, 8)
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = maxConns
		config.BeforeConnect = beforeConnect
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		generation, connected := generationOf(config.ConnConfig), config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			opened <- generation.number.Load()
			return connected(ctx, conn)
		}
	})
	return database, opened
}

func endSession(t *testing.T, ctx context.Context, administrator *pgx.Conn, pid uint32) {
	t.Helper()
	var ended bool
	if err := administrator.QueryRow(ctx, `select pg_terminate_backend($1)`, pid).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the session of backend %d: %t, %v", pid, ended, err)
	}
	testwait.Until(t, "the ended backend to leave pg_stat_activity", func() (bool, bool) {
		var running bool
		if err := administrator.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1)`, pid).Scan(&running); err != nil {
			t.Fatal(err)
		}
		return running, !running
	})
}

func awaitSleep[A any](t *testing.T, ctx context.Context, administrator *pgx.Conn, pid uint32, answered <-chan A) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the statement to sleep on the server", "the statement", answered, func() (bool, bool) {
		var asleep bool
		if err := administrator.QueryRow(ctx, `select coalesce(bool_or(wait_event = 'PgSleep'), false)
			from pg_stat_activity where pid = $1`, pid).Scan(&asleep); err != nil {
			t.Fatal(err)
		}
		return asleep, asleep
	})
}

func TestAnEndedConnectionChangesTheGenerationBeforeItsReplacementOpens(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, opened := openWatchedTestStore(t, 1, nil)
	administrator := connectForTest(t, ctx, database)
	var pid uint32
	if err := database.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	before := database.Pool.SessionUseGeneration()
	if first := testwait.Receive(t, "the first connection to open", opened); first != before {
		t.Fatalf("control: the first connection opened under generation %d, and the pool answers %d", first, before)
	}

	endSession(t, ctx, administrator, pid)
	if _, err := database.Pool.Exec(ctx, `select 1`); err == nil {
		t.Fatal("control: a statement on the ended connection answered no error")
	}
	if after := database.Pool.SessionUseGeneration(); after == before {
		t.Errorf("the pool still answers generation %d after its connection broke", after)
	}
	execFixture(t, ctx, database, "read on the replacement", `select 1`)
	if replacement := testwait.Receive(t, "the replacement to open", opened); replacement == before {
		t.Errorf("the replacement opened under generation %d, the one before the break", replacement)
	}
}

func TestALostTransportChangesTheGenerationBeforeItsCallerReadsTheError(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fault := commitfaulttest.New()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.ConnConfig.DialFunc = fault.Wrap(nil)
	})
	const read = `select 'an answer the network lost'`
	execFixture(t, ctx, database, "read before the loss", read)
	before := database.Pool.SessionUseGeneration()

	fault.Arm(commitfaulttest.LostAnswer, read)
	_, err := database.Pool.Exec(ctx, read)
	if _, answered := errors.AsType[*pgconn.PgError](err); err == nil || answered {
		t.Fatalf("control: the statement whose answer was lost returned %v, want a transport error", err)
	}
	if after := database.Pool.SessionUseGeneration(); after == before {
		t.Errorf("the pool still answers generation %d after its connection's transport was lost", after)
	}
	execFixture(t, ctx, database, "read on the replacement", read)
}

func TestAnObservationWhoseConnectionBreaksEndsUnderAnotherGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStoreWithPool(t, poolOf(1))
	administrator := connectForTest(t, ctx, database)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	pid := conn.Conn().PgConn().PID()
	type observation struct {
		err        error
		generation uint64
	}
	before := database.Pool.SessionUseGeneration()
	answered := make(chan observation, 1)
	go func() {
		_, err := conn.Exec(ctx, `select pg_sleep(60)`)
		answered <- observation{err: err, generation: database.Pool.SessionUseGeneration()}
	}()
	awaitSleep(t, ctx, administrator, pid, answered)
	endSession(t, ctx, administrator, pid)

	observed := testwait.Receive(t, "the observation to end with its connection", answered)
	if !ReadSQLState(observed.err).Is(pgerrcode.AdminShutdown) {
		t.Fatalf("control: the observation returned %v, want SQLSTATE %s", observed.err, pgerrcode.AdminShutdown)
	}
	if observed.generation == before {
		t.Errorf("an observation whose connection broke under it ended under generation %d, the one it began under", before)
	}
}

func TestAConnectionToAnotherDatabaseChangesTheGenerationBeforeItServes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	other := openTestStore(t).Pool.Config().ConnConfig.Database
	var moved atomic.Bool
	database, opened := openWatchedTestStore(t, 2, func(_ context.Context, config *pgx.ConnConfig) error {
		if moved.Load() {
			config.Database = other
		}
		return nil
	})
	administrator := connectForTest(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	testwait.Receive(t, "the transaction's connection to open", opened)
	pid := tx.Conn().PgConn().PID()
	before := database.Pool.SessionUseGeneration()

	endSession(t, ctx, administrator, pid)
	moved.Store(true)
	if unnoticed := database.Pool.SessionUseGeneration(); unnoticed != before {
		t.Fatalf("control: the generation went from %d to %d before the open transaction could notice its break", before, unnoticed)
	}
	var serving string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&serving); err != nil || serving != other {
		t.Fatalf("control: the new connection serves %q, %v; want %q", serving, err, other)
	}
	if replacement := testwait.Receive(t, "the connection to the other database to open", opened); replacement == before {
		t.Errorf("a connection to another database opened under generation %d, the one of the database before it", before)
	}
}

func TestEveryPoolOfADatabaseSharesOneGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStoreWithPool(t, poolOf(2))
	administrator := connectForTest(t, ctx, database)
	request, err := OpenRequestPoolForTest(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.OpenRelay(); err != nil {
		t.Fatal(err)
	}
	outbox, err := database.Pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	rooms, err := database.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	copied, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(copied.Close)
	sharers := map[string]*Pool{
		"the system pool":               database.Pool,
		"the request pool":              request,
		"the outbox pool":               outbox,
		"a pool of the system's config": NewPool(copied),
	}

	for _, route := range []struct {
		name string
		pool *pgxpool.Pool
	}{
		{"the system pool", database.Pool.pool},
		{"the request pool", request.pool},
		{"the outbox pool", outbox.pool},
		{"the rooms pool", rooms},
		{"the relay pool", database.Pool.relay.Load()},
		{"a pool of the system's config", copied},
	} {
		conn, err := route.pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a connection of %s: %v", route.name, err)
		}
		before := database.Pool.SessionUseGeneration()
		endSession(t, ctx, administrator, conn.Conn().PgConn().PID())
		_, broken := conn.Exec(ctx, `select 1`)
		conn.Release()
		if broken == nil {
			t.Fatalf("control: a statement on the ended connection of %s answered no error", route.name)
		}
		after := database.Pool.SessionUseGeneration()
		if after == before {
			t.Errorf("a break on %s left generation %d in place", route.name, before)
		}
		if _, err := route.pool.Exec(ctx, `select 1`); err != nil {
			t.Fatalf("read on %s after its break: %v", route.name, err)
		}
		for name, sharer := range sharers {
			if got := sharer.SessionUseGeneration(); got != after {
				t.Errorf("after a break on %s, %s answers generation %d and the system pool %d", route.name, name, got, after)
			}
		}
	}
}

func TestHealthyUseKeepsTheGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStoreWithPool(t, poolOf(3))
	execFixture(t, ctx, database, "open the first connection", `select 1`)
	before := database.Pool.SessionUseGeneration()
	acquire := func() *pgxpool.Conn {
		t.Helper()
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}

	for _, use := range []struct {
		name string
		run  func()
	}{
		{"a statement on an open connection", func() {
			execFixture(t, ctx, database, "read again", `select 1`)
		}},
		{"a statement the server refuses", func() {
			if _, err := database.Pool.Exec(ctx, `select 1 / 0`); !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
				t.Fatalf("control: the refused statement returned %v, want SQLSTATE %s", err, pgerrcode.DivisionByZero)
			}
		}},
		{"an expansion to every connection", func() {
			for _, conn := range []*pgxpool.Conn{acquire(), acquire(), acquire()} {
				conn.Release()
			}
		}},
		{"a retirement of every connection", func() {
			conn := acquire()
			retired := conn.Conn().PgConn()
			conn.Release()
			database.Pool.pool.Reset()
			testwait.Receive(t, "the retired connection to close", retired.CleanupDone())
			execFixture(t, ctx, database, "read on a new connection", `select 1`)
		}},
		{"a login the server refuses", func() {
			config := database.Pool.Config().ConnConfig
			config.Database += "_absent"
			conn, err := pgx.ConnectConfig(ctx, config)
			if err == nil {
				_ = conn.Close(ctx)
			}
			if !ReadSQLState(err).Is(pgerrcode.InvalidCatalogName) {
				t.Fatalf("control: the login to an absent database returned %v, want SQLSTATE %s", err, pgerrcode.InvalidCatalogName)
			}
		}},
	} {
		use.run()
		if after := database.Pool.SessionUseGeneration(); after != before {
			t.Fatalf("%s took the generation from %d to %d", use.name, before, after)
		}
	}
}

func TestAnAbandonedStatementKeepsTheGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStoreWithPool(t, poolOf(1))
	administrator := connectForTest(t, ctx, database)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	session := conn.Conn().PgConn()
	before := database.Pool.SessionUseGeneration()
	abandoned, abandon := context.WithCancel(ctx)
	defer abandon()
	answered := make(chan error, 1)
	go func() {
		_, err := conn.Exec(abandoned, `select pg_sleep(60)`)
		answered <- err
	}()
	awaitSleep(t, ctx, administrator, session.PID(), answered)

	abandon()
	if err := testwait.Receive(t, "the abandoned statement to return", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("control: the abandoned statement returned %v, want %v", err, context.Canceled)
	}
	testwait.Receive(t, "the abandoned connection to finish closing", session.CleanupDone())
	if after := database.Pool.SessionUseGeneration(); after != before {
		t.Errorf("a statement its caller abandoned took the generation from %d to %d", before, after)
	}
}

func TestAConnectionCountsItsFirstTransportFailureAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		read     error
		failures uint64
	}{
		"the server closed the connection": {io.EOF, 1},
		"the network reset the connection": {&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, 1},
		"the network lost the server":      {&net.OpError{Op: "read", Net: "tcp", Err: syscall.ETIMEDOUT}, 1},
		"the call ran out of time":         {&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, 0},
		"this side closed the connection":  {&net.OpError{Op: "read", Net: "tcp", Err: net.ErrClosed}, 0},
	} {
		config, err := PoolConfig("postgres://dispatch@127.0.0.1/dispatch")
		if err != nil {
			t.Fatal(err)
		}
		generation := generationOf(config.ConnConfig)
		received, sent := io.Pipe()
		_ = received.CloseWithError(syscall.EPIPE)
		frontend := config.ConnConfig.BuildFrontend(iotest.ErrReader(tc.read), sent)
		if _, err := frontend.Receive(); err == nil {
			t.Fatalf("control: %s: the read answered no error", name)
		}
		if got := generation.number.Load(); got != tc.failures {
			t.Errorf("%s: the read counted %d transport failures, want %d", name, got, tc.failures)
		}
		frontend.Send(&pgproto3.Terminate{})
		if err := frontend.Flush(); err == nil {
			t.Fatalf("control: %s: the write answered no error", name)
		}
		if got := generation.number.Load(); got != 1 {
			t.Errorf("%s, and then a write failed: the connection counted %d transport failures, want 1", name, got)
		}
	}
}

func TestTheWatchRunsEachInheritedHookOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	var frontends, refusals, connects atomic.Int64
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 1
		buildFrontend, keepsOpen, connected := config.ConnConfig.BuildFrontend, config.ConnConfig.OnPgError, config.AfterConnect
		config.ConnConfig.BuildFrontend = func(in io.Reader, out io.Writer) *pgproto3.Frontend {
			frontends.Add(1)
			return buildFrontend(in, out)
		}
		config.ConnConfig.OnPgError = func(conn *pgconn.PgConn, refused *pgconn.PgError) bool {
			refusals.Add(1)
			return keepsOpen(conn, refused)
		}
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			connects.Add(1)
			return connected(ctx, conn)
		}
		new(databaseGeneration).watch(config.ConnConfig)
	})
	if _, err := database.Pool.Exec(ctx, `select 1 / 0`); !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
		t.Fatalf("control: the refused statement returned %v, want SQLSTATE %s", err, pgerrcode.DivisionByZero)
	}
	execFixture(t, ctx, database, "read on the connection that answered the refusal", `select 1`)
	got := [...]int64{frontends.Load(), refusals.Load(), connects.Load()}
	if want := [...]int64{1, 1, 1}; got != want {
		t.Errorf("one connection and one refused statement ran BuildFrontend, OnPgError and AfterConnect %v times, want %v", got, want)
	}
}

func TestTheWatchKeepsAConnectionOpenWithoutAnErrorHandlerAsPgconnDoes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.ConnConfig.OnPgError = nil
		new(databaseGeneration).watch(config.ConnConfig)
	})
	administrator := connectForTest(t, ctx, database)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	before := database.Pool.SessionUseGeneration()
	if _, err := conn.Exec(ctx, `select 1 / 0`); !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
		t.Fatalf("a refused statement returned %v, want SQLSTATE %s", err, pgerrcode.DivisionByZero)
	}
	if _, err := conn.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("the connection did not outlive a refused statement: %v", err)
	}
	if after := database.Pool.SessionUseGeneration(); after != before {
		t.Fatalf("a refused statement took the generation from %d to %d", before, after)
	}

	endSession(t, ctx, administrator, conn.Conn().PgConn().PID())
	if _, err := conn.Exec(ctx, `select 1`); err == nil {
		t.Fatal("control: a statement on the ended connection answered no error")
	}
	if after := database.Pool.SessionUseGeneration(); after == before {
		t.Errorf("the pool still answers generation %d after its connection broke", after)
	}
}

func TestAPoolOutsideTheWatchNeverRepeatsAGeneration(t *testing.T) {
	t.Parallel()
	for name, configure := range map[string]func(*pgx.ConnConfig){
		"a config that nothing watches":    func(*pgx.ConnConfig) {},
		"a config without a BuildFrontend": func(config *pgx.ConnConfig) { config.BuildFrontend = nil },
	} {
		config, err := pgxpool.ParseConfig("postgres://dispatch@127.0.0.1/dispatch")
		if err != nil {
			t.Fatal(err)
		}
		configure(config.ConnConfig)
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		unwatched := NewPool(pool)
		if first, second := unwatched.SessionUseGeneration(), unwatched.SessionUseGeneration(); first == second {
			t.Errorf("a pool of %s answered generation %d twice, so a verdict over it could hold", name, first)
		}
	}
}
