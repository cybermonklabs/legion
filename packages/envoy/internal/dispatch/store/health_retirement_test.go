package store_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // each held probe must reach the warm health connection within its 250 ms bound: a wall-clock bound load could break.
func TestHealthRetirementBoundsOverlapAndPreservesHooksAndRetry(t *testing.T) {
	const bound = 250 * time.Millisecond

	t.Run("failure while healthRetirementAllowance retirements are in progress", func(t *testing.T) {
		// Each of the first healthRetirementAllowance failures is retired and held in BeforeClose,
		// so that many retirements are in flight together; the failure after them finds the
		// allowance spent and is released through the pool.
		const retired = store.HealthRetirementAllowance
		gate := storetest.NewStatementGate()
		recorder := &healthSocketRecorder{}
		destroyed := &destroyedHealthReleases{}

		var hookMu sync.Mutex
		beforeCloseCounts := map[*pgx.Conn]int{}
		closedInBeforeClose := map[*pgx.Conn]bool{}
		var seenHealth []*pgx.Conn

		// The hook holds the first BeforeClose of each failed health connection, in the order the
		// connections failed: the retired ones, then the one released through the pool.
		entered := make([]chan struct{}, retired+1)
		release := make([]chan struct{}, retired+1)
		unblock := make([]func(), retired+1)
		for i := range entered {
			entered[i], release[i] = make(chan struct{}), make(chan struct{})
			unblock[i] = sync.OnceFunc(func() { close(release[i]) })
		}

		base := storetest.Reopened(t, store.OpenLatestMigratedTestStore(t), func(config *pgxpool.Config) {
			wrapDial(config, recorder.wrap)
			config.BeforeClose = func(conn *pgx.Conn) {
				if !isHealthConn(conn) {
					return
				}
				hookMu.Lock()
				beforeCloseCounts[conn]++
				count := beforeCloseCounts[conn]
				closedInBeforeClose[conn] = conn.IsClosed()
				index := slices.Index(seenHealth, conn)
				if index == -1 {
					seenHealth = append(seenHealth, conn)
					index = len(seenHealth) - 1
				}
				hookMu.Unlock()
				if count != 1 || index >= len(entered) {
					return
				}
				close(entered[index])
				<-release[index]
			}
		})
		// destroyed traces only releases, which pgxpool reads from ConnConfig.Tracer, so it joins
		// that list alone.
		tracer := multitracer.New(gate)
		tracer.PoolReleaseTracers = append(tracer.PoolReleaseTracers, destroyed)
		database, link := storetest.LinkedStore(t, base, tracer)
		// Registered after the stores, so it runs before their Close, which joins the retirements.
		t.Cleanup(func() {
			for _, unblockOne := range unblock {
				unblockOne()
			}
		})
		ctx := context.Background()

		if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
			t.Fatalf("warm health connection 1: %v", err)
		}
		if got := recorder.sessionDials(); got != 1 {
			t.Fatalf("health session dials after warm = %d; want 1", got)
		}

		// failProbe holds the next probe's statement on the idle health connection i+1 until the
		// probe's bound ends, then waits for that connection's BeforeClose and requires its raw
		// socket closed by then.
		failed := make([]*pgx.Conn, retired+1)
		failProbe := func(i int) {
			t.Helper()
			gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
				failed[i] = conn
				t.Cleanup(link.Hold(t, conn))
			})
			if err := database.Pool.PingHealthWithin(ctx, bound); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("held probe on health connection %d = %v; want context.DeadlineExceeded", i+1, err)
			}
			testwait.Receive(t, fmt.Sprintf("BeforeClose of failed health connection %d", i+1), entered[i])
			if !recorder.isSessionClosed(i + 1) {
				t.Fatalf("health socket %d was not closed before its connection's BeforeClose ran", i+1)
			}
		}

		// Each of the first healthRetirementAllowance failures is retired: Hijack gives back the
		// pool's one permit, so while every retirement so far is still held in BeforeClose, the
		// next probe succeeds on a fresh connection dialed strictly after the failed one's socket
		// closed.
		for i := range retired {
			failProbe(i)
			if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
				t.Fatalf("probe while %d retirements are held in BeforeClose: %v; want success", i+1, err)
			}
			if got := recorder.sessionDials(); got != i+2 {
				t.Fatalf("health session dials after %d retirements = %d; want %d", i+1, got, i+2)
			}
			if !recorder.closedBeforeDialed(i+1, i+2) {
				t.Fatalf("expected raw close of session %d strictly before dial of session %d; events=%v", i+1, i+2, recorder.eventsSnapshot())
			}
		}

		// One more failure, with healthRetirementAllowance retirements still held, is released
		// through the pool rather than retired: its raw socket closes before Release, and
		// pgxpool's destructor holds the single pool permit while it runs BeforeClose. Only that
		// failed connection reached the pool's Release, so the others are the retirements in
		// flight, held in BeforeClose.
		failProbe(retired)
		if got, want := destroyed.snapshot(), failed[retired:]; !slices.Equal(got, want) {
			t.Fatalf("failed health connections released through the pool = %v; want only the one past the %d retirements %v", got, retired, want)
		}

		// A probe now, while the retirements and the fallback destructor are all in progress,
		// fails at its own bound without opening another health connection.
		meter := testwait.StartStallMeter(t)
		started := time.Now()
		err := database.Pool.PingHealthWithin(ctx, bound)
		elapsed := time.Since(started)
		if !errors.Is(err, context.DeadlineExceeded) || elapsed < bound {
			t.Fatalf("probe during active retirements + fallback destroy = %v after %s; want deadline exceeded at %s", err, elapsed, bound)
		}
		testwait.EndedOnTime(t, meter, "the probe during active retirements + fallback destroy", started, started.Add(elapsed), bound, time.Second-bound)
		if got := recorder.sessionDials(); got != retired+1 {
			t.Fatalf("health session dials during active retirements + fallback destroy = %d; want %d (no connection past the ceiling)", got, retired+1)
		}

		// Once the fallback destructor finishes, even while every retirement is still held, the
		// single health permit frees and the next probe succeeds on a fresh session.
		unblock[retired]()
		if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
			t.Fatalf("probe after the fallback destructor finished: %v; want success", err)
		}
		if got := recorder.sessionDials(); got != retired+2 {
			t.Fatalf("health session dials after the fallback destructor finished = %d; want %d", got, retired+2)
		}
		if !recorder.closedBeforeDialed(retired+1, retired+2) {
			t.Fatalf("expected raw close of session %d strictly before dial of session %d; events=%v", retired+1, retired+2, recorder.eventsSnapshot())
		}
		if maxOpen := recorder.maxOpenSessions(); maxOpen != 1 {
			t.Fatalf("max simultaneously open health session sockets = %d; want 1", maxOpen)
		}

		// Release the retirements and close the pool; verify BeforeClose ran exactly once per
		// closed health connection and observed every failed one already closed.
		for _, unblockRetired := range unblock[:retired] {
			unblockRetired()
		}
		database.Pool.Close()

		hookMu.Lock()
		defer hookMu.Unlock()
		for i, conn := range failed {
			if conn == nil {
				t.Fatalf("failed health connection %d was not recorded", i+1)
			}
			if got := beforeCloseCounts[conn]; got != 1 {
				t.Errorf("BeforeClose count for failed health connection %d = %d; want 1", i+1, got)
			}
			if !closedInBeforeClose[conn] {
				t.Errorf("failed health connection %d was not closed when BeforeClose ran", i+1)
			}
		}
		if len(beforeCloseCounts) != retired+2 {
			t.Errorf("BeforeClose ran on %d distinct health connections; want %d (each failed one and the last)", len(beforeCloseCounts), retired+2)
		}
		for c, n := range beforeCloseCounts {
			if n != 1 {
				t.Errorf("BeforeClose ran %d times on health connection %p; want 1", n, c)
			}
		}
	})

	t.Run("NetConn unwrapping closes inner socket without blocking on outer Close", func(t *testing.T) {
		gate := storetest.NewStatementGate()
		recorder := &healthSocketRecorder{}
		tracked := storetest.Reopened(t, store.OpenLatestMigratedTestStore(t), func(config *pgxpool.Config) {
			wrapDial(config, recorder.wrap)
		})
		linkedBase, link := storetest.LinkedStore(t, tracked, nil)

		var outerCloseBlocked atomic.Bool
		releaseOuter := make(chan struct{})
		var releaseOnce sync.Once
		unblockOuter := func() { releaseOnce.Do(func() { close(releaseOuter) }) }

		var innerClosedFirst atomic.Bool
		var heldOnce sync.Once
		database := storetest.Reopened(t, linkedBase, func(config *pgxpool.Config) {
			config.MinConns, config.MinIdleConns = 0, 0
			config.ConnConfig.Tracer = gate
			wrapDial(config, func(inner net.Conn) net.Conn {
				var blockOuter bool
				heldOnce.Do(func() { blockOuter = true })
				return &tlsLikeConn{
					inner: inner,
					onOuterClose: func() {
						if !blockOuter {
							return
						}
						if recorder.isSessionClosed(1) {
							innerClosedFirst.Store(true)
							return
						}
						outerCloseBlocked.Store(true)
						<-releaseOuter
					},
				}
			})
		})
		t.Cleanup(unblockOuter)
		ctx := context.Background()
		if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
			t.Fatalf("warm wrapped health connection: %v", err)
		}
		gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
			t.Cleanup(link.Hold(t, conn))
		})
		if err := database.Pool.PingHealthWithin(ctx, bound); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("held wrapped probe = %v; want context.DeadlineExceeded", err)
		}
		if !recorder.isSessionClosed(1) {
			t.Fatal("inner socket #1 was not closed synchronously when wrapped probe timed out")
		}
		if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
			t.Fatalf("next probe after NetConn-unwrapped close: %v; want success", err)
		}
		if outerCloseBlocked.Load() {
			t.Fatal("outer blocking Close ran before the unwrapped inner socket was closed")
		}
		unblockOuter()
		database.Pool.Close()
		if !innerClosedFirst.Load() {
			t.Fatal("expected inner socket #1 to be closed before outer Close ran")
		}
	})

	t.Run("ShouldPing disabled on health pool only", func(t *testing.T) {
		var sharedPings, healthPings atomic.Int64
		database := storetest.Reopened(t, store.OpenLatestMigratedTestStore(t), func(config *pgxpool.Config) {
			config.MinConns, config.MinIdleConns = 0, 0
			config.ShouldPing = func(_ context.Context, params pgxpool.ShouldPingParams) bool {
				if isHealthConn(params.Conn) {
					healthPings.Add(1)
				} else {
					sharedPings.Add(1)
				}
				return true
			}
		})
		ctx := context.Background()
		if _, err := database.Pool.Exec(ctx, "select 1"); err != nil {
			t.Fatalf("warm shared pool: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, "select 1"); err != nil {
			t.Fatalf("second shared exec: %v", err)
		}
		if got := sharedPings.Load(); got == 0 {
			t.Fatalf("shared pool ShouldPing calls = %d; want >= 1", got)
		}
		if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
			t.Fatalf("warm health pool: %v", err)
		}
		if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
			t.Fatalf("second health probe: %v", err)
		}
		if got := healthPings.Load(); got != 0 {
			t.Fatalf("health pool ShouldPing calls = %d; want 0", got)
		}
	})

	t.Run("retry policy", func(t *testing.T) {
		t.Run("stale idle connection retries once under same context", func(t *testing.T) {
			counter := &storetest.StatementCounter{}
			gate := storetest.NewStatementGate()
			tracer := multitracer.New(counter, gate)
			database, _ := storetest.LinkedStore(t, store.OpenLatestMigratedTestStore(t), tracer)
			var stale *pgx.Conn
			gate.Arm(func(pgx.TraceQueryStartData) bool { return true }, func(_ context.Context, conn *pgx.Conn) {
				stale = conn
			})
			if err := database.Pool.PingHealthWithin(context.Background(), testwait.UntilGiveUp(t)); err != nil {
				t.Fatalf("warm health connection: %v", err)
			}
			if err := stale.PgConn().Conn().Close(); err != nil {
				t.Fatalf("close idle health socket: %v", err)
			}
			before := counter.Count()
			if err := database.Pool.PingHealthWithin(context.Background(), testwait.UntilGiveUp(t)); err != nil {
				t.Fatalf("probe over stale idle socket: %v; want success after one retry", err)
			}
			if got := counter.Count() - before; got != 2 {
				t.Fatalf("statements attempted on stale idle connection = %d; want 2 (1 failed + 1 retry)", got)
			}
		})

		t.Run("deadline timeout does not retry", func(t *testing.T) {
			counter := &storetest.StatementCounter{}
			gate := storetest.NewStatementGate()
			tracer := multitracer.New(counter, gate)
			database, link := storetest.LinkedStore(t, store.OpenLatestMigratedTestStore(t), tracer)
			if err := database.Pool.PingHealthWithin(context.Background(), testwait.UntilGiveUp(t)); err != nil {
				t.Fatalf("warm health connection: %v", err)
			}
			gate.Arm(func(pgx.TraceQueryStartData) bool { return true }, func(_ context.Context, conn *pgx.Conn) {
				t.Cleanup(link.Hold(t, conn))
			})
			before := counter.Count()
			meter := testwait.StartStallMeter(t)
			started := time.Now()
			err := database.Pool.PingHealthWithin(context.Background(), bound)
			elapsed := time.Since(started)
			if !errors.Is(err, context.DeadlineExceeded) || elapsed < bound {
				t.Fatalf("timed-out probe = %v after %s; want deadline exceeded around 1x bound (%s)", err, elapsed, bound)
			}
			testwait.EndedOnTime(t, meter, "the timed-out probe", started, started.Add(elapsed), bound, bound)
			if got := counter.Count() - before; got != 1 {
				t.Fatalf("statements attempted on deadline timeout = %d; want 1 (no retry)", got)
			}
		})

		t.Run("non-fatal PgError does not retry", func(t *testing.T) {
			counter := &storetest.StatementCounter{}
			database := storetest.Reopened(t, store.OpenEmptyTestStore(t), func(config *pgxpool.Config) {
				config.MinConns, config.MinIdleConns = 0, 0
				config.ConnConfig.Tracer = counter
			})
			before := counter.Count()
			_, err := database.Pool.HealthyWithin(context.Background(), testwait.UntilGiveUp(t))
			if !store.ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
				t.Fatalf("HealthyWithin on empty database = %v; want PgError %s", err, pgerrcode.UndefinedTable)
			}
			if got := counter.Count() - before; got != 1 {
				t.Fatalf("statements attempted on PgError %s = %d; want 1 (no retry)", pgerrcode.UndefinedTable, got)
			}
		})

		t.Run("server-ended idle connection retries once under same context", func(t *testing.T) {
			for _, ended := range []struct{ code, message string }{
				{pgerrcode.AdminShutdown, "terminating connection due to administrator command"},
				{pgerrcode.IdleSessionTimeout, "terminating connection due to idle-session timeout"},
			} {
				t.Run(ended.code, func(t *testing.T) {
					counter := &storetest.StatementCounter{}
					gate := storetest.NewStatementGate()
					tracer := multitracer.New(counter, gate)
					database := storetest.Reopened(t, store.OpenLatestMigratedTestStore(t), func(config *pgxpool.Config) {
						config.MinConns, config.MinIdleConns = 0, 0
						config.ConnConfig.Tracer = tracer
						wrapDial(config, func(conn net.Conn) net.Conn {
							return &fatalPgErrorConn{Conn: conn}
						})
					})
					ctx := context.Background()
					if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
						t.Fatalf("warm health connection: %v", err)
					}
					var target *pgx.Conn
					gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
						target = conn
						fatalConnOf(t, conn.PgConn().Conn()).armFatal(t, ended.code, ended.message)
					})
					before := counter.Count()
					if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
						t.Fatalf("probe over a connection the server ended (FATAL %s) = %v; want success after one retry", ended.code, err)
					}
					if target == nil || !target.IsClosed() {
						t.Fatalf("expected the FATAL %s ErrorResponse to close the target connection (target=%p)", ended.code, target)
					}
					if got := counter.Count() - before; got != 2 {
						t.Fatalf("statements attempted on a connection the server ended (FATAL %s) = %d; want 2 (1 failed + 1 retry)", ended.code, got)
					}
				})
			}
		})
	})

	t.Run("Close concurrency keeps health open until healthClosed and joins retirements", func(t *testing.T) {
		gate := storetest.NewStatementGate()
		var hookMu sync.Mutex
		beforeCloseCounts := map[*pgx.Conn]int{}
		var observed []*pgx.Conn

		base := storetest.Reopened(t, store.OpenLatestMigratedTestStore(t), func(config *pgxpool.Config) {
			config.BeforeClose = func(conn *pgx.Conn) {
				if !isHealthConn(conn) {
					return
				}
				hookMu.Lock()
				beforeCloseCounts[conn]++
				hookMu.Unlock()
			}
			config.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
				if isHealthConn(conn) {
					hookMu.Lock()
					observed = append(observed, conn)
					hookMu.Unlock()
				}
				return nil
			}
		})
		database, link := storetest.LinkedStore(t, base, gate)
		ctx := context.Background()

		// Warm health and hold a shared connection so Pool.Close waits on the shared pool
		// while health probes remain available.
		if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); err != nil {
			t.Fatalf("warm health pool: %v", err)
		}
		sharedConn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire shared connection: %v", err)
		}
		var sharedReleased sync.Once
		releaseShared := func() { sharedReleased.Do(sharedConn.Release) }
		t.Cleanup(releaseShared)

		closed := make(chan struct{})
		go func() {
			database.Pool.Close()
			close(closed)
		}()
		if err := testwait.Until(t, "Pool.Close to begin refusing separate pools", func() (error, bool) {
			_, err := database.Pool.Rooms()
			return err, errors.Is(err, store.ErrPoolClosed)
		}); !errors.Is(err, store.ErrPoolClosed) {
			t.Fatalf("open rooms pool during Close: %v; want ErrPoolClosed", err)
		}

		// While Pool.Close waits for sharedConn, trigger a timed-out health probe that retires
		// its connection and verify concurrent probes recover before Close finishes.
		gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
			t.Cleanup(link.Hold(t, conn))
		})
		if err := database.Pool.PingHealthWithin(ctx, bound); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("held probe during shared-pool Close wait = %v; want deadline exceeded", err)
		}

		var probesWG sync.WaitGroup
		probeErrs := make(chan error, 4)
		for range 4 {
			probesWG.Add(1)
			go func() {
				defer probesWG.Done()
				probeErrs <- database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t))
			}()
		}
		probesWG.Wait()
		close(probeErrs)
		for probeErr := range probeErrs {
			if probeErr != nil {
				t.Errorf("concurrent health probe while Close waited on shared pool: %v; want nil", probeErr)
			}
		}

		releaseShared()
		testwait.Receive(t, "Pool.Close to finish closing health and retirements", closed)

		if err := database.Pool.PingHealthWithin(ctx, testwait.UntilGiveUp(t)); !errors.Is(err, store.ErrPoolClosed) {
			t.Fatalf("health probe after Pool.Close = %v; want ErrPoolClosed", err)
		}

		hookMu.Lock()
		defer hookMu.Unlock()
		if len(observed) < 2 {
			t.Fatalf("observed %d health connections; want at least 2 (warm + replacement)", len(observed))
		}
		for _, conn := range observed {
			select {
			case <-conn.PgConn().CleanupDone():
			default:
				t.Errorf("health connection %p did not finish CleanupDone before Pool.Close returned", conn)
			}
			if got := beforeCloseCounts[conn]; got != 1 {
				t.Errorf("BeforeClose ran %d times on health connection %p; want 1", got, conn)
			}
		}
	})
}

