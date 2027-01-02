package store

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// The pool refuses a second connection to a caller that already holds one of its transactions:
// that acquisition is what deadlocks the pool once every connection is held by a writer waiting
// on a lock. A caller that needs a connection of its own opens it elsewhere - the document
// rooms pool - and a caller that only needs to read does it through its transaction.
func TestPoolRefusesASecondConnectionInsideATransaction(t *testing.T) {
	t.Parallel()
	// The health probe reads the applied schema version, which openTestStore's copy carries.
	database := openTestStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}
	defer tx.Rollback(ctx)

	var one int
	if err := tx.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatalf("read through the transaction: %v", err)
	}
	if _, err := database.Pool.Query(ctx, "select 1"); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("pool query inside a transaction: %v, want ErrNestedAcquire", err)
	}
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("pool row read inside a transaction: %v, want ErrNestedAcquire", err)
	}
	if _, err := database.Pool.Exec(ctx, "select 1"); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("pool statement inside a transaction: %v, want ErrNestedAcquire", err)
	}
	if _, err := database.Pool.Begin(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("second transaction: %v, want ErrNestedAcquire", err)
	}
	if _, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("second transaction with options: %v, want ErrNestedAcquire", err)
	}
	// Healthy is the deliberate exception: it probes its own pool, so it cannot close the
	// cycle the guard prevents and must answer even for a caller holding a connection.
	if _, err := database.Pool.HealthyOn(ctx, nil); err != nil {
		t.Fatalf("health probe inside a transaction: %v, want success", err)
	}
	if _, err := database.Pool.Acquire(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("connection acquired inside a transaction: %v, want ErrNestedAcquire", err)
	}
	if err := database.Pool.AcquireFunc(ctx, func(*pgxpool.Conn) error {
		return nil
	}); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("connection acquired for a function inside a transaction: %v, want ErrNestedAcquire", err)
	}
	if _, err := database.Pool.CopyFrom(ctx, pgx.Identifier{"schema_migrations"}, []string{"version"},
		pgx.CopyFromRows(nil)); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("copy inside a transaction: %v, want ErrNestedAcquire", err)
	}
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	if err := database.Pool.SendBatch(ctx, batch).Close(); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("batch inside a transaction: %v, want ErrNestedAcquire", err)
	}

	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatalf("pool read after the transaction ended: %v", err)
	}
}

// An open cursor is a held connection too: pgx hands it back when the rows close, so work
// inside the loop competes with the caller's own cursor for the pool.
func TestPoolRefusesASecondConnectionInsideAnOpenCursor(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())

	rows, err := database.Pool.Query(ctx, "select generate_series(1, 3)")
	if err != nil {
		t.Fatalf("open the cursor: %v", err)
	}
	// A cursor a failed assertion left open holds its connection, and t.Cleanup's pool close
	// waits for it: without this the test would hang the package instead of naming itself.
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("read the first row: %v", rows.Err())
	}
	var one int
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("pool read inside an open cursor: %v, want ErrNestedAcquire", err)
	}
	if _, err := database.Pool.Exec(ctx, "select 1"); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("pool statement inside an open cursor: %v, want ErrNestedAcquire", err)
	}
	if _, err := database.Pool.Begin(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("transaction inside an open cursor: %v, want ErrNestedAcquire", err)
	}

	rows.Close()
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatalf("pool read after the cursor closed: %v", err)
	}

	drained, err := database.Pool.Query(ctx, "select generate_series(1, 2)")
	if err != nil {
		t.Fatalf("open the second cursor: %v", err)
	}
	defer drained.Close()
	for drained.Next() {
	}
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatalf("pool read after the cursor ran out: %v", err)
	}

	// pgx treats a scan failure as fatal: it closes the rows and hands the connection back,
	// so the mark has to go back with it. A null array element is a value the destination
	// cannot take.
	failing, err := database.Pool.Query(ctx, "select array['a', null]::text[]")
	if err != nil {
		t.Fatalf("open the third cursor: %v", err)
	}
	defer failing.Close()
	if !failing.Next() {
		t.Fatalf("read the first row of the third cursor: %v", failing.Err())
	}
	var elements []string
	if err := failing.Scan(&elements); err == nil {
		t.Fatal("scanned a null array element into []string, want a scan failure")
	}
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatalf("pool read after a scan error closed the cursor: %v", err)
	}
}

