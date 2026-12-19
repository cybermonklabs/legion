package store

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
	if _, err := database.Pool.Healthy(ctx); err != nil {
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
	if conns := database.Pool.AcquireAllIdle(ctx); conns != nil {
		for _, conn := range conns {
			conn.Release()
		}
		t.Fatal("idle connections taken inside a transaction, want none")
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

// readTree runs a call tree of side-by-side reads the way the delivery population's read does: a
// group of four reads, two of which each open a group of three of their own (ReadSideBySide
// nested in ReadSideBySide, as delivery.ReadWindowRows is in the population's group), and answers
// the most leaves that ran at once and how many ran. Each leaf stands for a statement on a
// connection: it holds its running count for a few milliseconds, so leaves that are allowed to
// overlap do.
func readTree(ctx context.Context) (peak, ran int32, err error) {
	var running, highest, done atomic.Int32
	leaf := func(context.Context) error {
		now := running.Add(1)
		for {
			seen := highest.Load()
			if now <= seen || highest.CompareAndSwap(seen, now) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		running.Add(-1)
		done.Add(1)
		return nil
	}
	nested := func(ctx context.Context) error { return poolguard.ReadSideBySide(ctx, leaf, leaf, leaf) }
	err = poolguard.ReadSideBySide(ctx, leaf, nested, leaf, nested)
	return highest.Load(), done.Load(), err
}

// A read limit holds every group a call tree opens to its places together: the reads of a group
// nested in a group are no more places than the limit names, the read that opened the group lets
// go of its place while it waits for the group and takes one again after, so every leaf runs and
// none waits for a place a read waiting for it holds. The delivery routes' reads run so
// (store.WithReadLimit in api's delivery reads): a timeline holds at most two request-pool
// connections, however many reads its population makes at once and however deep they nest.
func TestAReadLimitHoldsEveryGroupOfACallTreeToItsPlaces(t *testing.T) {
	t.Parallel()
	for _, places := range []int{1, 2, 3} {
		ctx := poolguard.WithReadLimit(poolguard.WithTransactionTracking(testwait.Context(t)), places)
		peak, ran, err := readTree(ctx)
		if err != nil {
			t.Fatalf("%d places: the call tree's reads failed: %v", places, err)
		}
		if int(peak) > places {
			t.Errorf("%d places: %d leaves ran at once, want at most %d", places, peak, places)
		}
		if ran != 8 {
			t.Errorf("%d places: %d leaves ran, want all 8", places, ran)
		}
		if int(peak) < places {
			t.Errorf("%d places: at most %d leaves ran at once, want the limit used, which a read that waited on a place its parent held never reaches", places, peak)
		}
	}
}

// The same call tree under no limit overlaps its leaves past the two places the limited run holds
// them to, so the row above measures the limit and not a tree too narrow to overlap.
func TestACallTreeUnderNoReadLimitOverlapsPastTwoLeaves(t *testing.T) {
	t.Parallel()
	peak, ran, err := readTree(poolguard.WithTransactionTracking(testwait.Context(t)))
	if err != nil || ran != 8 {
		t.Fatalf("the unlimited call tree: ran %d leaves, error %v, want all 8 and none", ran, err)
	}
	if peak <= 2 {
		t.Fatalf("the unlimited call tree ran at most %d leaves at once, want more than two for the limited row to mean anything", peak)
	}
}

// A context that carries a limit keeps it: a read that is itself a limited group's, asking for a
// limit of its own, is given no places beside the ones it holds, so the limit stays one number
// for the call tree and a function that sets it is safe to call under another that did.
func TestAReadLimitIsSetOnceForACallTree(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithReadLimit(poolguard.WithTransactionTracking(testwait.Context(t)), 1)
	peak, ran, err := readTree(poolguard.WithReadLimit(ctx, 8))
	if err != nil || ran != 8 || peak != 1 {
		t.Fatalf("a limit of 8 asked under a limit of 1: ran %d leaves, at most %d at once, error %v, want 8, 1 and none", ran, peak, err)
	}
}

// A read waiting for a place of its limit stops waiting when its context ends, and the group
// answers the cause rather than hold the caller for a place that never comes.
func TestAReadWaitingForAPlaceEndsWithItsContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(poolguard.WithReadLimit(poolguard.WithTransactionTracking(testwait.Context(t)), 1))
	var once sync.Once
	released, started := make(chan struct{}), make(chan struct{})
	holder := func(context.Context) error {
		once.Do(func() { close(started) })
		<-released
		return nil
	}
	answered := make(chan error, 1)
	go func() { answered <- poolguard.ReadSideBySide(ctx, holder, holder) }()
	testwait.Receive(t, "a read holding the only place", started)
	cancel(errors.New("the request ended"))
	close(released)
	if err := testwait.Receive(t, "the group's answer", answered); err == nil || !strings.Contains(err.Error(), "the request ended") {
		t.Fatalf("the group answered %v, want the cause of its context's end", err)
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

// Listener hands out a connection of its own, outside the shared pool: one taken while every shared
// connection is held is still served, it receives notifications, and once it is closed the next
// call is served too. The shared pool here holds four connections rather than SharedPoolSize's:
// the property is the same at any size, and holding forty-eight server connections while the
// other packages' tests share the server would push a default Postgres past its hundred.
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
	// The release is deferred before the first take, so a take that fails gives back what the loop
	// already holds and the pool's Close, a cleanup, does not wait on it.
	held := make([]*pgxpool.Conn, 0, database.Pool.Config().MaxConns)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	for range database.Pool.Config().MaxConns {
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a shared connection: %v", err)
		}
		held = append(held, conn)
	}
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
	if want := applicationNamePrefix + RoomAppendsPool; name != want {
		t.Fatalf("room-appends connection's application_name = %q, want %q", name, want)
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
	if want := applicationNamePrefix + RoomsPool; name != want {
		t.Fatalf("rooms connection's application_name = %q, want %q", name, want)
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
	if _, err := database.Pool.Healthy(ctx); err != nil {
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
	if _, err := database.Pool.Healthy(ctx); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("health probe after Close: %v, want ErrPoolClosed", err)
	}
}

// The event log's safe horizon observes on a pool of its own: with every shared connection held,
// as under request load, an observation - the shape of the batch events.Horizon sends, one short
// transaction that takes a transaction id and then reads pg_locks for the event writers - and the
// stall diagnosis's single-row read are still served. Queued behind the shared pool, the
// observation holds back every live reader of the event log for as long as the requests ahead of
// it take.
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
	holdEvery(t, database.Pool.Config().MaxConns, database.Pool.Acquire)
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
func TestEachBeginRefusalIsKeyedToItsCaller(t *testing.T) {
	// Not parallel: it clears and reads the process's loggedSites and swaps the default logger (logtest.SetDefault) to count the refusal lines, both of which every refusal in the process writes.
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

// testAcquireBound is the acquire bound the busy rows give a pool, so a full pool refuses in a
// fraction of a second, where production's pools, which have none, wait for as long as their
// caller's context lets them.
const testAcquireBound = 300 * time.Millisecond

// busySlack is how long past its bound an acquire may take to report ErrPoolBusy.
const busySlack = 200 * time.Millisecond

// smallRequestPool opens a request pool of size connections on the test database, its acquires
// bounded at bound. The properties below hold at any size, and holding SharedPoolSize server
// connections while the other packages' tests share the server would push a default Postgres past
// its hundred.
func smallRequestPool(t *testing.T, size int32, bound time.Duration) *Pool {
	t.Helper()
	return tracedRequestPool(t, size, bound, nil)
}

// tracedRequestPool is smallRequestPool on a configuration that already carries tracer, nil for
// none, which the pool's acquire tracer is composed with (configurePool).
//
// The pool dials all of its connections itself as it opens (MinConns), and is handed out only once
// it holds every one of them idle: a test's acquire bound covers a dial that an acquire of a cold
// pool makes, and on a loaded machine a dial outlasts a bound of a fraction of a second, which
// fails the call that met it rather than the property under test. pgxpool's own dials run outside
// any acquire, so neither the acquire tracer nor pgxpool's acquire count sees them, and it dials
// one again the same way, in the background, when it discards a connection and so falls below
// MinConns.
func tracedRequestPool(t *testing.T, size int32, bound time.Duration, tracer pgx.QueryTracer) *Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(testDatabaseURL(t))
	if err != nil {
		t.Fatalf("parse the test database URL: %v", err)
	}
	config.MaxConns = size
	config.MinConns = size
	config.ConnConfig.Tracer = tracer
	configurePool(config, RequestsPool, bound)
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a %d-connection request pool: %v", size, err)
	}
	pool := NewPool(opened)
	t.Cleanup(pool.Close)
	// Idle rather than total: pgxpool counts a connection it is still dialling in TotalConns.
	testwait.Until(t, "the request pool to dial its connections (its idle connections last counted)", func() (int32, bool) {
		idle := opened.Stat().IdleConns()
		return idle, idle == size
	})
	return pool
}

// holdEvery takes count connections with acquire and holds them until the returned release runs,
// or the test ends. An acquire the pool's own bound refuses (IsPoolBusy) is made again for as long
// as the test runs: a separate pool opens no connection before it is asked for one, so a hold of a
// bounded one dials under the bound, and on a loaded machine a dial can outlast a bound of a
// fraction of a second, which would fail the hold rather than the call under test.
func holdEvery(t *testing.T, count int32, acquire func(context.Context) (*pgxpool.Conn, error)) func() {
	t.Helper()
	held := make([]*pgxpool.Conn, 0, count)
	release := func() {
		for _, conn := range held {
			conn.Release()
		}
		held = nil
	}
	t.Cleanup(release)
	for int32(len(held)) < count {
		conn, err := acquire(t.Context())
		if IsPoolBusy(err) && t.Context().Err() == nil {
			continue
		}
		if err != nil {
			t.Fatalf("hold a connection: %v", err)
		}
		held = append(held, conn)
	}
	return release
}

// servedBound is the acquire bound TestEachPoolIsServedWhileAnotherIsFullyAcquired gives every
// pool it reads, so a pool that queued behind another fails with ErrPoolBusy rather than hanging.
// Production's pools have no bound (defaultAcquireBound); a query here waits on nothing but its
// own pool's free connection, and a cold dial of the test's server takes milliseconds.
const servedBound = 3 * time.Second

// The pools are a partition, not a queue: with every connection of the request pool held, a query
// on each of the background, live, settlements and lease pools is still answered, and with every
// connection of the background pool held a request is still answered.
func TestEachPoolIsServedWhileAnotherIsFullyAcquired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := smallRequestPool(t, 4, servedBound)
	for _, name := range []string{BackgroundPool, LivePool, SettlementsPool, LeasesPool} {
		pool.SetAcquireBoundForTest(name, servedBound)
	}
	releaseRequests := holdEvery(t, pool.Stat().MaxConns(), pool.Acquire)
	if stat := pool.Stat(); stat.AcquiredConns() != stat.MaxConns() {
		t.Fatalf("request pool holds %d of %d connections, want all", stat.AcquiredConns(), stat.MaxConns())
	}

	for _, separate := range []struct {
		name string
		open func() (*Pool, error)
	}{
		{BackgroundPool, pool.Background},
		{LivePool, pool.Live},
		{SettlementsPool, pool.Settlements},
	} {
		opened, err := separate.open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", separate.name, err)
		}
		var one int
		if err := opened.QueryRow(ctx, "select 1").Scan(&one); err != nil {
			t.Errorf("a %s query with the request pool fully acquired: %v, want it answered", separate.name, err)
		}
	}
	leases := reservedLeases(t, pool)
	var one int
	if err := leases.pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Errorf("a leases query with the request pool fully acquired: %v, want it answered", err)
	}
	releaseRequests()

	background, err := pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	holdEvery(t, background.Stat().MaxConns(), background.Acquire)
	if stat := background.Stat(); stat.AcquiredConns() != backgroundPoolSize {
		t.Fatalf("background pool holds %d connections, want all %d", stat.AcquiredConns(), backgroundPoolSize)
	}
	if err := pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Errorf("a request with the background pool fully acquired: %v, want it answered", err)
	}
}

