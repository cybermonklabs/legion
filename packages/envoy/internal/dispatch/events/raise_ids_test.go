package events

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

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
