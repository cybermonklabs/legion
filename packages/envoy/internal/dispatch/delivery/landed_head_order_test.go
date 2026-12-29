package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALandedSettlementAndAFirstHeadWithAHeldReadDoNotDeadlock(t *testing.T) {
	t.Parallel()
	r := newLockedRig(t, lockedState{})
	commit := r.stored.HeadSHA
	claimMarkExec(t, r.pool, `insert into commit_pull_reads (repo, sha, not_before) values ($1, $2, now())`, gadgetsRepo, commit)
	claimMarkExec(t, r.pool, `insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
		values ($1, 'landing', $2, now(), 'route', '{}')`, gadgetsRepo, commit)
	claimMarkExec(t, r.pool, `insert into branch_commits (repo, branch, sha, on_branch, on_default_branch)
		values ($1, 'main', $2, true, true)`, gadgetsRepo, commit)
	holder, err := r.pool.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(r.ctx, `select 1 from deploys where commit_sha = $1 for update`, commit); err != nil {
		t.Fatal(err)
	}
	landedDone := make(chan error, 1)
	go func() {
		_, err := (&store.Store{Pool: r.pool}).SettleLandedCommits(r.ctx)
		landedDone <- err
	}()
	landedPID := testwait.UntilBeforeAnswer(t, "the landing to wait at the deploy", "the landed settlement", landedDone, func() (uint32, bool) {
		var pid uint32
		err := r.pool.QueryRow(r.ctx, `select pid from pg_locks where not granted and $1::integer = any(pg_blocking_pids(pid)) limit 1`, holder.Conn().PgConn().PID()).Scan(&pid)
		return pid, err == nil
	})
	writer, writerPID := crossingPool(t, r.pool, nil, leavesTheCycle)
	head := unattributedHead(gadgetsRepo, lockedPullRequest)
	head.HeadSHA = commit
	headDone := make(chan error, 1)
	go func() { headDone <- UpsertPullRequestHead(r.ctx, writer, nil, head) }()
	headErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: r.pool}, landedPID, writerPID, headDone)
	if err := holder.Rollback(r.ctx); err != nil {
		t.Fatal(err)
	}
	landedErr := testwait.Receive(t, "the landing", landedDone)
	if !ended {
		headErr = testwait.Receive(t, "the first head", headDone)
	}
	if landedErr != nil || headErr != nil {
		t.Fatalf("landing: %v; first head: %v", landedErr, headErr)
	}
	var marks, holds int
	if err := r.pool.QueryRow(r.ctx, `select (select count(*) from landed_commits where commit_sha = $1),
		(select count(*) from commit_pull_reads where sha = $1)`, commit).Scan(&marks, &holds); err != nil {
		t.Fatal(err)
	}
	if marks != 0 || holds != 0 {
		t.Errorf("after both writers: %d landing marks, %d read holds; want none", marks, holds)
	}
}
