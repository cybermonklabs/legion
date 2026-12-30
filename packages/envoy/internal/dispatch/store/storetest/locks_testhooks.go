//go:build testhooks

package storetest

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// AwaitWriterInMemory waits until a write of database's own process waits for its turn with no
// connection (store.Pool.BeginInTurn), or until it answers.
func AwaitWriterInMemory[T any](t testing.TB, database *store.Store, what string, answered <-chan T) (answer T, early bool) {
	t.Helper()
	type seen struct {
		answer  T
		early   bool
		waiting int
	}
	got := testwait.Until(t, what+" to wait for its turn in memory, or to answer (the writers in memory last read)", func() (seen, bool) {
		select {
		case early := <-answered:
			return seen{answer: early, early: true}, true
		default:
		}
		waiting := database.Pool.WritersInMemoryForTest()
		return seen{waiting: waiting}, waiting > 0
	})
	return got.answer, got.early
}

// AnswerAfterWait is what write answers after it waited in memory for the locks that hold took in
// database's own process, while change ran in another process. A change that needs one of these
// locks gets it before write does.
func AnswerAfterWait[T any](t testing.TB, database *store.Store, hold func(ctx context.Context, tx pgx.Tx) error, write func() T, change func(other *store.Store) error) T {
	t.Helper()
	const elsewhere = "the process of the change"
	other := Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = elsewhere
	})
	limits := other.Pool.TurnLimits()
	limits.GiveWay = 0
	other.Pool.SetTurnLimitsForTest(limits)

	holder, err := database.Pool.BeginInTurn(testwait.Context(t), hold)
	if err != nil {
		t.Fatalf("take the locks that the write waits for: %v", err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	answered := make(chan T, 1)
	go func() { answered <- write() }()
	if answer, early := awaitLockWaiter(t, database, answered); early {
		t.Fatalf("the write answered %+v while its lock was held", answer)
	}

	changed, ended := make(chan error, 1), false
	go func() { changed <- change(other) }()
	testwait.Until(t, "the change to end, or to stand in Postgres's line", func() (stands, done bool) {
		select {
		case err = <-changed:
			ended = true
			return false, true
		default:
		}
		if err := database.Pool.QueryRow(testwait.ReadingContext(t), `select exists (select from pg_stat_activity
			where datname = current_database() and application_name = $1 and wait_event_type = 'Lock')`, elsewhere).Scan(&stands); err != nil {
			t.Fatalf("read whether the change waits at a lock: %v", err)
		}
		return stands, stands
	})
	release()
	answer := testwait.Receive(t, "the write to answer once its lock is free", answered)
	if !ended {
		err = testwait.Receive(t, "the change to end once its lock is free", changed)
	}
	if err != nil {
		t.Fatalf("the change during the wait: %v", err)
	}
	return answer
}

func awaitLockWaiter[T any](t testing.TB, database *store.Store, answered <-chan T) (answer T, early bool) {
	t.Helper()
	testwait.Until(t, "the write to wait at a lock", func() (int, bool) {
		select {
		case answer = <-answered:
			early = true
			return 0, true
		default:
		}
		return SomeLockWaits(t, database)
	})
	return answer, early
}

func SomeLockWaits(t testing.TB, database *store.Store) (waiting int, some bool) {
	t.Helper()
	if err := database.Pool.QueryRow(testwait.ReadingContext(t), `select count(*) from pg_stat_activity
		where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	return waiting, waiting > 0
}
