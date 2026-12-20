package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LeaveTextTreePartitionPending starts a concurrent detach of name, a partition of text_trees, and
// ends it while the detach waits for a transaction that holds a lock on text_trees, after its first
// step committed: the partition is left pending (pg_inherits.inhdetachpending), as a newer build's
// retention leaves it when its detach runs past its statement_timeout or its pod stops. Package
// store's own tests keep a copy of their own (leaveDetachPending), since they cannot import this
// package. Its two connections, the holder's and the detacher's, close when it returns, on a
// failure too (t.Fatal runs deferred calls), so a test holds neither past this call and registers
// no cleanup.
func LeaveTextTreePartitionPending(t testing.TB, database *store.Store, name string) {
	t.Helper()
	ctx := context.Background()
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	holder := connect()
	defer func() { _ = holder.Close(context.Background()) }()
	detacher := connect()
	defer func() { _ = detacher.Close(context.Background()) }()
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `select from public.text_trees limit 0`); err != nil {
		t.Fatalf("hold a lock on text_trees: %v", err)
	}
	if _, err := detacher.Exec(ctx, `set statement_timeout = '1s'`); err != nil {
		t.Fatal(err)
	}
	_, err = detacher.Exec(ctx, `alter table public.text_trees detach partition `+pgx.Identifier{"public", name}.Sanitize()+` concurrently`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("the detach of %s beside a holder of text_trees answered %v, want its statement timeout 57014", name, err)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	partitions, err := store.TextTreePartitions(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the partitions of text_trees: %v", err)
	}
	for _, p := range partitions {
		if p.Name == name && p.DetachPending {
			return
		}
	}
	t.Fatalf("control: %s is not pending after the interrupted detach: %+v", name, partitions)
}
