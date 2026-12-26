package graphcensus

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // every statement around the wait runs under the 200 ms role default storetest.SetRoleDefault sets (storetest.LockWaitRoleDefault), a wall-clock bound parallel tests' load could push one past.
func TestTheBackfillsAnalyzeRunsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	session := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.MaxConns = 1 })
	var pid uint32
	if err := session.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the session's backend: %v", err)
	}
	if before := storetest.StatementTimeoutIn(t, session.Pool, "on the session before the analyze"); before != storetest.LockWaitRoleDefault {
		t.Fatalf("the session starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, storetest.LockWaitRoleDefault)
	}

	behindAHold := func(what string, mayEndFirst bool, call func() error) error {
		t.Helper()
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that holds comments: %v", err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(ctx, `set local statement_timeout = 0`); err != nil {
			t.Fatalf("lift the holder's statement_timeout: %v", err)
		}
		if _, err := holder.Exec(ctx, `lock table comments in share update exclusive mode`); err != nil {
			t.Fatalf("hold comments: %v", err)
		}
		answered := make(chan error, 1)
		go func() { answered <- call() }()
		if early, first := storetest.WaitForQueuedBehind(t, holder, pid, answered); first {
			if mayEndFirst {
				return early
			}
			t.Fatalf("%s answered %v before it queued behind the hold on comments", what, early)
		}
		storetest.HoldPastTheDefault(t)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let comments go: %v", err)
		}
		return testwait.Receive(t, what+" to answer once comments was let go", answered)
	}

	control := behindAHold("the analyze with no bound of its own", true, func() error {
		_, err := session.Pool.Exec(ctx, walkedColumnsAnalysis)
		return err
	})
	var pgError *pgconn.PgError
	if !errors.As(control, &pgError) || pgError.Code != "57014" {
		t.Fatalf("control: the analyze with no bound of its own answered %v, want SQLSTATE 57014 from the role's default of %s: the role's default does not end an analyze with no bound of its own here, so this test reads nothing",
			control, storetest.LockWaitRoleDefault)
	}
	if err := behindAHold("analyzeWalkedColumns", false, func() error { return analyzeWalkedColumns(ctx, session) }); err != nil {
		t.Fatalf("analyzeWalkedColumns answered %v after waiting %s past the role's default of %s, want no error: it runs under walkedColumnsAnalysisTimeout (%s)",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault, walkedColumnsAnalysisTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, session.Pool, "on the session after the analyze"); after != storetest.LockWaitRoleDefault {
		t.Fatalf("statement_timeout = %s on the session after the analyze, want the role's default %s back: the bound is the analyze's transaction's alone", after, storetest.LockWaitRoleDefault)
	}
}
