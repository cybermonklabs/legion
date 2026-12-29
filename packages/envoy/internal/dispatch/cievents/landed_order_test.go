package cievents

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALandedSettlementAndABatchOfSuitesAndRunDoNotDeadlock(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := testwait.Context(t)
	commit := headSHA(71)
	one, two := newTestSuite(9101, commit, 0, stamp(1)), newTestSuite(9102, commit, 0, stamp(1))
	run := newTestAttempt(9201, 1, 9101, commit, stamp(1))
	applyEach(t, w.pool, one.delivery(t, 1), two.delivery(t, 2), run.delivery(t, 3))
	w.exec(`insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) values ($1, 'review', $2, now(), 'route', '{}')`, testRepo, commit)
	w.exec(`insert into branch_commits (repo, branch, sha, on_branch, on_default_branch) values ($1, 'main', $2, true, true)`, testRepo, commit)
	begin := func() (pgx.Tx, uint32) {
		t.Helper()
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx, tx.Conn().PgConn().PID()
	}
	holder, _ := begin()
	if _, err := holder.Exec(ctx, `select 1 from deploys where commit_sha = $1 for update`, commit); err != nil {
		t.Fatal(err)
	}
	landedDone := make(chan error, 1)
	go func() {
		_, err := (&store.Store{Pool: w.pool}).SettleLandedCommits(ctx)
		landedDone <- err
	}()
	landedPID := testwait.UntilBeforeAnswer(t, "the landed worker to wait at the deploy", "the landed settlement", landedDone, func() (uint32, bool) {
		var pid uint32
		err := w.pool.QueryRow(ctx, `select pid from pg_locks where not granted and $1::integer = any(pg_blocking_pids(pid)) limit 1`, holder.Conn().PgConn().PID()).Scan(&pid)
		return pid, err == nil
	})
	batch, batchPID := begin()
	raw := []Raw{rawOf(t, one.delivery(t, 11)), rawOf(t, two.delivery(t, 12)), rawOf(t, run.delivery(t, 13))}
	batchDone := make(chan error, 1)
	go func() {
		_, err := ApplyBatch(ctx, batch, Default(), raw)
		if err == nil {
			err = batch.Commit(ctx)
		}
		_ = batch.Rollback(context.Background())
		batchDone <- err
	}()
	batchErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: w.pool}, landedPID, batchPID, batchDone)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	landedErr := testwait.Receive(t, "the landed settlement", landedDone)
	if !ended {
		batchErr = testwait.Receive(t, "the CI batch", batchDone)
	}
	if landedErr != nil || batchErr != nil {
		t.Fatalf("landed settlement: %v; CI batch: %v", landedErr, batchErr)
	}
}