// A cursor releases its connection once. A drained cursor closed later must not clear the mark
// of whatever holds a connection by then - here a transaction opened after the drain, which
// would otherwise be free to take a second connection and wedge the pool.
func TestClosingADrainedCursorLeavesALaterHolderMarked(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())

	rows, err := database.Pool.Query(ctx, "select generate_series(1, 2)")
	if err != nil {
		t.Fatalf("open the cursor: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction after the drain: %v", err)
	}
	defer tx.Rollback(ctx)

	var one int
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("pool read inside the transaction: %v, want ErrNestedAcquire", err)
	}
	rows.Close()
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("pool read after the drained cursor closed: %v, want ErrNestedAcquire", err)
	}
}

// A durable document append holds its connection directly, outside any transaction of this
// pool's, and takes the room's advisory lock on it. A second connection under that is the same
// deadlock, so the same refusal covers it.
func TestPoolRefusesASecondConnectionWhileOneIsHeld(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx, release := poolguard.HoldsConnection(context.Background())

	var one int
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("pool read while a connection is held: %v, want ErrNestedAcquire", err)
	}

	release()
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatalf("pool read after the connection was released: %v", err)
	}
}

// Reads a caller runs side by side each take one connection: each read's context carries a hold
// mark of its own, so one read's open cursor does not refuse the other, while each is still
// refused a second connection of its own, and a caller already holding one is refused them all.
func TestConcurrentReadsEachHoldOneConnection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())

	first, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		t.Fatalf("first read's context: %v", err)
	}
	second, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		t.Fatalf("second read's context: %v", err)
	}
	rows, err := database.Pool.Query(first, "select generate_series(1, 2)")
	if err != nil {
		t.Fatalf("first read's cursor: %v", err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("first read's first row: %v", rows.Err())
	}
	var one int
	if err := database.Pool.QueryRow(second, "select 1").Scan(&one); err != nil {
		t.Fatalf("second read beside the first's open cursor: %v, want it served", err)
	}
	if err := database.Pool.QueryRow(first, "select 1").Scan(&one); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("a second connection under the first read's cursor: %v, want ErrNestedAcquire", err)
	}
	if err := database.Pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatalf("the caller's own read beside its reads: %v, want it served", err)
	}
	rows.Close()

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := poolguard.ForConcurrentRead(ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("concurrent reads under an open transaction: %v, want ErrNestedAcquire", err)
	}
}

// ReadSideBySide answers the first error, and ends the reads beside it: a read still running is
// handed the group's cancelled context, and the call waits for it before it answers. A delivery
// route that read through it with the error dropped would answer an empty window as if it were
// read, and one whose failed read left its sibling running would hold the request until the
// sibling's own end.
func TestReadSideBySideAnswersTheFirstErrorAndEndsTheOtherReads(t *testing.T) {
	t.Parallel()
	failed := errors.New("the first read failed")
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	sibling := make(chan error, 1)
	answered := make(chan error, 1)
	go func() {
		answered <- poolguard.ReadSideBySide(ctx,
			func(context.Context) error { return failed },
			func(ctx context.Context) error {
				<-ctx.Done()
				sibling <- ctx.Err()
				return ctx.Err()
			})
	}()
	if err := testwait.Receive(t, "ReadSideBySide's answer", answered); !errors.Is(err, failed) {
		t.Fatalf("ReadSideBySide = %v, want the first read's error", err)
	}
	if err := testwait.Receive(t, "the end of the read beside the failed one", sibling); !errors.Is(err, context.Canceled) {
		t.Fatalf("the read beside the failed one ended with %v, want context.Canceled from the failed read's group", err)
	}
}

// ReadSideBySide refuses a caller that already holds a connection before any read starts, as
// ForConcurrentRead refuses it.
func TestReadSideBySideRefusesACallerHoldingAConnectionBeforeAnyRead(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	var started atomic.Int32
	read := func(context.Context) error { started.Add(1); return nil }
	if err := poolguard.ReadSideBySide(ctx, read, read); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("ReadSideBySide under an open transaction = %v, want ErrNestedAcquire", err)
	}
	if n := started.Load(); n != 0 {
		t.Fatalf("%d reads started before the refusal, want none", n)
	}
}

// Each read ReadSideBySide runs holds a mark of its own: one read's open cursor refuses the other
// read no connection, where reads that shared the caller's mark would refuse it ErrNestedAcquire.
func TestReadSideBySideGivesEachReadAMarkOfItsOwn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	opened, served := make(chan struct{}), make(chan struct{})
	err := poolguard.ReadSideBySide(ctx,
		func(ctx context.Context) error {
			rows, err := database.Pool.Query(ctx, "select generate_series(1, 2)")
			if err != nil {
				return err
			}
			defer rows.Close()
			if !rows.Next() {
				return rows.Err()
			}
			close(opened)
			select {
			case <-served:
			case <-ctx.Done():
			}
			return nil
		},
		func(ctx context.Context) error {
			select {
			case <-opened:
			case <-ctx.Done():
				return ctx.Err()
			}
			var one int
			err := database.Pool.QueryRow(ctx, "select 1").Scan(&one)
			close(served)
			return err
		})
	if err != nil {
		t.Fatalf("two reads side by side, the first holding its cursor open: %v, want both served", err)
	}
}

