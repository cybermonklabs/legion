package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// HoldTransactionIDInThePostgresDatabase opens a transaction in the test server's postgres
// database and takes a transaction id, as another service's job on the same instance, or another
// package's create or drop database, holds one. It holds no event id of any Dispatch log, so
// neither the event horizon nor a mark waits on it, while it holds every snapshot's xmin back. It
// rolls back when the test ends. ctx bounds the connect, the begin and the id's statement, and
// the connect is bounded by the test binary's deadline too (testdb.WithConnectDeadline).
func HoldTransactionIDInThePostgresDatabase(ctx context.Context, t testing.TB) {
	t.Helper()
	ready(t)
	conn, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, "postgres")))
	if err != nil {
		t.Fatalf("connect to the test server's postgres database: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	elsewhere, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the postgres database's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = elsewhere.Rollback(context.Background()) })
	if _, err := elsewhere.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take the postgres database's transaction id: %v", err)
	}
}
