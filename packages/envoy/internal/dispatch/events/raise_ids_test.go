package events

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readSequence(t *testing.T, database *store.Store) (int64, bool) {
	t.Helper()
	var value int64
	var called bool
	if err := database.Pool.QueryRow(t.Context(), `select last_value, is_called from public.events_id_seq`).Scan(&value, &called); err != nil {
		t.Fatal(err)
	}
	return value, called
}

func readClockMillis(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var millis int64
	if err := database.Pool.QueryRow(t.Context(), `select (extract(epoch from clock_timestamp()) * 1000)::bigint`).Scan(&millis); err != nil {
		t.Fatal(err)
	}
	return millis
}

func sequenceSQL(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestRaiseIDsRaisesAnUnusedSequenceToTheDatabaseClock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sequenceSQL(t, database, `select setval('public.events_id_seq', 1, false)`)
	before := readClockMillis(t, database)
	if err := RaiseIDs(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	value, called := readSequence(t, database)
	if value < before || !called {
		t.Fatalf("raised sequence = %d (called %t), want at least database clock %d and called", value, called, before)
	}
}

func TestRaiseIDsHonorsTheMarginBoundary(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sequenceSQL(t, database, `create schema raise_ids_clock;
		create function raise_ids_clock.clock_timestamp() returns timestamptz language sql as
		$$ select timestamptz '2027-01-15 08:00:00+00' $$`)
	pool := storetest.Traced(t, database.Pool, nil, map[string]string{"search_path": "raise_ids_clock, pg_catalog, public"})
	const clock = int64(1_800_000_000_000)
	for _, row := range []struct {
		behind int64
		raised bool
	}{{60_001, true}, {60_000, false}} {
		for _, called := range []bool{false, true} {
			before := clock - row.behind
			sequenceSQL(t, database, `select setval('public.events_id_seq', $1, $2)`, before, called)
			if err := RaiseIDs(t.Context(), pool); err != nil {
				t.Fatal(err)
			}
			want, wantCalled := before, called
			if row.raised {
				want, wantCalled = clock, true
			}
			if value, gotCalled := readSequence(t, database); value != want || gotCalled != wantCalled {
				t.Errorf("%d behind, called %t: sequence = %d (called %t), want %d (called %t)", row.behind, called, value, gotCalled, want, wantCalled)
			}
		}
	}
}

func TestRaiseIDsLeavesASequenceAboveOrWithinTheMarginOfTheClockUntouched(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		target func(clock int64) int64
	}{
		{name: "above the clock", target: func(int64) int64 { return 8_000_000_000_000_000 }},
		{name: "within the margin", target: func(clock int64) int64 { return clock - 200 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, called := range []bool{false, true} {
				database := storetest.Open(t)
				want := tc.target(readClockMillis(t, database))
				sequenceSQL(t, database, `select setval('public.events_id_seq', $1, $2)`, want, called)
				if err := RaiseIDs(t.Context(), database.Pool); err != nil {
					t.Fatal(err)
				}
				if value, gotCalled := readSequence(t, database); value != want || gotCalled != called {
					t.Fatalf("sequence = %d (called %t), want unchanged %d (called %t)", value, gotCalled, want, called)
				}
			}
		})
	}
}

func TestRaiseIDsSucceedsWhileAnEventWriterHoldsADrawnIDOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	event, err := NewBroker().Append(t.Context(), tx, model.Event{
		Type: "priority.updated", Actor: model.Actor{Kind: "system", ID: "test"},
		Payload: model.PriorityEventPayload{ID: "test", Change: model.PriorityChanged},
	})
	if err != nil {
		t.Fatal(err)
	}
	before := readClockMillis(t, database)
	if err := RaiseIDs(t.Context(), database.Pool); err != nil {
		t.Fatalf("raise while an event writer holds a drawn id open: %v", err)
	}
	raised, called := readSequence(t, database)
	if raised < before || !called {
		t.Fatalf("raised sequence = %d (called %t), want at least database clock %d and called", raised, called, before)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var storedID int64
	if err := database.Pool.QueryRow(t.Context(), `select id from public.events where id = $1`, event.ID).Scan(&storedID); err != nil {
		t.Fatalf("read the open writer's committed event %d: %v", event.ID, err)
	}
	if storedID != event.ID {
		t.Fatalf("committed event id = %d, want original drawn id %d", storedID, event.ID)
	}
	after := appendEvent(t, database, NewBroker(), model.Event{
		Type: "priority.updated", Actor: model.Actor{Kind: "system", ID: "test"},
		Payload: model.PriorityEventPayload{ID: "test", Change: model.PriorityChanged},
	})
	if after.ID <= raised {
		t.Fatalf("next event after raise = %d, want above %d", after.ID, raised)
	}
}

func TestRaiseIDsReturnsAnErrorWhenTheSequenceIsMissing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sequenceSQL(t, database, `alter sequence public.events_id_seq rename to missing_events_id_seq`)
	if err := RaiseIDs(t.Context(), database.Pool); err == nil {
		t.Fatal("a missing sequence did not stop startup")
	}
}