// poolCall is one way a Pool hands out a connection, run to its end: rows closed, transaction
// ended, batch closed, connection released.
type poolCall struct {
	name string
	call func(context.Context, *Pool) error
}

// poolCalls is every way a Pool hands out a connection, each running sql.
func poolCalls(sql string) []poolCall {
	return []poolCall{
		{"Query", func(ctx context.Context, pool *Pool) error {
			rows, err := pool.Query(ctx, sql)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
			}
			return rows.Err()
		}},
		{"QueryRow", func(ctx context.Context, pool *Pool) error {
			var value int
			return pool.QueryRow(ctx, sql).Scan(&value)
		}},
		{"Exec", func(ctx context.Context, pool *Pool) error {
			_, err := pool.Exec(ctx, sql)
			return err
		}},
		{"Begin+Commit", func(ctx context.Context, pool *Pool) error {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return err
			}
			_, execErr := tx.Exec(ctx, sql)
			return errors.Join(execErr, tx.Commit(ctx))
		}},
		{"BeginTx+Rollback", func(ctx context.Context, pool *Pool) error {
			tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				return err
			}
			_, execErr := tx.Exec(ctx, sql)
			return errors.Join(execErr, tx.Rollback(ctx))
		}},
		{"SendBatch", func(ctx context.Context, pool *Pool) error {
			batch := &pgx.Batch{}
			batch.Queue(sql)
			results := pool.SendBatch(ctx, batch)
			_, execErr := results.Exec()
			return errors.Join(execErr, results.Close())
		}},
		{"Acquire", func(ctx context.Context, pool *Pool) error {
			conn, err := pool.Acquire(ctx)
			if err != nil {
				return err
			}
			defer conn.Release()
			_, err = conn.Exec(ctx, sql)
			return err
		}},
		{"AcquireFunc", func(ctx context.Context, pool *Pool) error {
			return pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
				_, err := conn.Exec(ctx, sql)
				return err
			})
		}},
	}
}

