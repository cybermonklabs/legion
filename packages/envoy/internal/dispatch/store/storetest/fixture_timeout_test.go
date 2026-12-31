package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// A statement a product path sends on the store's pool past the role's default statement_timeout
// ends with SQLSTATE 57014, and the same statement in a fixture's write through
// WithoutStatementTimeout runs to its end; after the fixture's transaction the pool's next
// statement is cut at the default again. A test's database gives its fixtures their own bound so
// a large seed or an index build on a loaded runner is not cut, while every product statement
// keeps the role's default and fails as it would fail its caller.
//
//nolint:paralleltest // it gives its database's role a 200 ms default statement_timeout (SetRoleDefault with LockWaitRoleDefault), a wall-clock bound parallel tests' load could push the fixture's own short statements past.
func TestAFixtureWritePassesTheRolesDefaultAndAProductStatementDoesNot(t *testing.T) {
	database := Open(t)
	SetRoleDefault(t, database, LockWaitRoleDefault)
	slow := Reopened(t, database, func(*pgxpool.Config) {})
	ctx := context.Background()
	const pastTheDefault = `select pg_sleep(0.5)`

	_, err := slow.Pool.Exec(ctx, pastTheDefault)
	if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("a product statement past the role's %s default answered %v, want SQLSTATE %s", LockWaitRoleDefault, err, pgerrcode.QueryCanceled)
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
	if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("after the fixture's transaction a product statement past the default answered %v, want SQLSTATE %s: the lifted bound leaked onto a pooled connection", err, pgerrcode.QueryCanceled)
	}
}