// A goroutine that runs on beside the caller that started it - room sync's lanes, a broadcast's
// detached delivery - takes a hold mark of its own, which nothing its starter does can set: a
// transaction the starter opens later, on the mark the goroutine would otherwise have shared,
// must not refuse that goroutine a connection.
func TestAConcurrentWorkerKeepsAMarkOfItsOwn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	starter := poolguard.WithTransactionTracking(context.Background())

	worker := poolguard.ForConcurrentWorker(starter)
	tx, err := database.Pool.Begin(starter)
	if err != nil {
		t.Fatalf("the starter's transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	var one int
	if err := database.Pool.QueryRow(worker, "select 1").Scan(&one); err != nil {
		t.Fatalf("the worker's read beside its starter's transaction: %v, want it served", err)
	}
	if _, err := poolguard.ForConcurrentRead(worker); err != nil {
		t.Fatalf("a read of the worker's own: %v, want it served", err)
	}
	workerTx, err := database.Pool.Begin(worker)
	if err != nil {
		t.Fatalf("the worker's own transaction: %v", err)
	}
	defer workerTx.Rollback(context.Background())
	if err := database.Pool.QueryRow(worker, "select 1").Scan(&one); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("a second connection under the worker's own transaction: %v, want ErrNestedAcquire", err)
	}
}

func TestListenerIsServedWhileTheSharedPoolIsFullyAcquired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := openTestStore(t).Pool.Config().Copy()
	config.MaxConns = 4
	shared, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a four-connection shared pool: %v", err)
	}
	database := &Store{Pool: NewPool(shared)}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the four-connection shared pool to come back, so the pool closes", database.Pool.Close)
	})
	held := make([]*pgxpool.Conn, 0, database.Pool.Config().MaxConns)
	for range database.Pool.Config().MaxConns {
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a shared connection: %v", err)
		}
		held = append(held, conn)
	}
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	if stat := database.Pool.Stat(); stat.AcquiredConns() != stat.MaxConns() {
		t.Fatalf("shared pool holds %d of %d connections, want all", stat.AcquiredConns(), stat.MaxConns())
	}

	for round := range 2 {
		waitCtx := testwait.Context(t)
		listener, err := database.Pool.Listener(waitCtx)
		if err != nil {
			t.Fatalf("round %d: Listener with the shared pool fully acquired: %v", round, err)
		}
		if _, err := listener.Exec(waitCtx, "listen pool_listener_test"); err != nil {
			t.Fatalf("round %d: listen: %v", round, err)
		}
		if _, err := held[0].Exec(waitCtx, "select pg_notify('pool_listener_test', 'ping')"); err != nil {
			t.Fatalf("round %d: notify: %v", round, err)
		}
		notification, err := listener.WaitForNotification(waitCtx)
		if err != nil || notification.Payload != "ping" {
			t.Fatalf("round %d: notification = %+v, %v; want payload ping", round, notification, err)
		}
		if err := listener.Close(waitCtx); err != nil {
			t.Fatalf("round %d: close: %v", round, err)
		}
	}
}

// callerLeavesDuringLogin asks Listener for a connection whose login is held, ends the caller's
// context, lets the login finish, and returns the store and the backend of that login.
func callerLeavesDuringLogin(t *testing.T, ctx context.Context, leave func(), want error) (*Store, uint32) {
	t.Helper()
	abandoned, release := make(chan uint32, 1), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	var hold atomic.Bool
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		connected := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if hold.CompareAndSwap(true, false) {
				abandoned <- conn.PgConn().PID()
				<-release
			}
			return connected(ctx, conn)
		}
	})
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the store's pools to come back, so they close", database.Pool.Close)
	})
	listen, err := database.Pool.listenerPool()
	if err != nil {
		t.Fatalf("open the listener pool: %v", err)
	}

	hold.Store(true)
	ended := make(chan error, 1)
	go func() {
		_, err := database.Pool.Listener(ctx)
		ended <- err
	}()
	pid := testwait.Receive(t, "the first dial to log in", abandoned)
	leave()
	if err := testwait.Receive(t, "Listener to end once its caller left", ended); !errors.Is(err, want) {
		t.Fatalf("Listener whose caller left: %v, want %v", err, want)
	}
	letGo()
	testwait.Until(t, "the abandoned dial to end", func() (int32, bool) {
		stat := listen.Stat()
		dialing := stat.ConstructingConns() + stat.AcquiredConns()
		return dialing, dialing == 0
	})
	return database, pid
}