func isHealthConn(conn *pgx.Conn) bool {
	return conn.Config().RuntimeParams["application_name"] == store.HealthApplicationName
}

func wrapDial(config *pgxpool.Config, wrap func(net.Conn) net.Conn) {
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return wrap(conn), nil
	}
}

type socketEvent struct {
	kind string
	id   int
}

// healthSocketRecorder wraps dialed sockets and tracks non-cancel session dials and closes.
// PostgreSQL CancelRequest dials write the 16-byte cancel code 80877102 on their first write.
type healthSocketRecorder struct {
	mu          sync.Mutex
	nextID      int
	events      []socketEvent
	sessionByID map[int]bool
}

func (r *healthSocketRecorder) wrap(conn net.Conn) net.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessionByID == nil {
		r.sessionByID = make(map[int]bool)
	}
	r.nextID++
	id := r.nextID
	r.sessionByID[id] = true
	r.events = append(r.events, socketEvent{kind: "dial", id: id})
	return &recordedConn{Conn: conn, recorder: r, id: id}
}

func (r *healthSocketRecorder) markCancel(id int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessionByID, id)
}

func (r *healthSocketRecorder) noteClose(id int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ev := range r.events {
		if ev.kind == "close" && ev.id == id {
			return
		}
	}
	r.events = append(r.events, socketEvent{kind: "close", id: id})
}