// An acquire on a full pool waits its pool's bound and no longer, and is answered with
// ErrPoolBusy - through every way the pool hands out a connection, the ones that defer their
// errors to a row or a batch result included - and the pool's counters see each wait and each
// refusal. A caller whose own deadline is sooner gets its own error, not ErrPoolBusy.
func TestAFullPoolAnswersErrPoolBusyWithinItsBound(t *testing.T) {
	// Not parallel: it holds each refusal to its pool's acquire bound (testAcquireBound) and busySlack on the machine's clock, which the package's tests beside it could stretch.
	pool := smallRequestPool(t, 1, testAcquireBound)
	releaseHeld := holdEvery(t, 1, pool.Acquire)

	calls := poolCalls("select 1")
	calls = append(calls, poolCall{"CopyFrom", func(ctx context.Context, pool *Pool) error {
		_, err := pool.CopyFrom(ctx, pgx.Identifier{"pool_busy_copy"}, []string{"value"}, pgx.CopyFromRows(nil))
		return err
	}})
	for _, call := range calls {
		started := time.Now()
		err := call.call(context.Background(), pool)
		waited := time.Since(started)
		if !IsPoolBusy(err) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s on a full pool: %v, want ErrPoolBusy wrapping context.DeadlineExceeded", call.name, err)
		}
		if waited > testAcquireBound+busySlack {
			t.Errorf("%s on a full pool answered after %v, want within its bound %v + %v", call.name, waited, testAcquireBound, busySlack)
		}
	}

	caller, cancel := context.WithTimeout(context.Background(), testAcquireBound/3)
	defer cancel()
	started := time.Now()
	_, err := pool.Exec(caller, "select 1")
	if waited := time.Since(started); waited >= testAcquireBound {
		t.Errorf("an acquire under a sooner caller deadline answered after %v, want before the pool's bound %v", waited, testAcquireBound)
	}
	if !errors.Is(err, context.DeadlineExceeded) || IsPoolBusy(err) {
		t.Errorf("an acquire under a sooner caller deadline: %v, want the caller's context.DeadlineExceeded and not ErrPoolBusy", err)
	}

	waiting := make(chan error, 1)
	go func() { waiting <- poolCalls("select 1")[1].call(context.Background(), pool) }()
	deadline := time.Now().Add(testAcquireBound)
	for pool.acquire.waiting.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("the waiting gauge never counted the acquire in progress: %+v", pool.acquire.stats())
		}
		time.Sleep(time.Millisecond)
	}
	if err := <-waiting; !IsPoolBusy(err) {
		t.Fatalf("the waiting acquire: %v, want ErrPoolBusy", err)
	}

	releaseHeld()
	if stat := pool.Stat(); stat.AcquiredConns() != 0 {
		t.Errorf("%d connections still taken once the busy calls returned and the held one was released, want 0", stat.AcquiredConns())
	}
	if names := openedPoolNames(pool); pool.name != RequestsPool || len(names) != 0 {
		t.Fatalf("the pool is %s with %v opened beside it, want the request pool alone", pool.name, names)
	}
	acquire := pool.acquire.stats()
	refused := uint64(len(calls) + 1)
	if acquire.Waiting != 0 || acquire.Timeouts != refused {
		t.Errorf("waiting %d and timeouts %d, want 0 waiting and %d timeouts (the caller's own deadline is not one)", acquire.Waiting, acquire.Timeouts, refused)
	}
	// The held connection's acquire, every refusal and the caller-deadline acquire.
	if acquire.Count != refused+2 || acquire.Buckets[AcquireBucketCount-1] != acquire.Count ||
		acquire.Sum < (time.Duration(refused)*testAcquireBound).Seconds() {
		t.Errorf("acquire histogram %+v, want %d acquires, all within the last bucket, summing at least %d bounds", acquire, refused+2, refused)
	}
}