// The connection that a cancelled caller's dial opens is closed, unless another caller already
// waits and the dial ends before the pool is reset: that caller can get it.
func TestListenerHandsOutNoConnectionOfACancelledCaller(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	database, pid := callerLeavesDuringLogin(t, ctx, cancel, context.Canceled)

	listener, err := database.Pool.Listener(testwait.Context(t))
	if err != nil {
		t.Fatalf("Listener after a caller was cancelled: %v", err)
	}
	defer listener.Close(context.Background())
	if got := listener.PgConn().PID(); got == pid {
		t.Fatalf("Listener handed out backend %d, which a cancelled caller had dialled, want a new one", got)
	}
}

// timedContext runs out of time when its channel closes.
type timedContext struct {
	context.Context
	over <-chan struct{}
}

func (c timedContext) Done() <-chan struct{} { return c.over }

func (c timedContext) Err() error {
	select {
	case <-c.over:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// A caller with a time limit gets a connection even while each login takes longer than the limit:
// its next call takes the one that its last dial opened.
func TestListenerKeepsTheConnectionOfACallerWhoseTimeRanOut(t *testing.T) {
	t.Parallel()
	over := make(chan struct{})
	database, pid := callerLeavesDuringLogin(t, timedContext{t.Context(), over}, func() { close(over) }, context.DeadlineExceeded)

	listener, err := database.Pool.Listener(testwait.Context(t))
	if err != nil {
		t.Fatalf("Listener after a caller's time ran out: %v", err)
	}
	defer listener.Close(context.Background())
	if got := listener.PgConn().PID(); got != pid {
		t.Fatalf("Listener handed out backend %d, want %d, whose login outlasted the last caller's time", got, pid)
	}
}

// RoomAppends hands out connections of a pool of its own: a connection taken there is not one of
// the shared pool's, names itself dispatch-room-appends to Postgres, and is counted by Use, which
// the process drain waits on (cmd/dispatch's waitUntilIdle) before it closes the pool. A rooms
// connection names itself dispatch-rooms, so pg_stat_activity tells a load from a room's append
// and both from a request.
func TestRoomAppendsIsAPoolOfItsOwnThatUseCounts(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	appends, err := database.Pool.RoomAppends()
	if err != nil {
		t.Fatalf("open the room-appends pool: %v", err)
	}
	if again, err := database.Pool.RoomAppends(); err != nil || again != appends {
		t.Fatalf("a second RoomAppends = %p, %v; want the pool the first opened, %p", again, err, appends)
	}
	if got, want := appends.Config().MaxConns, int32(roomAppendsPoolSize); got != want {
		t.Fatalf("room-appends pool holds at most %d connections, want %d", got, want)
	}

	sharedAcquires := database.Pool.Stat().AcquireCount()
	before := database.Pool.Use()
	conn, err := appends.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a room-appends connection: %v", err)
	}
	released := false
	defer func() {
		if !released {
			conn.Release()
		}
	}()
	var name string
	if err := conn.QueryRow(ctx, "select current_setting('application_name')").Scan(&name); err != nil {
		t.Fatalf("read the room-appends connection's application name: %v", err)
	}
	if name != roomAppendsApplicationName {
		t.Fatalf("room-appends connection's application_name = %q, want %q", name, roomAppendsApplicationName)
	}
	if got := database.Pool.Stat().AcquireCount(); got != sharedAcquires {
		t.Fatalf("a room-appends connection took %d connections of the shared pool, want none", got-sharedAcquires)
	}
	if use := database.Pool.Use(); use.InUse != before.InUse+1 {
		t.Fatalf("Use counts %d connections in use with one room-appends connection held, want %d", use.InUse, before.InUse+1)
	}
	conn.Release()
	released = true
	if use := database.Pool.Use(); use.InUse != before.InUse || use.Returned != before.Returned+1 {
		t.Fatalf("after the room-appends connection's release Use = %+v, want %d in use and %d returned",
			use, before.InUse, before.Returned+1)
	}

	rooms, err := database.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the rooms pool: %v", err)
	}
	if err := rooms.QueryRow(ctx, "select current_setting('application_name')").Scan(&name); err != nil {
		t.Fatalf("read the rooms connection's application name: %v", err)
	}
	if name != roomsApplicationName {
		t.Fatalf("rooms connection's application_name = %q, want %q", name, roomsApplicationName)
	}
}