func (r *healthSocketRecorder) sessionIDs() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []int
	for _, ev := range r.events {
		if ev.kind == "dial" && r.sessionByID[ev.id] {
			ids = append(ids, ev.id)
		}
	}
	return ids
}

func (r *healthSocketRecorder) sessionDials() int { return len(r.sessionIDs()) }

func (r *healthSocketRecorder) maxOpenSessions() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	open, maxOpen := 0, 0
	for _, ev := range r.events {
		if !r.sessionByID[ev.id] {
			continue
		}
		switch ev.kind {
		case "dial":
			open++
			if open > maxOpen {
				maxOpen = open
			}
		case "close":
			open--
		}
	}
	return maxOpen
}

func (r *healthSocketRecorder) isSessionClosed(ordinal int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ordinal < 1 {
		return false
	}
	id := 0
	for _, ev := range r.events {
		if !r.sessionByID[ev.id] {
			continue
		}
		switch ev.kind {
		case "dial":
			ordinal--
			if ordinal == 0 {
				id = ev.id
			}
		case "close":
			if ev.id == id {
				return true
			}
		}
	}
	return false
}

func (r *healthSocketRecorder) closedBeforeDialed(closedOrdinal, dialedOrdinal int) bool {
	ids := r.sessionIDs()
	if closedOrdinal < 1 || closedOrdinal > len(ids) || dialedOrdinal < 1 || dialedOrdinal > len(ids) {
		return false
	}
	closedID, dialedID := ids[closedOrdinal-1], ids[dialedOrdinal-1]
	r.mu.Lock()
	defer r.mu.Unlock()
	closeIdx, dialIdx := -1, -1
	for i, ev := range r.events {
		if ev.kind == "close" && ev.id == closedID && closeIdx == -1 {
			closeIdx = i
		}
		if ev.kind == "dial" && ev.id == dialedID && dialIdx == -1 {
			dialIdx = i
		}
	}
	return closeIdx != -1 && dialIdx != -1 && closeIdx < dialIdx
}

