package delivery

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deployWrite struct {
	attributed []string
	write      func(rig *attributionRig, pool *store.Pool, deploy int64) error
}

func deployWritesOf(repo, merge string, merged time.Time) map[string]deployWrite {
	return map[string]deployWrite{
		"the deploy that a pass found": {write: func(rig *attributionRig, pool *store.Pool, deploy int64) error {
			_, err := attributePullRequest(rig.ctx, pool, unattributedPullRequest{repo: repo, number: 1, merge: merge, mergedAt: merged}, deploy)
			return err
		}},
		"the deploy of the other row": {attributed: []string{repo}, write: func(rig *attributionRig, pool *store.Pool, _ int64) error {
			return takeDeploysOfOtherRows(rig.ctx, pool)
		}},
	}
}

// TestAWriteOfADeployWaitsForAnOpenWriteOfThePullRequest: a write of a head can lock another head of the pull request last,
// so a write of its deploy that had begun to lock them would deadlock with it.
func TestAWriteOfADeployWaitsForAnOpenWriteOfThePullRequest(t *testing.T) {
	t.Parallel()
	const one, other = "acme/widgets", "Acme/Widgets"
	merge, merged := commitNumbered(101), time.Now().Add(-48*time.Hour)
	for name, tc := range deployWritesOf(one, merge, merged) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAttributionRig(t)
			for _, repo := range []string{one, other} {
				rig.merged(t, repo, 1, merge, merged)
			}
			deploy := rig.deployed(t, one, "renderer", commitNumbered(1), merged.Add(time.Hour))
			for _, repo := range tc.attributed {
				rig.leftWithDeploy(t, repo, &deploy)
			}
			open, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = open.Rollback(rig.ctx) }()
			if err := lockHeadLinkReadOf(rig.ctx, open, one, 1); err != nil {
				t.Fatal(err)
			}
			writer, pid := oneConnectionPool(t, rig.pool)
			written := make(chan error, 1)
			go func() { written <- tc.write(rig, writer, deploy) }()
			if err, early := storetest.WaitForQueuedBehind(t, open, pid, written); early {
				t.Fatalf("the write of the deploy ended (%v) beside an open write of the pull request", err)
			}
			if err := open.Commit(rig.ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the write of the deploy to end", written); err != nil {
				t.Fatal(err)
			}
			if shown, want := rig.shownDeploys(t), map[string]int64{one: deploy, other: deploy}; !maps.Equal(shown, want) {
				t.Errorf("the pull request shows the deploys %v, want %v", shown, want)
			}
		})
	}
}

// TestASettlementAndAWriteOfADeployBothFinish: the settlement of a pull request's item changes both of its stored
// rows. A write of its deploy that begins meanwhile waits for it and holds neither row.
func TestASettlementAndAWriteOfADeployBothFinish(t *testing.T) {
	t.Parallel()
	const one, other = "acme/widgets", "Acme/Widgets"
	merge, merged := commitNumbered(101), time.Now().Add(-48*time.Hour)
	for name, tc := range deployWritesOf(one, merge, merged) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAttributionRig(t)
			seedDeployedIssues(t, rig.ctx, rig.pool)
			for _, repo := range []string{one, other} {
				rig.mergedOf(t, repo, 1, merge, merged, new(deployedIssue))
			}
			deploy := rig.deployedBy(t, commitNumbered(1), merged.Add(time.Hour), "900")
			for _, repo := range tc.attributed {
				rig.leftWithDeploy(t, repo, &deploy)
			}
			settle := func(pool *store.Pool) error {
				return (&store.Store{Pool: pool}).SettleItemClaimMarks(rig.ctx, "")
			}
			if err := settle(rig.pool); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(rig.ctx, `insert into pull_request_item_claim_marks (repo, number, own_issue_keys) values ($1, 1, array[$2::text])`,
				one, deployedOtherIssue); err != nil {
				t.Fatal(err)
			}

			reader, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Rollback(rig.ctx) }()
			if _, err := reader.Exec(rig.ctx, `select from delivery_pull_requests where repo = $1 and number = 1 for no key update`, one); err != nil {
				t.Fatalf("hold one of the rows that the settlement changes: %v", err)
			}
			settler, settlerPID := oneConnectionPool(t, rig.pool)
			settled := make(chan error, 1)
			go func() { settled <- settle(settler) }()
			if err, early := storetest.WaitForQueuedBehind(t, reader, settlerPID, settled); early {
				t.Fatalf("the settlement ended (%v) and changed no stored row", err)
			}
			writer, writerPID := oneConnectionPool(t, rig.pool)
			written := make(chan error, 1)
			go func() { written <- tc.write(rig, writer, deploy) }()
			if err, early := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: rig.pool}, settlerPID, writerPID, written); early {
				t.Fatalf("the write ended (%v) beside the open settlement: the two did not meet", err)
			}
			if err := reader.Commit(rig.ctx); err != nil {
				t.Fatal(err)
			}
			requireNotDeadlocked(t, "the settlement", testwait.Receive(t, "the settlement to end", settled))
			requireNotDeadlocked(t, "the write", testwait.Receive(t, "the write to end", written))
			if shown, want := rig.shownDeploys(t), map[string]int64{one: deploy, other: deploy}; !maps.Equal(shown, want) {
				t.Errorf("the pull request shows the deploys %v, want %v", shown, want)
			}
		})
	}
}