// Close waits for every connection in use to come back, and the health probe answers for as long
// as it waits: a caller waiting on Close (cmd/dispatch's closePool) asks it whether the connection
// it waits on will ever come back. Use keeps counting that connection, and once Close has returned
// the health probe's pool has closed too.
func TestHealthyAnswersWhileCloseWaitsForAConnectionInUse(t *testing.T) {
	t.Parallel()
	// The health probe reads the applied schema version, which openTestStore's copy carries.
	database := openTestStore(t)
	ctx := context.Background()
	held, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a shared connection: %v", err)
	}
	released := false
	defer func() {
		if !released {
			held.Release()
		}
	}()

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		database.Pool.Close()
	}()
	// Close refuses the other separate pools from the moment it begins.
	testwait.Until(t, "Close to begin, which Rooms shows by answering ErrPoolClosed", func() (error, bool) {
		_, err := database.Pool.Rooms()
		return err, errors.Is(err, ErrPoolClosed)
	})
	if _, err := database.Pool.HealthyOn(ctx, nil); err != nil {
		t.Fatalf("health probe while Close waits for a connection in use: %v, want an answer", err)
	}
	if use := database.Pool.Use(); use.InUse != 1 {
		t.Fatalf("Use counts %d connections in use while Close waits for the one held, want 1", use.InUse)
	}
	select {
	case <-closed:
		t.Fatal("Close returned with a connection still in use")
	default:
	}

	held.Release()
	released = true
	testwait.Receive(t, "Close to return once the connection in use came back", closed)
	if _, err := database.Pool.HealthyOn(ctx, nil); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("health probe after Close: %v, want ErrPoolClosed", err)
	}
}

// The event log's safe horizon observes on a pool of its own: with every shared connection held,
// as under request load, an observation - the shape of the batch events.Horizon sends, one short
// transaction that takes a transaction id and then reads pg_locks for the event writers - and the
// stall diagnosis's single-row read are still served. Queued behind the shared pool, the
// observation holds back the live stream and the other readers that read up to the safe horizon for
// as long as the requests ahead of it take.
func TestHorizonIsServedWhileTheSharedPoolIsFullyAcquired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := openTestStore(t).Pool.Config().Copy()
	config.MaxConns = 4
	shared, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a four-connection shared pool: %v", err)
	}
	database := &Store{Pool: NewPool(shared)}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the four-connection shared pool to come back, so the pool closes", database.Pool.Close)
	})
	held := make([]*pgxpool.Conn, 0, database.Pool.Config().MaxConns)
	for range database.Pool.Config().MaxConns {
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a shared connection: %v", err)
		}
		held = append(held, conn)
	}
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	if stat := database.Pool.Stat(); stat.AcquiredConns() != stat.MaxConns() {
		t.Fatalf("shared pool holds %d of %d connections, want all", stat.AcquiredConns(), stat.MaxConns())
	}

	horizon, err := database.Pool.Horizon()
	if err != nil {
		t.Fatalf("open the horizon pool: %v", err)
	}
	for round := range 2 {
		waitCtx := testwait.Context(t)
		batch := &pgx.Batch{}
		batch.Queue(`begin`)
		batch.Queue(`select pg_current_xact_id()::text`)
		batch.Queue(`select count(*) from pg_locks`)
		batch.Queue(`commit`)
		results := horizon.SendBatch(waitCtx, batch)
		var xid string
		var locks int64
		_, err := results.Exec()
		if err == nil {
			err = results.QueryRow().Scan(&xid)
		}
		if err == nil {
			err = results.QueryRow().Scan(&locks)
		}
		if err == nil {
			_, err = results.Exec()
		}
		if closeErr := results.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			t.Fatalf("round %d: observation with the shared pool fully acquired: %v", round, err)
		}
		var backends int
		if err := horizon.QueryRow(waitCtx, "select count(*) from pg_stat_activity").Scan(&backends); err != nil {
			t.Fatalf("round %d: diagnosis read with the shared pool fully acquired: %v", round, err)
		}
	}
}

