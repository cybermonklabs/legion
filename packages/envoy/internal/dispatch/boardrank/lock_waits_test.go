package boardrank

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A project's board rank lock waits past the role's default statement_timeout and gives its
// transaction back the bound in force before, as every registry take that waits does
// (advisorystore's lockwait.go): another move or create of the project holds it through its whole
// transaction (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheBoardRankLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	project := func(ctx context.Context, tx pgx.Tx) error { return Lock(ctx, tx, "WAIT") }
	last := func(ctx context.Context, tx pgx.Tx) error { return LockLast(ctx, tx, "WAIT") }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a project's board rank (Lock)", Hold: project, Wait: project},
		{Name: "a project's board rank (LockLast)", Hold: project, Wait: last},
	})
}

// A move that met a contended board rank key waits for that key alone in a transaction WaitKey
// opens on the pool, past the role's default statement_timeout, while another move or create of
// the project holds the key through its whole transaction: WaitKey answers nil once the holder lets
// it go.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.SetRoleDefault gives its database, a wall-clock bound parallel tests' load could push past.
func TestAContendedBoardRankKeyWaitedForAloneWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	holder, err := slow.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the board rank key: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := Lock(ctx, holder, "WAIT"); err != nil {
		t.Fatalf("hold the board rank key: %v", err)
	}
	contended := &Contended{Project: "WAIT", Key: distinctKeys(t, database, "WAIT")[0]}
	waited := make(chan error, 1)
	go func() { waited <- WaitKey(ctx, slow.Pool, contended) }()
	testwait.UntilBeforeAnswer(t, "WaitKey's backend queued behind the held key", "WaitKey", waited, func() (int, bool) {
		waiters, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiters, waiters > 0
	})
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the board rank key go: %v", err)
	}
	if err := testwait.Receive(t, "WaitKey to answer once the key was let go", waited); err != nil {
		t.Fatalf("WaitKey answered %v after waiting %s past the role's default of %s, want nil: its wait lifts the session's default statement_timeout",
			err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
}