// Every way the request pool hands out a connection gives it back however the call ends: on
// success, on a statement that fails, and on an acquire that ran out the pool's bound.
func TestEveryPoolMethodGivesItsConnectionBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := smallRequestPool(t, 1, testAcquireBound)
	for _, outcome := range []struct {
		name, sql string
		fails     bool
	}{
		{"success", "select 1", false},
		{"a failing statement", "select 1/0", true},
	} {
		for _, call := range poolCalls(outcome.sql) {
			if err := call.call(ctx, pool); (err != nil) != outcome.fails {
				t.Errorf("%s on %s: %v, want failure %t", call.name, outcome.name, err, outcome.fails)
			}
			if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
				t.Fatalf("%s on %s left %d connections taken, want 0", call.name, outcome.name, acquired)
			}
		}
	}
	for _, call := range poolCalls("select 1") {
		release := holdEvery(t, 1, pool.Acquire)
		if err := call.call(ctx, pool); !IsPoolBusy(err) {
			t.Errorf("%s on a full pool: %v, want ErrPoolBusy", call.name, err)
		}
		release()
		if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
			t.Fatalf("%s refused busy left %d connections taken, want 0", call.name, acquired)
		}
	}
}

// A connection counts as finished (its acquire tracer's finished count, finishedOf) only when its caller hands it back open
// and idle, on a pool whose configuration carried no tracer and on one that carried a tracer of its
// own. One whose statement its context cut off is taken back and discarded: it counts in Returned,
// as every connection taken back does, and finished nothing, so a discard never reads as work done.
func TestOnlyAConnectionHandedBackOpenCountsAsFinished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, pool := range map[string]*Pool{
		"plain":  smallRequestPool(t, 1, testAcquireBound),
		"traced": tracedRequestPool(t, 1, testAcquireBound, &countingTracer{}),
	} {
		before := pool.Use()
		finishedBefore := finishedOf(pool)
		var one int
		if err := pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
			t.Fatalf("%s pool: query: %v", name, err)
		}
		if after, finished := pool.Use(), finishedOf(pool); after.Returned != before.Returned+1 || finished != finishedBefore+1 {
			t.Errorf("%s pool: a query that answered moved Returned %d->%d and Finished %d->%d, want each up by one",
				name, before.Returned, after.Returned, finishedBefore, finished)
		}

		before = pool.Use()
		finishedBefore = finishedOf(pool)
		cut, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		_, err := pool.Exec(cut, "select pg_sleep(10)")
		cancel()
		if err == nil {
			t.Fatalf("%s pool: a ten-second statement answered within its 100 ms context", name)
		}
		// pgxpool discards a closed connection on a goroutine of its own, so the pool takes it back
		// a moment after the statement returns.
		after := testwait.Until(t, name+" pool's discarded connection to be taken back (its use last read)", func() (ConnectionUse, bool) {
			use := pool.Use()
			return use, use.InUse == 0
		})
		if finished := finishedOf(pool); after.Returned != before.Returned+1 || finished != finishedBefore || after.InUse != 0 {
			t.Errorf("%s pool: a statement its context cut off moved Returned %d->%d, Finished %d->%d and left %d in use, want Returned up by one, Finished unchanged and none in use",
				name, before.Returned, after.Returned, finishedBefore, finished, after.InUse)
		}
	}
}

