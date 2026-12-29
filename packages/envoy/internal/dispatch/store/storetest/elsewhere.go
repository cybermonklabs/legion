package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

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
