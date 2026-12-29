package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func keyFree(t *testing.T, conn *pgx.Conn, key int64) bool {
	t.Helper()
	var granted bool
	if err := conn.QueryRow(context.Background(), "select pg_try_advisory_lock($1) and pg_advisory_unlock($1)", key).Scan(&granted); err != nil {
		t.Errorf("try key %d: %v", key, err)
	}
	return granted
}
