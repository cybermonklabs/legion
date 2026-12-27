package events

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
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
	var before int64
	if err := database.Pool.QueryRow(t.Context(), `select (extract(epoch from clock_timestamp()) * 1000)::bigint`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := RaiseIDs(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	value, called := readSequence(t, database)
	if value < before || !called {
		t.Fatalf("raised sequence = %d (called %t), want at least database clock %d and called", value, called, before)
	}
}

func TestRaiseIDsLeavesASequenceAboveTheClockUntouched(t *testing.T) {
	t.Parallel()
	for _, called := range []bool{false, true} {
		database := storetest.Open(t)
		const ahead = int64(8_000_000_000_000_000)
		sequenceSQL(t, database, `select setval('public.events_id_seq', $1, $2)`, ahead, called)
		if err := RaiseIDs(t.Context(), database.Pool); err != nil {
			t.Fatal(err)
		}
		if value, gotCalled := readSequence(t, database); value != ahead || gotCalled != called {
			t.Fatalf("sequence = %d (called %t), want unchanged %d (called %t)", value, gotCalled, ahead, called)
		}
	}
}

func TestRaiseIDsRefusesAnOpenEventWriterWithoutChangingTheSequence(t *testing.T) {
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
	if err := RaiseIDs(t.Context(), database.Pool); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("an open writer answered %v, want lock timeout 55P03", err)
	}
	if value, called := readSequence(t, database); value != event.ID || !called {
		t.Fatalf("sequence under an open writer = %d (called %t), want unchanged %d", value, called, event.ID)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := RaiseIDs(t.Context(), database.Pool); err != nil {
		t.Fatalf("raise after the open writer rolled back: %v", err)
	}
}

func TestRaiseIDsReturnsAnErrorOtherThanALockTimeout(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sequenceSQL(t, database, `alter sequence public.events_id_seq rename to missing_events_id_seq`)
	if err := RaiseIDs(t.Context(), database.Pool); err == nil {
		t.Fatal("a missing sequence did not stop startup")
	}
}

func TestTwoRaiseIDsSerializeWithDrawsBetweenThem(t *testing.T) {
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
	drawn := make(chan int64, 1)
	failed := make(chan error, 1)
	go func() {
		var id int64
		err := database.Pool.QueryRow(t.Context(), `select nextval('public.events_id_seq')`).Scan(&id)
		if err != nil {
			failed <- err
			return
		}
		drawn <- id
	}()
	testwait.Until(t, "a draw waiting behind the raise", func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_locks where not granted and $1::integer = any(pg_blocking_pids(pid))`, firstRaise.pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	second := make(chan error, 1)
	go func() { second <- RaiseIDs(t.Context(), database.Pool) }()
	testwait.Until(t, "the second raise queued behind the first", func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_locks where not granted and $1::integer = any(pg_blocking_pids(pid))`, firstRaise.pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting >= 2
	})
	release <- struct{}{}
	if err := testwait.Receive(t, "the first raise", raised); err != nil {
		t.Fatal(err)
	}
	var id int64
	select {
	case id = <-drawn:
	case err := <-failed:
		t.Fatal(err)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if err := testwait.Receive(t, "the second raise", second); err != nil {
		t.Fatal(err)
	}
	value, _ := readSequence(t, database)
	if value < id || id <= firstRaise.floor {
		t.Fatalf("sequence %d after draw %d and two raises, first raise %d", value, id, firstRaise.floor)
	}
}

func TestAnUnlockedRaiseCanMoveTheSequenceBackAfterADraw(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const initial = int64(8_000_000_000_000_000)
	sequenceSQL(t, database, `select setval('public.events_id_seq', $1, true)`, initial)
	hold, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(t.Context(), `select pg_advisory_xact_lock(7351, 1)`); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(t.Context(), `with observed as materialized (
			select last_value from public.events_id_seq
		), waited as materialized (
			select last_value, pg_advisory_xact_lock(7351, 1) from observed
		) select setval('public.events_id_seq', greatest(last_value,
			(extract(epoch from clock_timestamp()) * 1000)::bigint), true) from waited`)
		ended <- err
	}()
	storetest.WaitForLockWaiters(t, hold, 1)
	sequenceSQL(t, database, `select nextval('public.events_id_seq')`)
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the unlocked raise", ended); err != nil {
		t.Fatal(err)
	}
	value, _ := readSequence(t, database)
	if value != initial {
		t.Fatalf("unlocked control left sequence %d, want stale value %d", value, initial)
	}
	t.Logf("control: unlocked greatest moved the sequence backward from %d to %d", initial+1, value)
}