func (r *healthSocketRecorder) eventsSnapshot() []socketEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]socketEvent, 0, len(r.events))
	for _, ev := range r.events {
		if r.sessionByID[ev.id] {
			out = append(out, ev)
		}
	}
	return out
}

type recordedConn struct {
	net.Conn
	recorder  *healthSocketRecorder
	id        int
	firstDone atomic.Bool
}

func (c *recordedConn) Write(p []byte) (int, error) {
	if c.firstDone.CompareAndSwap(false, true) {
		const pgCancelRequestCode = 80877102
		if len(p) >= 8 && binary.BigEndian.Uint32(p[4:8]) == pgCancelRequestCode {
			c.recorder.markCancel(c.id)
		}
	}
	return c.Conn.Write(p)
}

func (c *recordedConn) Close() error {
	c.recorder.noteClose(c.id)
	return c.Conn.Close()
}

// destroyedHealthReleases records each health connection a caller handed to its pool's Release
// unfit for reuse (closed, busy or inside a transaction), which pgxpool destroys while it holds
// the connection's pool permit: a failed connection released through the pool rather than retired
// by Hijack.
type destroyedHealthReleases struct {
	mu    sync.Mutex
	conns []*pgx.Conn
}

func (r *destroyedHealthReleases) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	pgConn := data.Conn.PgConn()
	if !isHealthConn(data.Conn) || (!data.Conn.IsClosed() && !pgConn.IsBusy() && pgConn.TxStatus() == 'I') {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conns = append(r.conns, data.Conn)
}

