package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// WithClickHouseMigrationKey runs its function only while its session holds
// clickHouseMigrationLockKey, and frees the key when it returns. While another session holds the
// key the runner polls and has not run the function; once that session lets the key go, the
// function runs with the key held, so a third session is refused it, while the Postgres runner's
// own key stays free, since the two never wait on each other; after the return the key is free.
// Control: a runner that took no key would run the function while the holder still had it, which
// the first check fails on.
func TestWithClickHouseMigrationKeyRunsOnlyWhileItHoldsItsOwnKey(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the session that holds the key first: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close(context.WithoutCancel(ctx)) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", clickHouseMigrationLockKey); err != nil {
		t.Fatalf("take the ClickHouse migration key on the test's own session: %v", err)
	}
	ran := make(chan struct{})
	type inside struct{ clickHouseFree, migrationFree bool }
	held := make(chan inside, 1)
	done := make(chan error, 1)
	go func() {
		done <- store.WithClickHouseMigrationKey(ctx, func(context.Context) error {
			close(ran)
			held <- inside{clickHouseFree: keyFree(t, holder, clickHouseMigrationLockKey), migrationFree: keyFree(t, holder, migrationLockKey)}
			return nil
		})
	}()
	waitForPollingBackend(t, store)
	select {
	case <-ran:
		t.Fatal("the function ran while another session held the ClickHouse migration key")
	default:
	}
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", clickHouseMigrationLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	if err := testwait.Receive(t, "the runner to run its function once the key was free", done); err != nil {
		t.Fatalf("WithClickHouseMigrationKey = %v, want nil", err)
	}
	if got := <-held; got.clickHouseFree || !got.migrationFree {
		t.Errorf("inside the function, another session took the ClickHouse key: %t, the migration key: %t; want refused and taken", got.clickHouseFree, got.migrationFree)
	}
	if !keyFree(t, holder, clickHouseMigrationLockKey) {
		t.Error("after WithClickHouseMigrationKey returned, another session was refused the ClickHouse migration key")
	}
}

// While WithClickHouseMigrationKey's function runs, as the ClickHouse runner's statements over
// HTTP do, the backend that holds the key has no transaction open and sits idle, and no backend of
// the database waits for a lock: the key holds no transaction of the server, and none waits behind
// it. Control: the function run inside a transaction of the key's connection, as an apply wrapped
// in one would be, fails the first check.
func TestTheClickHouseKeysConnectionHoldsNoTransactionWhileItsFunctionRuns(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	observer, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the session that watches the key's backend: %v", err)
	}
	t.Cleanup(func() { _ = observer.Close(context.WithoutCancel(ctx)) })
	var pid int32
	var open bool
	var state string
	var waiting int
	if err := store.WithClickHouseMigrationKey(ctx, func(context.Context) error {
		return observer.QueryRow(ctx, `
			select l.pid, a.xact_start is not null, coalesce(a.state, ''),
				(select count(*) from pg_locks w join pg_stat_activity b on b.pid = w.pid
					where not w.granted and b.datname = current_database())
			from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.locktype = 'advisory' and l.granted and l.objsubid = 1
				and ((l.classid::bigint << 32) | l.objid::bigint) = $1
		`, clickHouseMigrationLockKey).Scan(&pid, &open, &state, &waiting)
	}); err != nil {
		t.Fatalf("read the key's backend while the function ran: %v", err)
	}
	if open || state != "idle" {
		t.Errorf("while the function ran, the key's backend %d had a transaction open: %t, in state %q; want none, idle", pid, open, state)
	}
	if waiting != 0 {
		t.Errorf("while the function ran, %d lock requests of the database waited, want none", waiting)
	}
}

// keyFree reports whether conn's session can take key at once, and gives it back if it did.
func keyFree(t *testing.T, conn *pgx.Conn, key int64) bool {
	t.Helper()
	var granted bool
	if err := conn.QueryRow(context.Background(), "select pg_try_advisory_lock($1) and pg_advisory_unlock($1)", key).Scan(&granted); err != nil {
		t.Errorf("try key %d: %v", key, err)
	}
	return granted
}