// The control is the same wait with no bound: it is still queued when the bounded raise has ended.
func TestARaiseBehindAHungRaiseEndsInTimeAndNamesItsCause(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sequenceSQL(t, database, `select setval('public.events_id_seq', 1, false)`)
	openConnections(t, database.Pool, 3)
	hung, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hung.Rollback(context.Background()) }()
	if err := lockEventIDs(t.Context(), hung); err != nil {
		t.Fatal(err)
	}
	unbounded := make(chan error, 1)
	go func() {
		tx, err := database.Pool.Begin(t.Context())
		if err == nil {
			err = lockEventIDs(t.Context(), tx)
			_ = tx.Rollback(context.Background())
		}
		unbounded <- err
	}()
	storetest.WaitForLockWaiters(t, hung, 1)

	const lockWait = 200 * time.Millisecond
	err = raiseEndsBy(t, database.Pool, "the raise behind a hung one", lockWait, time.Minute, lockWait)
	if err == nil || !strings.Contains(err.Error(), "waited 200ms for the lock of another event id raise") || !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("a raise behind a hung one answered %v, want the lock timeout and its cause", err)
	}
	if value, called := readSequence(t, database); value != 1 || called {
		t.Fatalf("the raise that gave up left the sequence at %d (called %t), want it untouched", value, called)
	}
	stillWaits(t, unbounded, "the wait with no bound")

	if err := hung.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the wait with no bound", unbounded); err != nil {
		t.Fatal(err)
	}
	raiseReachesTheClock(t, database)
}

// The control is a raise with a longer bound: it still waits for a connection when the bounded one
// has ended.
func TestARaiseWithNoFreeConnectionEndsByItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var held []*pgxpool.Conn
	release := func() {
		for _, conn := range held {
			conn.Release()
		}
		held = nil
	}
	defer release()
	for range database.Pool.Stat().MaxConns() {
		conn, err := database.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	longer := make(chan error, 1)
	go func() { longer <- RaiseIDs(t.Context(), database.Pool) }()

	const bound = 200 * time.Millisecond
	if err := raiseEndsBy(t, database.Pool, "the raise with no free connection", time.Minute, bound, bound); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a raise with no free connection answered %v, want its deadline", err)
	}
	stillWaits(t, longer, "the raise with a longer bound")
	release()
	if err := testwait.Receive(t, "the raise with a longer bound", longer); err != nil {
		t.Fatal(err)
	}
}

func TestARaiseWhoseCommitStallsEndsByItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	atCommit := make(chan struct{})
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }, func(ctx context.Context, _ *pgx.Conn) {
		close(atCommit)
		<-ctx.Done()
	})
	traced := storetest.TracedStore(t, database, gate)
	openConnections(t, traced.Pool, 1)
	const bound = 500 * time.Millisecond
	if err := raiseEndsBy(t, traced.Pool, "the raise whose commit stalls", time.Minute, bound, bound); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a raise whose commit stalled answered %v, want its deadline", err)
	}
	select {
	case <-atCommit:
	default:
		t.Fatal("the raise ended before its commit, so no commit stalled")
	}
	raiseReachesTheClock(t, database)
}

// openConnections leaves n idle connections in pool, so a bounded raise spends no time to open one.
func openConnections(t *testing.T, pool *store.Pool, n int) {
	t.Helper()
	var opened []*pgxpool.Conn
	for range n {
		conn, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		opened = append(opened, conn)
	}
	for _, conn := range opened {
		conn.Release()
	}
}

func raiseEndsBy(t *testing.T, pool *store.Pool, what string, lockWait, bound, deadline time.Duration) error {
	t.Helper()
	meter := testwait.StartStallMeter(t)
	ended, start := make(chan error, 1), time.Now()
	go func() { ended <- raiseIDs(t.Context(), pool, lockWait, bound) }()
	return testwait.EndsByItsDeadline(t, meter, what, start, deadline, ended)
}

func stillWaits(t *testing.T, ended <-chan error, what string) {
	t.Helper()
	select {
	case err := <-ended:
		t.Fatalf("control: %s ended with %v, want it to wait still", what, err)
	default:
	}
}

func raiseReachesTheClock(t *testing.T, database *store.Store) {
	t.Helper()
	before := readClockMillis(t, database)
	if err := RaiseIDs(t.Context(), database.Pool); err != nil {
		t.Fatalf("the next raise: %v", err)
	}
	if value, _ := readSequence(t, database); value < before-raiseIDsMargin {
		t.Fatalf("the next raise left the sequence at %d, more than the margin below %d", value, before)
	}
}

