package delivery

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func settleItemMarks(ctx context.Context, pool *store.Pool) error {
	return (&store.Store{Pool: pool}).SettleItemClaimMarks(ctx, "")
}

func unattributedHead(repo string, number int) PullRequestHead {
	head := crossingHead(repo, number, "", formerH0, formerHeadsAt(0))
	head.IssueKey, head.AttributionSource, head.Title = nil, string(sourceNone), "the work"
	return head
}

func requireItemMarksSettled(t *testing.T, rig *itemProtectionRig) {
	t.Helper()
	if marks := claimMarkCount(t, rig.pool); marks != 0 {
		t.Errorf("the settle left %d marks, want none", marks)
	}
}

func TestAnItemSettleAndTheCIOfItsCommitDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		repo   = "octo-org/octo-repo"
		number = 148
		runID  = 7201
	)
	for _, tc := range []struct {
		name    string
		removed bool
	}{
		{name: "a stored head"},
		{name: "a removed head", removed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, unattributedHead(repo, number)); err != nil {
				t.Fatalf("seed the head: %v", err)
			}
			started := ciEnvelope(contracts.GithubCheckRun, "settle-started", crossingRunBody(runID, formerH0, "in_progress", ""))
			if err := commitCI(rig.ctx, rig.pool, started, 1, 1, false); err != nil {
				t.Fatalf("seed the check run: %v", err)
			}
			if tc.removed {
				if _, err := rig.pool.Exec(rig.ctx, `delete from pull_request_heads where repo = $1 and number = $2`, repo, number); err != nil {
					t.Fatalf("remove the head: %v", err)
				}
			}
			if err := settleItemMarks(rig.ctx, rig.pool); err != nil {
				t.Fatalf("settle the seeded item: %v", err)
			}
			rig.link(t, hiddenIssue, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number))

			completed := ciEnvelope(contracts.GithubCheckRun, "settle-completed", crossingRunBody(runID, formerH0, "completed", "success"))
			runCrossing(t, rig.pool,
				crossingWriter{name: "the CI batch", run: func(ctx context.Context, pool *store.Pool) error {
					return commitCI(ctx, pool, completed, 1, 2, false)
				}}, statementWith("insert into ci_check_runs ("),
				crossingWriter{name: "the item settle", run: settleItemMarks})

			requireItemMarksSettled(t, rig)
			var conclusion string
			var issues []string
			var claims int
			if err := rig.pool.QueryRow(rig.ctx, `select conclusion, (select item_claim_issue_keys from pull_request_items where repo = $2 and number = $3),
					(select count(*) from applied_deliveries where delivery_id = 'settle-completed')
				from ci_check_runs where check_run_id = $1`, int64(runID), repo, number).Scan(&conclusion, &issues, &claims); err != nil {
				t.Fatalf("read what the crossing committed: %v", err)
			}
			if conclusion != "success" || claims != 1 {
				t.Errorf("the check run concluded %q under %d claims, want success under one", conclusion, claims)
			}
			if !slices.Contains(issues, hiddenIssue) {
				t.Errorf("the pull request is claimed by %v, want the linked %s among them", issues, hiddenIssue)
			}
		})
	}
}

func requireNotDeadlocked(t *testing.T, what string, err error) {
	t.Helper()
	switch {
	case store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected):
		t.Errorf("%s deadlocked (SQLSTATE %s): %v", what, pgerrcode.DeadlockDetected, err)
	case err != nil:
		t.Errorf("%s: %v", what, err)
	}
}
