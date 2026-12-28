//go:build bazel

package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheHarnessSessionsRunWithNoStatementBoundWhereTheRoleHasOne(t *testing.T) {
	pool, dsn := seedTestDB(t)
	ctx := t.Context()
	seedTestExec(t, pool, `do $$
begin
	execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s');
end
$$`)
	bound := func(who string, connect func(context.Context, string) (*pgx.Conn, error)) string {
		t.Helper()
		conn, err := connect(ctx, dsn)
		if err != nil {
			t.Fatalf("connect as %s: %v", who, err)
		}
		defer conn.Close(context.Background())
		var value string
		if err := conn.QueryRow(ctx, `show statement_timeout`).Scan(&value); err != nil {
			t.Fatalf("read %s's statement_timeout: %v", who, err)
		}
		return value
	}
	if got := bound("the harness", connectWithoutStatementTimeout); got != "0" {
		t.Errorf("the harness's session reads statement_timeout %q, want 0 over the role's 30s", got)
	}
	if got := bound("Dispatch", pgx.Connect); got != "30s" {
		t.Errorf("a Dispatch session reads statement_timeout %q, want the role's 30s", got)
	}
}