// A refusal is keyed and logged by the call site that asked for the connection: one caller
// tripping the guard in a loop logs its stack once, and another caller still logs its own.
// Leaving Begin's guard to BeginTx, instead of to the unexported begin both entry points share,
// records Begin's own frame instead, which is no call site at all - every caller the compiler
// gives no inlined copy of Begin, a transaction opened through an interface (refs.Pool) among
// them, then shares that single key and only the first of them ever logs a stack.
//
//nolint:paralleltest // it clears and reads the process's loggedSites and swaps the default logger (logtest.SetDefault) to count the refusal lines, both of which every refusal in the process writes.
func TestEachBeginRefusalIsKeyedToItsCaller(t *testing.T) {
	database := openTestStore(t)
	// The guard logs each call site once per process, so a repeat run has nothing left to log.
	loggedSites.Clear()
	ctx, release := poolguard.HoldsConnection(context.Background())
	defer release()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))

	if _, err := beginFromOneSite(ctx, database.Pool); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("transaction from the first call site: %v, want ErrNestedAcquire", err)
	}
	if _, err := beginFromAnotherSite(ctx, database.Pool); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("transaction from the second call site: %v, want ErrNestedAcquire", err)
	}

	refusals := 0
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "second pooled connection requested while one is held") {
			refusals++
		}
	}
	if refusals != 2 {
		t.Fatalf("refusals logged = %d, want one per call site:\n%s", refusals, logs.String())
	}
	sites := refusalSites()
	for _, want := range []string{"beginFromOneSite", "beginFromAnotherSite"} {
		if !slices.ContainsFunc(sites, func(site string) bool { return strings.HasSuffix(site, want) }) {
			t.Errorf("refusals keyed to %v, want one keyed to %s", sites, want)
		}
	}
}

// refusalSites names the function of every call site the guard has logged a refusal for.
func refusalSites() []string {
	var sites []string
	loggedSites.Range(func(key, _ any) bool {
		frame, _ := runtime.CallersFrames([]uintptr{key.(uintptr)}).Next()
		sites = append(sites, frame.Function)
		return true
	})
	return sites
}

func beginFromOneSite(ctx context.Context, pool *Pool) (pgx.Tx, error) {
	return pool.Begin(ctx)
}

func beginFromAnotherSite(ctx context.Context, pool *Pool) (pgx.Tx, error) {
	return pool.Begin(ctx)
}

// A transaction's BeforeCommit step that fails rolls the transaction back before its COMMIT is
// sent, and Commit answers the step's failure as *BeforeCommitError, with the step's own error
// reachable and its message kept, so a caller tells it from a COMMIT that ran. That holds for a
// step the caller's deadline ends while its statement waits, which pgx reports as sent
// (pgconn.SafeToRetry false), the shape a bounded write's commit step meets at its bound. A
// COMMIT that Postgres refuses after a step that passed is no BeforeCommitError.
func TestAFailedCommitStepIsToldFromACommitThatRan(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if _, err := database.Pool.Exec(context.Background(),
		`create table commit_step_probe (id int unique deferrable initially deferred)`); err != nil {
		t.Fatalf("create the probe table: %v", err)
	}
	probeRows := func(t *testing.T) int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from commit_step_probe`).Scan(&rows); err != nil {
			t.Fatalf("count the probe table's rows: %v", err)
		}
		return rows
	}
	errStep := errors.New("the commit step failed")
	for _, row := range []struct {
		name       string
		step       BeforeCommit
		timeout    time.Duration
		stepFailed bool
		want       func(error) bool
	}{
		{
			name:       "a step that fails",
			step:       func(context.Context, pgx.Tx) error { return errStep },
			stepFailed: true,
			want:       func(err error) bool { return errors.Is(err, errStep) && err.Error() == errStep.Error() },
		},
		{
			name: "a step the deadline ends while its statement waits",
			step: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select pg_sleep(2)`)
				return err
			},
			timeout:    200 * time.Millisecond,
			stepFailed: true,
			want: func(err error) bool {
				return errors.Is(err, context.DeadlineExceeded) && !pgconn.SafeToRetry(err)
			},
		},
		{
			name: "a step that passes before a COMMIT Postgres refuses",
			step: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `insert into commit_step_probe values (1)`)
				return err
			},
			stepFailed: false,
			want: func(err error) bool {
				return ReadSQLState(err).Is(pgerrcode.UniqueViolation)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := WithBeforeCommit(context.Background(), row.step)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(ctx, `insert into commit_step_probe values (1)`); err != nil {
				t.Fatalf("write the probe row: %v", err)
			}
			commit := ctx
			if row.timeout > 0 {
				var cancel context.CancelFunc
				commit, cancel = context.WithTimeout(ctx, row.timeout)
				defer cancel()
			}
			err = tx.Commit(commit)
			var stepFailed *BeforeCommitError
			if errors.As(err, &stepFailed) != row.stepFailed || !row.want(err) {
				t.Fatalf("Commit = %v (%T), want a BeforeCommitError: %t, and the error the row names", err, err, row.stepFailed)
			}
			if !CommitStoredNothing(err) {
				t.Fatalf("CommitStoredNothing(%v) = false, want true: PostgreSQL refused the COMMIT or never got it", err)
			}
			if rows := probeRows(t); rows != 0 {
				t.Fatalf("the probe table holds %d rows after a commit that failed, want none", rows)
			}
		})
	}
}

