//go:build failover

package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	lockRoomDatabase = "dispatch_test_lock_room"
	lockRoomIssues   = 1000
	lockRoomMultiple = 4
	// lockRoom is above the locks of the copy's widest step, which drops the tables of its scratch schema,
	// and below those of a step that locks each issue of the replicas.
	lockRoom = 2500
)

// TestACopyOfMoreIssuesThanTheServerHasRoomForLocksEnds leaves the copy lockRoom entries of the server's
// lock table. Low settings alone would not: Postgres lends the table the shared memory that nothing else
// uses, which is room for thousands of locks. So another session takes locks until none is left, and
// gives lockRoom of them back.
func TestACopyOfMoreIssuesThanTheServerHasRoomForLocksEnds(t *testing.T) {
	ctx := failoverContext(t)
	run := startFailoverInstance(t)
	postgresProgram(t, nil, "createdb", "--maintenance-db", run.dsn("postgres"), lockRoomDatabase)
	database, err := store.Open(ctx, run.dsn(lockRoomDatabase))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := writeManyIssues(t, ctx, database, lockRoomIssues); err != nil {
		t.Fatal(err)
	}

	full := func(err error) bool {
		var refused *pgconn.PgError
		return errors.As(err, &refused) && refused.Code == "53200"
	}
	other, err := pgx.Connect(ctx, run.dsn(failoverDatabase))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close(context.WithoutCancel(ctx)) })
	if _, err := other.Exec(ctx, `select pg_advisory_lock(n) from generate_series(1, 1000000) n`); !full(err) {
		t.Fatalf("premise: the session that fills the lock table ended with %v, want 53200", err)
	}
	if _, err := other.Exec(ctx, `select pg_advisory_unlock(n) from generate_series(1, $1::integer) n`, lockRoom); err != nil {
		t.Fatal(err)
	}
	const replicated = (lockRoomMultiple - 1) * lockRoomIssues
	if _, err := database.Pool.Exec(ctx, `select pg_advisory_xact_lock(-n) from generate_series(1, $1::integer) n`, replicated); !full(err) {
		t.Fatalf("premise: a transaction that takes a lock for each of the replicas' %d issues ended with %v, want 53200", replicated, err)
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "lock-room", Multiple: lockRoomMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("the copy: %v", err)
	}
	if issues := countTable(t, ctx, database.Pool, "issues"); issues != lockRoomMultiple*lockRoomIssues {
		t.Errorf("the copy holds %d issues, want %d", issues, lockRoomMultiple*lockRoomIssues)
	}
}
