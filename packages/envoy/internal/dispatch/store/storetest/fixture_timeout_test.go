package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//nolint:paralleltest // it gives its database's role a 200 ms default statement_timeout (SetRoleDefault with LockWaitRoleDefault), a wall-clock bound parallel tests' load could push the fixture's own short statements past.
func TestAFixtureWritePassesTheRolesDefaultAndAProductStatementDoesNot(t *testing.T) {
	database := Open(t)
	SetRoleDefault(t, database, LockWaitRoleDefault)
	slow := Reopened(t, database, func(*pgxpool.Config) {})
	ctx := context.Background()
	const pastTheDefault = `select pg_sleep(0.5)`

	_, err := slow.Pool.Exec(ctx, pastTheDefault)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("a product statement past the role's %s default answered %v, want SQLSTATE 57014", LockWaitRoleDefault, err)
	}

	start := time.Now()
	if err := WithoutStatementTimeout(ctx, slow.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, pastTheDefault)
		return err
	}); err != nil {
		t.Fatalf("a fixture write past the role's %s default answered %v, want it to run: WithoutStatementTimeout lifts the bound for its transaction", LockWaitRoleDefault, err)
	}
	if elapsed := time.Since(start); elapsed < 500*time.Millisecond {
		t.Fatalf("the fixture write returned after %s, before its half-second sleep ended", elapsed)
	}

	_, err = slow.Pool.Exec(ctx, pastTheDefault)
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("after the fixture's transaction a product statement past the default answered %v, want SQLSTATE 57014: the lifted bound leaked onto a pooled connection", err)
	}
}