func (r *destroyedHealthReleases) snapshot() []*pgx.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.conns)
}

// tlsLikeConn wraps an inner net.Conn and exposes it via NetConn (as *tls.Conn does).
type tlsLikeConn struct {
	inner        net.Conn
	onOuterClose func()
}

func (c *tlsLikeConn) NetConn() net.Conn                  { return c.inner }
func (c *tlsLikeConn) Read(p []byte) (int, error)         { return c.inner.Read(p) }
func (c *tlsLikeConn) Write(p []byte) (int, error)        { return c.inner.Write(p) }
func (c *tlsLikeConn) LocalAddr() net.Addr                { return c.inner.LocalAddr() }
func (c *tlsLikeConn) RemoteAddr() net.Addr               { return c.inner.RemoteAddr() }
func (c *tlsLikeConn) SetDeadline(t time.Time) error      { return c.inner.SetDeadline(t) }
func (c *tlsLikeConn) SetReadDeadline(t time.Time) error  { return c.inner.SetReadDeadline(t) }
func (c *tlsLikeConn) SetWriteDeadline(t time.Time) error { return c.inner.SetWriteDeadline(t) }
func (c *tlsLikeConn) Close() error {
	if c.onOuterClose != nil {
		c.onOuterClose()
	}
	return c.inner.Close()
}

