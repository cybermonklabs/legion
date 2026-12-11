package store_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestHealthRetirementBoundsOverlapAndPreservesHooksAndRetry(t *testing.T) {
	// Not parallel: subtests hold wall-clock probe bounds (250 ms and 1 s) that load could stretch.
	const bound = 250 * time.Millisecond

	t.Run("second failure while one retirement is in progress", func(t *testing.T) {
		gate := storetest.NewStatementGate()
		recorder := &healthSocketRecorder{}

		var hookMu sync.Mutex
		beforeCloseCounts := map[*pgx.Conn]int{}
		closedInBeforeClose := map[*pgx.Conn]bool{}
		var seenHealth []*pgx.Conn

		entered1, release1 := make(chan struct{}), make(chan struct{})
		entered2, release2 := make(chan struct{}), make(chan struct{})
		var release1Once, release2Once sync.Once
		unblock1 := func() { release1Once.Do(func() { close(release1) }) }
		unblock2 := func() { release2Once.Do(func() { close(release2) }) }
		t.Cleanup(unblock1)
		t.Cleanup(unblock2)

		base := storetest.Reopened(t, store.OpenTestStore(t), func(config *pgxpool.Config) {
			dial := config.ConnConfig.DialFunc
			config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := dial(ctx, network, address)
				if err != nil {
					return nil, err
				}
				return recorder.wrap(conn), nil
			}
			config.BeforeClose = func(conn *pgx.Conn) {
				if conn.Config().RuntimeParams["application_name"] != "dispatch-health" {
					return
				}
				hookMu.Lock()
				beforeCloseCounts[conn]++
				count := beforeCloseCounts[conn]
				closedInBeforeClose[conn] = conn.IsClosed()
				index := -1
				for i, c := range seenHealth {
					if c == conn {
						index = i
						break
					}
				}
				if index == -1 {
					seenHealth = append(seenHealth, conn)
					index = len(seenHealth) - 1
				}
				hookMu.Unlock()
				if count != 1 {
					return
				}
				switch index {
				case 0:
					close(entered1)
					<-release1
				case 1:
					close(entered2)
					<-release2
				}
			}
		})
		database, link := storetest.LinkedStore(t, base, gate)
		ctx := context.Background()

		// Warm health connection #1.
		if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
			t.Fatalf("warm health connection #1: %v", err)
		}
		if got := recorder.sessionDials(); got != 1 {
			t.Fatalf("health session dials after warm = %d; want 1", got)
		}

		// Fail probe #1 on held connection #1 -> raw socket #1 closes before Hijack,
		// retirement #1 blocks in BeforeClose.
		var conn1 *pgx.Conn
		gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
			conn1 = conn
			t.Cleanup(link.Hold(t, conn))
		})
		if err := database.Pool.PingHealthWithin(ctx, bound); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("held probe #1 = %v; want context.DeadlineExceeded", err)
		}
		testwait.Receive(t, "retirement #1 to enter BeforeClose", entered1)
		if !recorder.isSessionClosed(1) {
			t.Fatal("health socket #1 was not closed before retirement #1 entered BeforeClose")
		}

		// While retirement #1 is still blocked in BeforeClose, probe #2 must succeed on a fresh
		// connection (#2) dialed strictly after socket #1 closed.
		if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
			t.Fatalf("probe #2 while retirement #1 is held in BeforeClose: %v; want success", err)
		}
		if got := recorder.sessionDials(); got != 2 {
			t.Fatalf("health session dials after probe #2 = %d; want 2", got)
		}
		if !recorder.closedBeforeDialed(1, 2) {
			t.Fatalf("expected raw close of session #1 strictly before dial of session #2; events=%v", recorder.eventsSnapshot())
		}

		// Fail probe #2 while retirement #1 is still held in BeforeClose -> must fall back to
		// ordinary Release (no second retirement), closing raw socket #2 before Release and
		// holding the single pool permit while pgxpool's destructor runs BeforeClose on conn #2.
		var conn2 *pgx.Conn
		gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
			conn2 = conn
			t.Cleanup(link.Hold(t, conn))
		})
		if err := database.Pool.PingHealthWithin(ctx, bound); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("held probe #2 = %v; want context.DeadlineExceeded", err)
		}
		testwait.Receive(t, "fallback destructor #2 to enter BeforeClose", entered2)
		if !recorder.isSessionClosed(2) {
			t.Fatal("health socket #2 was not closed before fallback Release entered BeforeClose")
		}

		// Probe #3 runs while retirement #1 and fallback destructor #2 are both still in progress.
		// It must fail at its own bound without opening a third health connection.
		started := time.Now()
		err := database.Pool.PingHealthWithin(ctx, bound)
		elapsed := time.Since(started)
		if !errors.Is(err, context.DeadlineExceeded) || elapsed < bound || elapsed >= time.Second {
			t.Fatalf("probe #3 during active retirement + fallback destroy = %v after %s; want deadline exceeded at %s and before 1s", err, elapsed, bound)
		}
		if got := recorder.sessionDials(); got != 2 {
			t.Fatalf("health session dials during active retirement + fallback destroy = %d; want 2 (no third connection past ceiling)", got)
		}

		// Once fallback destructor #2 finishes (even while retirement #1 is still blocked),
		// the single health permit frees and probe #4 succeeds on session #3.
		unblock2()
		if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
			t.Fatalf("probe #4 after fallback destructor #2 finished: %v; want success", err)
		}
		if got := recorder.sessionDials(); got != 3 {
			t.Fatalf("health session dials after probe #4 = %d; want 3", got)
		}
		if !recorder.closedBeforeDialed(2, 3) {
			t.Fatalf("expected raw close of session #2 strictly before dial of session #3; events=%v", recorder.eventsSnapshot())
		}
		if maxOpen := recorder.maxOpenSessions(); maxOpen != 1 {
			t.Fatalf("max simultaneously open health session sockets = %d; want 1", maxOpen)
		}

		// Release retirement #1 and close the pool; verify BeforeClose ran exactly once per
		// closed health connection and observed a closed connection on both retired paths.
		unblock1()
		database.Pool.Close()

		hookMu.Lock()
		defer hookMu.Unlock()
		if conn1 == nil || conn2 == nil {
			t.Fatalf("expected both held connections to be recorded (conn1=%p conn2=%p)", conn1, conn2)
		}
		if got := beforeCloseCounts[conn1]; got != 1 {
			t.Errorf("BeforeClose count for hijacked conn #1 = %d; want 1", got)
		}
		if !closedInBeforeClose[conn1] {
			t.Errorf("hijacked conn #1 was not closed when BeforeClose ran")
		}
		if got := beforeCloseCounts[conn2]; got != 1 {
			t.Errorf("BeforeClose count for fallback-released conn #2 = %d; want 1", got)
		}
		if !closedInBeforeClose[conn2] {
			t.Errorf("fallback-released conn #2 was not closed when BeforeClose ran")
		}
		if len(beforeCloseCounts) != 3 {
			t.Errorf("BeforeClose ran on %d distinct health connections; want 3 (conn1, conn2, conn3)", len(beforeCloseCounts))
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
		tracked := storetest.Reopened(t, store.OpenTestStore(t), func(config *pgxpool.Config) {
			dial := config.ConnConfig.DialFunc
			config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := dial(ctx, network, address)
				if err != nil {
					return nil, err
				}
				return recorder.wrap(conn), nil
			}
		})
		linkedBase, link := storetest.LinkedStore(t, tracked, nil)

		var outerCloseBlocked atomic.Bool
		releaseOuter := make(chan struct{})
		var releaseOnce sync.Once
		unblockOuter := func() { releaseOnce.Do(func() { close(releaseOuter) }) }
		t.Cleanup(unblockOuter)

		var innerClosedFirst atomic.Bool
		var heldOnce sync.Once
		database := storetest.Reopened(t, linkedBase, func(config *pgxpool.Config) {
			config.MinConns, config.MinIdleConns = 0, 0
			config.ConnConfig.Tracer = gate
			dial := config.ConnConfig.DialFunc
			config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				inner, err := dial(ctx, network, address)
				if err != nil {
					return nil, err
				}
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
				}, nil
			}
		})
		ctx := context.Background()
		if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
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
		if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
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
		database := storetest.Reopened(t, store.OpenTestStore(t), func(config *pgxpool.Config) {
			config.MinConns, config.MinIdleConns = 0, 0
			config.ShouldPing = func(_ context.Context, params pgxpool.ShouldPingParams) bool {
				if params.Conn.Config().RuntimeParams["application_name"] == "dispatch-health" {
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
		if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
			t.Fatalf("warm health pool: %v", err)
		}
		if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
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
			tracer := &pairTracer{a: counter, b: gate}
			database, _ := storetest.LinkedStore(t, store.OpenTestStore(t), tracer)
			var stale *pgx.Conn
			gate.Arm(func(pgx.TraceQueryStartData) bool { return true }, func(_ context.Context, conn *pgx.Conn) {
				stale = conn
			})
			if err := database.Pool.PingHealthWithin(context.Background(), time.Second); err != nil {
				t.Fatalf("warm health connection: %v", err)
			}
			if err := stale.PgConn().Conn().Close(); err != nil {
				t.Fatalf("close idle health socket: %v", err)
			}
			before := counter.Count()
			if err := database.Pool.PingHealthWithin(context.Background(), time.Second); err != nil {
				t.Fatalf("probe over stale idle socket: %v; want success after one retry", err)
			}
			if got := counter.Count() - before; got != 2 {
				t.Fatalf("statements attempted on stale idle connection = %d; want 2 (1 failed + 1 retry)", got)
			}
		})

		t.Run("deadline timeout does not retry", func(t *testing.T) {
			counter := &storetest.StatementCounter{}
			gate := storetest.NewStatementGate()
			tracer := &pairTracer{a: counter, b: gate}
			database, link := storetest.LinkedStore(t, store.OpenTestStore(t), tracer)
			if err := database.Pool.PingHealthWithin(context.Background(), time.Second); err != nil {
				t.Fatalf("warm health connection: %v", err)
			}
			gate.Arm(func(pgx.TraceQueryStartData) bool { return true }, func(_ context.Context, conn *pgx.Conn) {
				t.Cleanup(link.Hold(t, conn))
			})
			before := counter.Count()
			started := time.Now()
			err := database.Pool.PingHealthWithin(context.Background(), bound)
			elapsed := time.Since(started)
			if !errors.Is(err, context.DeadlineExceeded) || elapsed < bound || elapsed >= 2*bound {
				t.Fatalf("timed-out probe = %v after %s; want deadline exceeded around 1x bound (%s)", err, elapsed, bound)
			}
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
			_, err := database.Pool.HealthyWithin(context.Background(), time.Second)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "42P01" {
				t.Fatalf("HealthyWithin on empty database = %v; want PgError 42P01", err)
			}
			if got := counter.Count() - before; got != 1 {
				t.Fatalf("statements attempted on PgError 42P01 = %d; want 1 (no retry)", got)
			}
		})

		t.Run("fatal PgError closing connection while context is live does not retry", func(t *testing.T) {
			counter := &storetest.StatementCounter{}
			gate := storetest.NewStatementGate()
			tracer := &pairTracer{a: counter, b: gate}
			database := storetest.Reopened(t, store.OpenTestStore(t), func(config *pgxpool.Config) {
				config.MinConns, config.MinIdleConns = 0, 0
				config.ConnConfig.Tracer = tracer
				dial := config.ConnConfig.DialFunc
				config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := dial(ctx, network, address)
					if err != nil {
						return nil, err
					}
					return &fatalPgErrorConn{Conn: conn}, nil
				}
			})
			ctx := context.Background()
			if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
				t.Fatalf("warm health connection: %v", err)
			}
			var target *pgx.Conn
			gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
				target = conn
				conn.PgConn().Conn().(*fatalPgErrorConn).armFatal("57P01", "terminating connection due to administrator command")
			})
			before := counter.Count()
			err := database.Pool.PingHealthWithin(ctx, time.Second)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "57P01" {
				t.Fatalf("probe after fatal ErrorResponse = %v; want PgError 57P01", err)
			}
			if target == nil || !target.IsClosed() {
				t.Fatalf("expected fatal PgError to close target connection (target=%p)", target)
			}
			if got := counter.Count() - before; got != 1 {
				t.Fatalf("statements attempted on fatal PgError 57P01 = %d; want 1 (no retry)", got)
			}
		})
	})

	t.Run("Close concurrency keeps health open until healthClosed and joins retirements", func(t *testing.T) {
		gate := storetest.NewStatementGate()
		var hookMu sync.Mutex
		beforeCloseCounts := map[*pgx.Conn]int{}
		var observed []*pgx.Conn

		base := storetest.Reopened(t, store.OpenTestStore(t), func(config *pgxpool.Config) {
			config.BeforeClose = func(conn *pgx.Conn) {
				if conn.Config().RuntimeParams["application_name"] != "dispatch-health" {
					return
				}
				hookMu.Lock()
				beforeCloseCounts[conn]++
				hookMu.Unlock()
			}
			config.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
				if conn.Config().RuntimeParams["application_name"] == "dispatch-health" {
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
		if err := database.Pool.PingHealthWithin(ctx, time.Second); err != nil {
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
		testwait.Until(t, "Pool.Close to begin refusing separate pools", func() (error, bool) {
			_, err := database.Pool.Rooms()
			return err, errors.Is(err, store.ErrPoolClosed)
		})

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
				probeErrs <- database.Pool.PingHealthWithin(ctx, time.Second)
			}()
		}
		probesWG.Wait()
		close(probeErrs)
		for probeErr := range probeErrs {
			if probeErr != nil {
				t.Errorf("concurrent health probe while Close waited on shared pool: %v; want nil", probeErr)
			}
		}

		// Now let Pool.Close finish closing the shared pool, health pool, and any retirement.
		releaseShared()
		testwait.Receive(t, "Pool.Close to finish closing health and retirements", closed)

		if err := database.Pool.PingHealthWithin(ctx, time.Second); !errors.Is(err, store.ErrPoolClosed) {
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

type socketEvent struct {
	kind string
	id   int
}

// healthSocketRecorder wraps dialed sockets and tracks non-cancel session dials and closes.
// PostgreSQL CancelRequest dials write the 16-byte cancel code 80877102 on their first write.
type healthSocketRecorder struct {
	mu          sync.Mutex
	nextID      int
	openCount   int
	maxOpen     int
	events      []socketEvent
	closedByID  map[int]bool
	sessionByID map[int]bool
}

func (r *healthSocketRecorder) wrap(conn net.Conn) net.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closedByID == nil {
		r.closedByID = make(map[int]bool)
		r.sessionByID = make(map[int]bool)
	}
	r.nextID++
	id := r.nextID
	r.sessionByID[id] = true
	r.openCount++
	if r.openCount > r.maxOpen {
		r.maxOpen = r.openCount
	}
	r.events = append(r.events, socketEvent{kind: "dial", id: id})
	return &recordedConn{Conn: conn, recorder: r, id: id}
}

func (r *healthSocketRecorder) markCancel(id int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.sessionByID[id] {
		return
	}
	delete(r.sessionByID, id)
	if !r.closedByID[id] {
		r.openCount--
	}
	// Recompute maxOpen excluding cancel sockets.
	open, maxOpen := 0, 0
	for _, ev := range r.events {
		if !r.sessionByID[ev.id] {
			continue
		}
		if ev.kind == "dial" {
			open++
			if open > maxOpen {
				maxOpen = open
			}
		} else if ev.kind == "close" {
			open--
		}
	}
	r.maxOpen = maxOpen
}

func (r *healthSocketRecorder) noteClose(id int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closedByID[id] {
		return
	}
	r.closedByID[id] = true
	if r.sessionByID[id] {
		r.openCount--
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
	return r.maxOpen
}

func (r *healthSocketRecorder) isSessionClosed(ordinal int) bool {
	ids := r.sessionIDs()
	if ordinal < 1 || ordinal > len(ids) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closedByID[ids[ordinal-1]]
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

type pairTracer struct {
	a, b pgx.QueryTracer
}

func (p *pairTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = p.a.TraceQueryStart(ctx, conn, data)
	return p.b.TraceQueryStart(ctx, conn, data)
}

func (p *pairTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	p.a.TraceQueryEnd(ctx, conn, data)
	p.b.TraceQueryEnd(ctx, conn, data)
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

func (c *fatalPgErrorConn) armFatal(code, message string) {
	var body []byte
	body = append(body, 'S')
	body = append(body, "FATAL"...)
	body = append(body, 0, 'C')
	body = append(body, code...)
	body = append(body, 0, 'M')
	body = append(body, message...)
	body = append(body, 0, 0)
	frame := make([]byte, 5+len(body))
	frame[0] = 'E'
	binary.BigEndian.PutUint32(frame[1:5], uint32(4+len(body)))
	copy(frame[5:], body)

	c.mu.Lock()
	c.armed = true
	c.reply = frame
	c.mu.Unlock()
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
