package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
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
	holderIdle, letFunctionUseHolder := context.WithCancel(ctx)
	defer letFunctionUseHolder()
	type inside struct{ clickHouseFree, migrationFree bool }
	held := make(chan inside, 1)
	done := make(chan error, 1)
	go func() {
		done <- store.WithClickHouseMigrationKey(ctx, func(context.Context, func(context.Context) error) error {
			close(ran)
			<-holderIdle.Done()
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
	letFunctionUseHolder()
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

func TestWithClickHouseMigrationKeysHeldEndsWithItsSession(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := testwait.Context(t)
	other, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect another session: %v", err)
	}
	t.Cleanup(func() { _ = other.Close(context.WithoutCancel(ctx)) })
	if err := store.WithClickHouseMigrationKey(ctx, func(ctx context.Context, held func(context.Context) error) error {
		if err := held(ctx); err != nil {
			t.Errorf("while its session holds the key, held = %v, want nil", err)
		}
		if _, err := other.Exec(ctx, `
			select pg_terminate_backend(pid) from pg_locks
			where locktype = 'advisory' and granted and (classid::bigint << 32) | objid::bigint = $1
				and database = (select oid from pg_database where datname = current_database())
		`, clickHouseMigrationLockKey); err != nil {
			return err
		}
		testwait.Until(t, "another session to be granted the key", func() (bool, bool) {
			free := keyFree(t, other, clickHouseMigrationLockKey)
			return free, free
		})
		if err := held(ctx); err == nil {
			t.Error("once another session can take the key, held = nil, want an error")
		}
		return nil
	}); err != nil {
		t.Fatalf("WithClickHouseMigrationKey = %v, want nil", err)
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