// fatalPgErrorConn injects a PostgreSQL v3 FATAL ErrorResponse followed by EOF on the next Read
// once armed, so a test can deterministically observe a closed connection whose error is a PgError
// while ctx is still live.
type fatalPgErrorConn struct {
	net.Conn
	mu    sync.Mutex
	armed bool
	reply []byte
}

func (c *fatalPgErrorConn) armFatal(t testing.TB, code, message string) {
	t.Helper()
	frame, err := (&pgproto3.ErrorResponse{Severity: "FATAL", Code: code, Message: message}).Encode(nil)
	if err != nil {
		t.Fatalf("encode fatal ErrorResponse: %v", err)
	}

	c.mu.Lock()
	c.armed = true
	c.reply = frame
	c.mu.Unlock()
}

func fatalConnOf(t testing.TB, conn net.Conn) *fatalPgErrorConn {
	t.Helper()
	for {
		if fatal, ok := conn.(*fatalPgErrorConn); ok {
			return fatal
		}
		wrapper, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			t.Fatalf("no fatalPgErrorConn beneath the connection's %T", conn)
			return nil
		}
		conn = wrapper.NetConn()
	}
}

func (c *fatalPgErrorConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	armed := c.armed
	c.mu.Unlock()
	if armed {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func (c *fatalPgErrorConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.armed {
		return c.Conn.Read(p)
	}
	if len(c.reply) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.reply)
	c.reply = c.reply[n:]
	return n, nil
}