// The separate pools refuse a full pool's acquire with ErrPoolBusy too: a wrapped one through its
// methods, the listener's through Listener.
func TestSeparatePoolsAnswerErrPoolBusyWhenFull(t *testing.T) {
	// Not parallel: it holds each refusal to its pool's acquire bound (testAcquireBound) and busySlack on the machine's clock, which the package's tests beside it could stretch.
	pool := smallRequestPool(t, 1, testAcquireBound)
	pool.SetAcquireBoundForTest(BackgroundPool, testAcquireBound)
	pool.SetAcquireBoundForTest(ListenPool, testAcquireBound)

	background, err := pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	holdEvery(t, background.Stat().MaxConns(), background.Acquire)
	started := time.Now()
	var one int
	err = background.QueryRow(context.Background(), "select 1").Scan(&one)
	if waited := time.Since(started); !IsPoolBusy(err) || waited > testAcquireBound+busySlack {
		t.Errorf("a query on the full background pool: %v after %v, want ErrPoolBusy within %v", err, waited, testAcquireBound+busySlack)
	}

	listen, err := pool.separate(&pool.listen, listenerPoolSize, ListenPool, "listener", nil)
	if err != nil {
		t.Fatalf("open the listener pool: %v", err)
	}
	holdEvery(t, listenerPoolSize, listen.Acquire)
	started = time.Now()
	conn, err := pool.Listener(context.Background())
	if conn != nil {
		conn.Close(context.Background())
	}
	if waited := time.Since(started); !IsPoolBusy(err) || waited > testAcquireBound+busySlack {
		t.Errorf("a listener dialled through the full listener pool: %v after %v, want ErrPoolBusy within %v", err, waited, testAcquireBound+busySlack)
	}
}

// The raw pools - the ones handed out whole, rooms and leases among them - answer a full pool
// with ErrPoolBusy too, through every way their callers take a connection: a document load's
// transaction and read on the rooms pool, a maintenance pass's Acquire on the leases pool. A
// caller that cannot tell a pool with nothing free from a deadline of its own has to guess, and
// the guess reads a commit the database never answered, whose outcome is unknown, as a pool that
// refused before anything ran.
func TestTheRawPoolsAnswerErrPoolBusyWhenFull(t *testing.T) {
	// Not parallel: it holds each refusal to its pool's acquire bound (testAcquireBound) and busySlack on the machine's clock, which the package's tests beside it could stretch.
	pool := smallRequestPool(t, 1, testAcquireBound)
	pool.SetAcquireBoundForTest(RoomsPool, testAcquireBound)
	pool.SetAcquireBoundForTest(LeasesPool, testAcquireBound)

	rooms, err := pool.Rooms()
	if err != nil {
		t.Fatalf("open the rooms pool: %v", err)
	}
	holdEvery(t, rooms.Stat().MaxConns(), rooms.Acquire)
	for _, call := range []struct {
		name string
		call func(context.Context) error
	}{
		{"BeginTx", func(ctx context.Context) error {
			tx, err := rooms.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err == nil {
				_ = tx.Rollback(ctx)
			}
			return err
		}},
		{"QueryRow", func(ctx context.Context) error {
			var one int
			return rooms.QueryRow(ctx, "select 1").Scan(&one)
		}},
		{"Query", func(ctx context.Context) error {
			rows, err := rooms.Query(ctx, "select 1")
			if err == nil {
				rows.Close()
			}
			return err
		}},
		{"Exec", func(ctx context.Context) error {
			_, err := rooms.Exec(ctx, "select 1")
			return err
		}},
	} {
		started := time.Now()
		err := call.call(context.Background())
		if waited := time.Since(started); !IsPoolBusy(err) || waited > testAcquireBound+busySlack {
			t.Errorf("%s on the full rooms pool: %v after %v, want ErrPoolBusy within %v",
				call.name, err, waited, testAcquireBound+busySlack)
		}
	}

	leases := reservedLeases(t, pool)
	holdEvery(t, leases.Stat().MaxConns(), leases.Acquire)
	started := time.Now()
	conn, err := leases.Acquire(context.Background())
	if conn != nil {
		conn.Release()
	}
	if waited := time.Since(started); !IsPoolBusy(err) || waited > testAcquireBound+busySlack {
		t.Errorf("an acquire on the full leases pool: %v after %v, want ErrPoolBusy within %v",
			err, waited, testAcquireBound+busySlack)
	}

	// A caller whose own deadline came first keeps its own error on a raw pool too.
	caller, cancel := context.WithTimeout(context.Background(), testAcquireBound/3)
	defer cancel()
	if _, err := rooms.Exec(caller, "select 1"); !errors.Is(err, context.DeadlineExceeded) || IsPoolBusy(err) {
		t.Errorf("a rooms acquire under a sooner caller deadline: %v, want the caller's context.DeadlineExceeded and not ErrPoolBusy", err)
	}
}

