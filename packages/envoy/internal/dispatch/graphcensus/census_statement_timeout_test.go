package graphcensus

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The store census answers past the role's default statement_timeout: it lifts that default for
// its own transaction (StoreCensus), so a read that waits or runs past it still answers. The
// role's sessions start at storetest.LockWaitRoleDefault, and a transaction of the test's own holds
// graph_tuples, which the census reads its read sequence from before any kind, in access exclusive
// mode until storetest.LockWaitPastTheDefault after the census's backend queued behind it. The
// census must then return a report and no error.
//
//nolint:paralleltest // the census starts under the 200 ms role default storetest.SetRoleDefault sets (storetest.LockWaitRoleDefault), a wall-clock bound parallel tests' load could reach before the census lifts it.
func TestTheStoreCensusRunsWithNoStatementTimeout(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds graph_tuples: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		t.Fatalf("lift the holder's statement_timeout: %v", err)
	}
	if _, err := holder.Exec(ctx, `lock table graph_tuples in access exclusive mode`); err != nil {
		t.Fatalf("hold graph_tuples: %v", err)
	}
	type answer struct {
		report *StoreReport
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		report, err := StoreCensus(ctx, database.Pool.Config().ConnString(), false, nil)
		answered <- answer{report, err}
	}()
	pid := testwait.Until(t, "the census's backend to connect, or the census to answer", func() (uint32, bool) {
		select {
		case early := <-answered:
			t.Fatalf("the census answered %v before its backend was seen", early.err)
		default:
		}
		var pid uint32
		err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				select pid from pg_stat_activity where datname = current_database() and application_name = $1
			`, applicationName).Scan(&pid)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the census's backend: %v", err)
		}
		return pid, true
	})
	if early, answeredFirst := storetest.WaitForQueuedBehind(t, holder, pid, answered); answeredFirst {
		t.Fatalf("the census answered %v before it queued behind the hold on graph_tuples", early.err)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let graph_tuples go: %v", err)
	}
	got := testwait.Receive(t, "the census to answer once the lock was let go", answered)
	if got.err != nil {
		t.Fatalf("the census answered %v after waiting %s past the role's default of %s, want a report and no error: it lifts that default for its transaction",
			got.err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	if got.report == nil {
		t.Fatal("the census answered no report and no error")
	}
}