func TestOnlyACommitErrorFromBeforeTheCommitProvesNothingStored(t *testing.T) {
	t.Parallel()
	answered := func(severity, code string) error {
		return &pgconn.PgError{Severity: severity, SeverityUnlocalized: severity, Code: code}
	}
	for _, row := range []struct {
		err    error
		proves bool
	}{
		{answered("ERROR", pgerrcode.ForeignKeyViolation), true},
		{answered("ERROR", pgerrcode.SerializationFailure), true},
		{answered("ERROR", pgerrcode.ObjectNotInPrerequisiteState), true},
		{answered("ERROR", pgerrcode.LockNotAvailable), true},
		{answered("ERROR", pgerrcode.RaiseException), true},
		{answered("ERROR", pgerrcode.QueryCanceled), true},
		{answered("ERROR", pgerrcode.StatementCompletionUnknown), false},
		{answered("ERROR", pgerrcode.InsufficientPrivilege), false},
		{answered("ERROR", pgerrcode.OutOfMemory), false},
		{answered("ERROR", pgerrcode.IOError), false},
		{answered("ERROR", pgerrcode.InternalError), false},
		{answered("FATAL", pgerrcode.AdminShutdown), false},
		{context.Canceled, false},
		{io.ErrUnexpectedEOF, false},
	} {
		if got := CommitStoredNothing(row.err); got != row.proves {
			t.Errorf("CommitStoredNothing(%v) = %t, want %t", row.err, got, row.proves)
		}
	}
}

func TestAClientEndedBeforeCommitRollsBackWithoutRunningItsSteps(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if _, err := database.Pool.Exec(context.Background(), `create table stopped_commit_probe (id int)`); err != nil {
		t.Fatalf("create the probe table: %v", err)
	}
	written, resume := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	var steps atomic.Int32
	request := aborttest.Serve(t, func(ctx context.Context) error {
		ctx = WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
			steps.Add(1)
			return nil
		})
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(ctx, `insert into stopped_commit_probe values (1)`); err != nil {
			return err
		}
		close(written)
		<-resume
		return tx.Commit(ctx)
	})
	testwait.Receive(t, "the request's write to finish before COMMIT", written)
	request.End()
	close(resume)
	err := request.Answer(t, "the request stopped before COMMIT")
	if !errors.Is(err, context.Canceled) || errors.Unwrap(err) == nil || err.Error() != context.Canceled.Error() {
		t.Fatalf("Commit = %v (%T), want a wrapped cancellation with its original message", err, err)
	}
	var notSent *CommitNotSentError
	if !errors.As(err, &notSent) || !CommitStoredNothing(err) {
		t.Fatalf("Commit = %v (%T), want proof that COMMIT was never sent", err, err)
	}
	var stepFailed *BeforeCommitError
	if errors.As(err, &stepFailed) || steps.Load() != 0 {
		t.Fatalf("the stopped request ran %d commit steps or reported a failed step: %v", steps.Load(), err)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from stopped_commit_probe`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("probe rows = %d (%v), want none after the rollback", rows, err)
	}
}

func TestCommitOnACanceledContextOutsideARequestProvesItWasNotSent(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(context.Background(), `create table canceled_commit_probe (id int)`); err != nil {
		t.Fatalf("create the probe table: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `insert into canceled_commit_probe values (1)`); err != nil {
		t.Fatalf("write the probe row: %v", err)
	}
	cancel()
	err = tx.Commit(ctx)
	if !errors.Is(err, context.Canceled) || err.Error() != context.Canceled.Error() {
		t.Fatalf("Commit = %v (%T), want the cancellation with its original message", err, err)
	}
	var notSent *CommitNotSentError
	if !errors.As(err, &notSent) || !CommitStoredNothing(err) {
		t.Fatalf("Commit = %v (%T), want proof that COMMIT was never sent", err, err)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from canceled_commit_probe`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("probe rows = %d (%v), want none after the rollback", rows, err)
	}
}