// The writer that stays open and the ids drawn while the raise holds its lock do not keep the raise
// from its end. The control waits for the open writer, as a raise that locked the events table would.
func TestARaiseFinishesWhileWritersDrawIDs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sequenceSQL(t, database, `select setval('public.events_id_seq', 1, false)`)
	open, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Rollback(context.Background()) }()
	if _, err := NewBroker().Append(t.Context(), open, model.Event{
		Type: "priority.updated", Actor: model.Actor{Kind: "system", ID: "test"},
		Payload: model.PriorityEventPayload{ID: "test", Change: model.PriorityChanged},
	}); err != nil {
		t.Fatal(err)
	}

	gate := storetest.NewStatementGate()
	locked, proceed := make(chan struct{}), make(chan struct{})
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.HasPrefix(data.SQL, "select setval(") }, func(ctx context.Context, _ *pgx.Conn) {
		close(locked)
		select {
		case <-proceed:
		case <-ctx.Done():
		}
	})
	before := readClockMillis(t, database)
	raised := make(chan error, 1)
	traced := storetest.TracedStore(t, database, gate)
	go func() { raised <- RaiseIDs(t.Context(), traced.Pool) }()
	testwait.Receive(t, "the raise holding its lock", locked)
	for range 100 {
		sequenceSQL(t, database, `select nextval('public.events_id_seq')`)
	}
	close(proceed)
	if err := testwait.Receive(t, "the raise after ids were drawn in it", raised); err != nil {
		t.Fatal(err)
	}
	if value, _ := readSequence(t, database); value < before {
		t.Fatalf("the raise left the sequence at %d, want at least %d", value, before)
	}

	control, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = control.Rollback(context.Background()) }()
	if _, err := control.Exec(t.Context(), `set local lock_timeout = '200ms'`); err != nil {
		t.Fatal(err)
	}
	if _, err := control.Exec(t.Context(), `lock table public.events in share row exclusive mode`); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("control: a raise that waits for the open writer answered %v, want the lock timeout", err)
	}
}

func TestTwoRaiseIDsSerializeWithoutMovingTheSequenceBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	type raisedAt struct {
		pid   uint32
		floor int64
	}
	atCommit, release := make(chan raisedAt, 1), make(chan struct{})
	defer close(release)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "commit" }, func(ctx context.Context, conn *pgx.Conn) {
		var floor int64
		if err := conn.QueryRow(ctx, `select last_value from public.events_id_seq`).Scan(&floor); err != nil {
			t.Error(err)
		}
		atCommit <- raisedAt{pid: conn.PgConn().PID(), floor: floor}
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	first := storetest.TracedStore(t, database, gate)
	raised := make(chan error, 1)
	go func() { raised <- RaiseIDs(t.Context(), first.Pool) }()
	firstRaise := testwait.Receive(t, "the first raise before its commit", atCommit)

	second := make(chan error, 1)
	go func() { second <- RaiseIDs(t.Context(), database.Pool) }()
	testwait.Until(t, "the second raise queued behind the first's advisory lock", func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_locks
			where not granted and locktype = 'advisory' and $1::integer = any(pg_blocking_pids(pid))
		`, firstRaise.pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})

	var drawn int64
	if err := database.Pool.QueryRow(t.Context(), `select nextval('public.events_id_seq')`).Scan(&drawn); err != nil {
		t.Fatalf("draw while the first raise holds its advisory lock: %v", err)
	}
	if drawn <= firstRaise.floor {
		t.Fatalf("drawn id %d is not above first raise %d", drawn, firstRaise.floor)
	}

	release <- struct{}{}
	if err := testwait.Receive(t, "the first raise", raised); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second raise", second); err != nil {
		t.Fatal(err)
	}
	value, _ := readSequence(t, database)
	if value < drawn {
		t.Fatalf("sequence moved backward to %d below drawn id %d (first raise %d)", value, drawn, firstRaise.floor)
	}
}

func TestTwoUnlockedRaisesCanMoveTheSequenceBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sequenceSQL(t, database, `select setval('public.events_id_seq', 1, false)`)
	hold, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(t.Context(), `select pg_advisory_xact_lock(7351, 1)`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		millis int64
		err    error
	}
	ended := make(chan result, 1)
	go func() {
		var millis, set int64
		err := database.Pool.QueryRow(t.Context(), `with snap as materialized (
			select last_value, (extract(epoch from clock_timestamp()) * 1000)::bigint as millis
			from public.events_id_seq
		), waited as materialized (
			select last_value, millis, pg_advisory_xact_lock(7351, 1) from snap
		) select millis, setval('public.events_id_seq', millis, true) from waited where last_value < millis - 60000`).Scan(&millis, &set)
		ended <- result{millis: millis, err: err}
	}()
	storetest.WaitForLockWaiters(t, hold, 1)
	afterSnap := readClockMillis(t, database)
	testwait.Until(t, "the database clock to advance past the paused raise's reading", func() (int64, bool) {
		now := readClockMillis(t, database)
		return now, now > afterSnap+1
	})
	if err := RaiseIDs(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	second, _ := readSequence(t, database)
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := testwait.Receive(t, "the unlocked raise", ended)
	if first.err != nil {
		t.Fatal(first.err)
	}
	value, _ := readSequence(t, database)
	if first.millis >= second || value != first.millis {
		t.Fatalf("unlocked control: first=%d second=%d final=%d, want final == first < second", first.millis, second, value)
	}
	t.Logf("control: unlocked raise moved the sequence backward from %d to %d", second, value)
}