// A tracer the configuration already carried keeps every call it took, and the acquire bound
// still applies beside it.
func TestThePoolsAcquireTracerKeepsATracerAlreadyConfigured(t *testing.T) {
	t.Parallel()
	counting := &countingTracer{}
	pool := tracedRequestPool(t, 1, testAcquireBound, counting)

	var one int
	if err := pool.QueryRow(context.Background(), "select 1").Scan(&one); err != nil {
		t.Fatalf("query: %v", err)
	}
	if counting.queries.Load() == 0 || counting.acquires.Load() == 0 {
		t.Errorf("the configured tracer saw %d queries and %d acquires, want both", counting.queries.Load(), counting.acquires.Load())
	}
	holdEvery(t, 1, pool.Acquire)
	if err := pool.QueryRow(context.Background(), "select 1").Scan(&one); !IsPoolBusy(err) {
		t.Errorf("a query on the full pool with a tracer of its own: %v, want ErrPoolBusy", err)
	}
}

type countingTracer struct {
	queries, acquires atomic.Int32
}

func (c *countingTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.queries.Add(1)
	return ctx
}

func (*countingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *countingTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	c.acquires.Add(1)
	return ctx
}

func (*countingTracer) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

// Each pool's connections carry dispatch-<pool> in application_name, so pg_stat_activity tells
// the pools apart.
func TestEachPoolNamesItsConnectionsInPgStatActivity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := openEmptyTestStore(t).Pool

	requests := holdOne(t, pool.Acquire)
	for _, open := range []func() (*Pool, error){pool.Outbox, pool.Background, pool.Live, pool.Settlements, pool.TextTrees} {
		opened, err := open()
		if err != nil {
			t.Fatalf("open a separate pool: %v", err)
		}
		holdOne(t, opened.Acquire)
	}
	for _, open := range []func() (*pgxpool.Pool, error){
		pool.Rooms, pool.RoomAppends, pool.Horizon, pool.Compaction, pool.healthPool,
	} {
		opened, err := open()
		if err != nil {
			t.Fatalf("open a separate pool: %v", err)
		}
		holdOne(t, opened.Acquire)
	}
	holdOne(t, reservedLeases(t, pool).Acquire)
	registry := openRegistryPool(t, ctx, pool)
	holdOne(t, registry.Acquire)
	listener, err := pool.Listener(ctx)
	if err != nil {
		t.Fatalf("dial a listener: %v", err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })

	// The database is this test's own, so every connection to it is one of this store's.
	var names []string
	if err := requests.QueryRow(ctx, `select array_agg(distinct application_name order by application_name)
		from pg_stat_activity where datname = current_database()`).Scan(&names); err != nil {
		t.Fatalf("read pg_stat_activity: %v", err)
	}
	var want []string
	for _, name := range poolNames {
		want = append(want, applicationNamePrefix+name)
	}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("pg_stat_activity names %v, want %v", names, want)
	}
}

// A connection string that names an application_name of its own keeps it, before each pool's own
// name: pg_stat_activity shows <name>/dispatch-<pool> for the request pool's connections and for
// those of the separate pools copied from its configuration, wrapped and raw alike. So a
// deployment's, or one build's, connections stay apart from another's on one database, and each
// still names its pool. A name too long for both to fit the 63 bytes pg_stat_activity shows is
// cut, after each byte of it outside printable ASCII became '?', and the pool's name is never what
// is cut.
func TestAConnectionStringsApplicationNameStaysBeforeEachPoolsName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	short := "pooltest_" + randomDatabaseSuffix(t)
	long := short + "_ü_" + strings.Repeat("x", maxApplicationName)
	testURL, err := url.Parse(testDatabaseURL(t))
	if err != nil {
		t.Fatalf("parse the test database URL: %v", err)
	}
	for _, name := range []struct {
		asked string
		// shown is the name as pg_stat_activity shows it, before it is cut to fit beside a pool's.
		shown string
	}{
		{asked: short, shown: short},
		{asked: long, shown: strings.Replace(long, "ü", "??", 1)},
	} {
		named := *testURL
		query := named.Query()
		query.Set("application_name", name.asked)
		named.RawQuery = query.Encode()
		database, err := Open(ctx, named.String())
		if err != nil {
			t.Fatalf("open a store whose connection string names the application %q: %v", name.asked, err)
		}
		t.Cleanup(database.Pool.Close)
		background, err := database.Pool.Background()
		if err != nil {
			t.Fatalf("open the background pool: %v", err)
		}
		roomAppends, err := database.Pool.RoomAppends()
		if err != nil {
			t.Fatalf("open the room-appends pool: %v", err)
		}
		for _, pool := range []struct {
			name    string
			acquire func(context.Context) (*pgxpool.Conn, error)
		}{
			{RequestsPool, database.Pool.Acquire},
			{BackgroundPool, background.Acquire},
			{RoomAppendsPool, roomAppends.Acquire},
		} {
			conn := holdOne(t, pool.acquire)
			var got string
			if err := conn.QueryRow(ctx, `select application_name from pg_stat_activity where pid = pg_backend_pid()`).Scan(&got); err != nil {
				t.Fatalf("read the %s connection's application_name: %v", pool.name, err)
			}
			own := "/" + applicationNamePrefix + pool.name
			if want := name.shown[:min(len(name.shown), maxApplicationName-len(own))] + own; got != want {
				t.Errorf("a %s connection from a connection string naming the application %q is %q in pg_stat_activity, want %q: the connection string's name, then the pool's",
					pool.name, name.asked, got, want)
			}
		}
	}
}