func TestACommitRunsItsLastCheckAfterEachStepAndBesideTheCheckOfWhatItRead(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	refused := errors.New("the check refuses")
	for _, row := range []struct {
		name    string
		refuses string
		ran     []string
	}{
		{"both pass", "", []string{"step", "last", "read"}},
		{"the last check refuses", "last", []string{"step", "last"}},
		{"the check of what was read refuses", "read", []string{"step", "last", "read"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var ran []string
			check := func(name string) func() error {
				return func() error {
					if ran = append(ran, name); name == row.refuses {
						return refused
					}
					return nil
				}
			}
			ctx := WithBeforeCommit(t.Context(), func(context.Context, pgx.Tx) error { return check("step")() })
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `create table last_check_probe (id integer)`); err != nil {
				t.Fatal(err)
			}
			err = tx.Commit(WithLastCheck(WithCommitCheck(ctx, check("read")), check("last")))
			if !slices.Equal(ran, row.ran) || errors.Is(err, refused) != (row.refuses != "") {
				t.Errorf("the commit ran %q and ended with %v, want %q and a refusal: %t", ran, err, row.ran, row.refuses != "")
			}
			var stored bool
			if err := database.Pool.QueryRow(t.Context(), `select to_regclass('last_check_probe') is not null`).Scan(&stored); err != nil || stored != (row.refuses == "") {
				t.Errorf("the transaction is stored: %t (%v), want %t", stored, err, row.refuses == "")
			}
			if _, err := database.Pool.Exec(t.Context(), `drop table if exists last_check_probe`); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A layer that installs its commit step inside another's keeps both: the step already on the
// context runs first, an error from it ends the commit before the later step, and
// AsideFromRequest takes every step off.
func TestWithBeforeCommitKeepsTheStepAlreadyOnTheContext(t *testing.T) {
	t.Parallel()
	var ran []string
	step := func(name string, err error) BeforeCommit {
		return func(context.Context, pgx.Tx) error {
			ran = append(ran, name)
			return err
		}
	}
	stepOf := func(ctx context.Context) BeforeCommit {
		got, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
		return got
	}

	both := WithBeforeCommit(WithBeforeCommit(context.Background(), step("outer", nil)), step("inner", nil))
	if err := stepOf(both)(context.Background(), nil); err != nil || !slices.Equal(ran, []string{"outer", "inner"}) {
		t.Fatalf("the chained steps ran %q with error %v, want outer then inner and no error", ran, err)
	}

	ran = nil
	refused := errors.New("the outer step refuses")
	stopped := WithBeforeCommit(WithBeforeCommit(context.Background(), step("outer", refused)), step("inner", nil))
	if err := stepOf(stopped)(context.Background(), nil); !errors.Is(err, refused) || !slices.Equal(ran, []string{"outer"}) {
		t.Fatalf("a refusing outer step ran %q with error %v, want outer alone and its error", ran, err)
	}

	ran = nil
	laterRefusal := errors.New("the inner step refuses")
	laterStopped := WithBeforeCommit(WithBeforeCommit(context.Background(), step("outer", nil)), step("inner", laterRefusal))
	if err := stepOf(laterStopped)(context.Background(), nil); !errors.Is(err, laterRefusal) || !slices.Equal(ran, []string{"outer", "inner"}) {
		t.Fatalf("a refusing inner step ran %q with error %v, want both steps and its error", ran, err)
	}

	if got := stepOf(WithBeforeCommit(AsideFromRequest(both), step("after", nil))); got == nil {
		t.Fatal("a step installed after AsideFromRequest is missing")
	} else if ran = nil; got(context.Background(), nil) != nil || !slices.Equal(ran, []string{"after"}) {
		t.Fatalf("after AsideFromRequest the steps ran %q, want the later step alone", ran)
	}
}

// begin composes request-write steps, in installation order, before ordinary steps.
// AsideFromRequest and WithoutAttempt remove both.
func TestBeforeCommitOfOrdersRequestWriteStepsFirst(t *testing.T) {
	t.Parallel()
	var ran []string
	step := func(name string) BeforeCommit {
		return func(context.Context, pgx.Tx) error {
			ran = append(ran, name)
			return nil
		}
	}
	ctx := WithBeforeCommit(context.Background(), step("ordinary"))
	ctx = WithBeforeRequestWriteCommit(ctx, step("first"))
	ctx = WithBeforeRequestWriteCommit(ctx, step("second"))
	if err := beforeCommitOf(ctx)(context.Background(), nil); err != nil || !slices.Equal(ran, []string{"first", "second", "ordinary"}) {
		t.Fatalf("composed steps ran %q with error %v, want first, second, ordinary", ran, err)
	}
	for name, without := range map[string]context.Context{"AsideFromRequest": AsideFromRequest(ctx), "WithoutAttempt": WithoutAttempt(ctx)} {
		if beforeCommitOf(without) != nil {
			t.Errorf("%s left a composed step", name)
		}
	}
}