// A pool opened from a configuration TraceStatements re-configured sends its statements through the
// tracer it was given and stays the pool the configuration was copied from: its connections are
// named as that pool's, a separate pool opened from it names its connections as its own, and its
// acquires are counted (Use). A tracer assigned to the configuration's Tracer in place of the old
// one would leave the pool no acquire tracer, so nothing would count its acquires, and a separate
// pool opened from it would read the request pool's name as the connection string's own,
// dispatch-requests/dispatch-<pool>.
func TestATracedPoolKeepsItsNameAndItsAcquireTracer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	counting := &countingTracer{}
	config := openTestStore(t).Pool.Config()
	TraceStatements(config, counting)
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	traced := NewPool(opened)
	t.Cleanup(traced.Close)
	background, err := traced.Background()
	if err != nil {
		t.Fatalf("open the traced pool's background pool: %v", err)
	}
	for _, pool := range []struct {
		name    string
		acquire func(context.Context) (*pgxpool.Conn, error)
	}{
		{RequestsPool, traced.Acquire},
		{BackgroundPool, background.Acquire},
	} {
		conn := holdOne(t, pool.acquire)
		var got string
		if err := conn.QueryRow(ctx, `select application_name from pg_stat_activity where pid = pg_backend_pid()`).Scan(&got); err != nil {
			t.Fatalf("read the %s connection's application_name: %v", pool.name, err)
		}
		if want := applicationNamePrefix + pool.name; got != want {
			t.Errorf("a %s connection of the traced pool is %q in pg_stat_activity, want %q", pool.name, got, want)
		}
	}

	queries, before := counting.queries.Load(), finishedOf(traced)
	var one int
	if err := traced.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Fatalf("query the traced pool: %v", err)
	}
	if counting.queries.Load() == queries {
		t.Error("the tracer saw no statement of a query on the traced pool")
	}
	if after := finishedOf(traced); after != before+1 {
		t.Errorf("a query on the traced pool moved its finished connections %d->%d, want up by one: the pool's acquire tracer counts each connection handed back",
			before, after)
	}
}

// holdOne takes one connection with acquire and holds it until the test ends.
func holdOne(t *testing.T, acquire func(context.Context) (*pgxpool.Conn, error)) *pgxpool.Conn {
	t.Helper()
	conn, err := acquire(context.Background())
	if err != nil {
		t.Fatalf("hold a connection: %v", err)
	}
	t.Cleanup(conn.Release)
	return conn
}

// reservedLeases reserves one caller of pool's lease pool, named for the test, and returns the
// pool its connection is taken from.
func reservedLeases(t *testing.T, pool *Pool) *LeasePool {
	t.Helper()
	callers, err := pool.Leases()
	if err != nil {
		t.Fatalf("open the leases pool: %v", err)
	}
	leases, err := callers.For(t.Name())
	if err != nil {
		t.Fatalf("reserve a connection of the leases pool: %v", err)
	}
	return leases
}

// A read-only transaction takes no BeforeCommit step: the step writes, and Postgres refuses a
// write inside a READ ONLY transaction even when it would match no row, so a step attached to
// such a transaction fails every commit it is attached to. A keyed write that reads a document
// no room holds opens exactly that transaction under the request's step (docs' cold fold), and
// the fold's failure failed the room and answered the write 503. A read-write transaction of
// the same request still takes it.
func TestAReadOnlyTransactionTakesNoCommitStep(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table read_only_step_test (value int primary key)`); err != nil {
		t.Fatalf("create the table the step writes: %v", err)
	}
	var taken atomic.Int64
	// The shape api.markRequestKeyCommitted runs: one SELECT with an update CTE, which
	// Postgres refuses inside a READ ONLY transaction whether or not the update matches.
	step := func(ctx context.Context, tx pgx.Tx) error {
		taken.Add(1)
		var marked bool
		return tx.QueryRow(ctx, `
			with marked as (
				update read_only_step_test set value = value where value = 1 returning 1
			)
			select exists (select 1 from marked)
		`).Scan(&marked)
	}
	keyed := WithBeforeCommit(poolguard.WithTransactionTracking(ctx), step)

	reading, err := database.Pool.BeginTx(keyed, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("open the fold's read-only transaction: %v", err)
	}
	defer func() { _ = reading.Rollback(context.Background()) }()
	var one int
	if err := reading.QueryRow(keyed, `select 1`).Scan(&one); err != nil {
		t.Fatalf("read inside the read-only transaction: %v", err)
	}
	if err := reading.Commit(keyed); err != nil {
		t.Fatalf("commit the read-only transaction: %v, want it to commit with no step", err)
	}
	if taken.Load() != 0 {
		t.Fatalf("the read-only transaction took the request's commit step %d times, want none", taken.Load())
	}

	writing, err := database.Pool.Begin(keyed)
	if err != nil {
		t.Fatalf("open the write's transaction: %v", err)
	}
	defer func() { _ = writing.Rollback(context.Background()) }()
	if _, err := writing.Exec(keyed, `insert into read_only_step_test (value) values (1)`); err != nil {
		t.Fatalf("write the row: %v", err)
	}
	if err := writing.Commit(keyed); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	if taken.Load() != 1 {
		t.Fatalf("the write took the request's commit step %d times, want once", taken.Load())
	}
}

// A separate pool handed to its callers (Background, Live, Settlements, Outbox, TextTrees) opens no
// pool of its own: one it opened would be held by nothing that closes it, and Stats and
// ConnectionsPerProcess would never count it. Every pool it could ask for but itself is refused
// with ErrNotRootPool (TestTheBackgroundPoolsBackgroundPoolIsItself holds the background pool's
// ask for itself), and the pool Open returned still opens each of them.
func TestASeparatePoolOpensNoPoolOfItsOwn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	background, err := database.Pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	opens := []struct {
		name string
		open func(*Pool) error
	}{
		{"Rooms", func(p *Pool) error { _, err := p.Rooms(); return err }},
		{"RoomAppends", func(p *Pool) error { _, err := p.RoomAppends(); return err }},
		{"Leases", func(p *Pool) error { _, err := p.Leases(); return err }},
		{"Outbox", func(p *Pool) error { _, err := p.Outbox(); return err }},
		{"Compaction", func(p *Pool) error { _, err := p.Compaction(); return err }},
		{"TextTrees", func(p *Pool) error { _, err := p.TextTrees(); return err }},
		{"Horizon", func(p *Pool) error { _, err := p.Horizon(); return err }},
		{"Live", func(p *Pool) error { _, err := p.Live(); return err }},
		{"Settlements", func(p *Pool) error { _, err := p.Settlements(); return err }},
		{"Background", func(p *Pool) error { _, err := p.Background(); return err }},
		{"Healthy", func(p *Pool) error { _, err := p.HealthyWithin(context.Background(), time.Second); return err }},
	}
	for _, open := range opens {
		if open.name == "Background" {
			// The background pool's own ask answers itself.
			continue
		}
		if err := open.open(background); !errors.Is(err, ErrNotRootPool) {
			t.Errorf("%s on the background pool: %v, want ErrNotRootPool", open.name, err)
		}
	}
	before := len(openedPoolNames(database.Pool))
	for _, open := range opens[:len(opens)-1] {
		if err := open.open(database.Pool); err != nil {
			t.Errorf("%s on the pool Open returned: %v", open.name, err)
		}
	}
	if after := len(openedPoolNames(database.Pool)); after <= before {
		t.Errorf("the pool Open returned reports %d pools after opening them, %d before", after, before)
	}
}

// The background pool asked for the background pool answers itself. Work handed a store on the
// background pool - the ask repairs' api.Deps, which cmd/dispatch builds from the API's own with
// only the store changed - asks that store's pool for the background pool, as the API's work
// after its answer does (the mention sender's statements, a read's store of its display trees),
// and is already on it: refused, that work failed and was skipped. It opens no second pool, which
// the pool Open returned would list beside the first, and every other separate pool the
// background pool is asked for, the live pool among them, is still refused.
func TestTheBackgroundPoolsBackgroundPoolIsItself(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	background, err := database.Pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	before := openedPoolNames(database.Pool)
	itself, err := background.Background()
	if err != nil {
		t.Fatalf("the background pool's background pool: %v, want the background pool itself", err)
	}
	if itself != background {
		t.Fatalf("the background pool's background pool is another pool (%s), want the background pool itself", itself.name)
	}
	if after := openedPoolNames(database.Pool); !slices.Equal(after, before) {
		t.Fatalf("the pool Open returned lists the pools %v after the background pool's own ask, %v before: the ask opened a pool", after, before)
	}
	if own := openedPoolNames(background); len(own) != 0 {
		t.Fatalf("the background pool opened the pools %v of its own, want none: its ask for itself opened a pool", own)
	}
	if _, err := background.Live(); !errors.Is(err, ErrNotRootPool) {
		t.Fatalf("the live pool asked of the background pool: %v, want ErrNotRootPool", err)
	}
}

// openedPools is each separate pool p has opened, by name: the pools Close closes beside p's own.
// A wrapper (wrap) opens none.
func openedPools(p *Pool) map[string]*pgxpool.Pool {
	p.mu.Lock()
	defer p.mu.Unlock()
	opened := map[string]*pgxpool.Pool{}
	for name, pool := range map[string]*pgxpool.Pool{
		RoomsPool: p.rooms, RoomAppendsPool: p.roomAppends, HealthPool: p.health, ListenPool: p.listen,
		LeasesPool: p.leases, OutboxPool: p.outbox, CompactionPool: p.compaction, TextTreesPool: p.textTrees,
		HorizonPool: p.horizon, BackgroundPool: p.background, LivePool: p.live, SettlementsPool: p.settlements,
	} {
		if pool != nil {
			opened[name] = pool
		}
	}
	return opened
}

// openedPoolNames is the name of each separate pool p has opened (openedPools), in poolNames'
// order.
func openedPoolNames(p *Pool) []string {
	opened := openedPools(p)
	var names []string
	for _, name := range poolNames {
		if opened[name] != nil {
			names = append(names, name)
		}
	}
	return names
}

// openRegistryPool opens the server process registry's pool as processes.Register does, from
// pool's configuration named by NameRegistryPool, and closes it when the test ends.
func openRegistryPool(t *testing.T, ctx context.Context, pool *Pool) *pgxpool.Pool {
	t.Helper()
	config := pool.Config()
	NameRegistryPool(config)
	config.MaxConns = registryPoolSize
	config.MinConns, config.MinIdleConns = 0, 0
	registry, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the registry's pool: %v", err)
	}
	t.Cleanup(registry.Close)
	return registry
}

// finishedOf is how many connections pool's acquire tracer has counted handed back open and idle.
func finishedOf(pool *Pool) uint64 { return uint64(pool.acquire.finished.Load()) }
