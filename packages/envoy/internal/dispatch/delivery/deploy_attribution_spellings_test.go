package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARowThatOverlapsTheAttributionShowsThePullRequestsDeploy: a pull request's row under GitHub's
// spelling of the repository is stored while a pass attributes the row under the setting's. A deploy
// that ended earlier is recorded before the next pass. After that pass each row of the pull request
// shows the deploy that the first one gave it, whatever GitHub answers and whichever row is left, and
// a row that showed none before is in the change log. No pass looks for another deploy of either row,
// also where the second one is stored after the pass has given out the stored deploys.
func TestARowThatOverlapsTheAttributionShowsThePullRequestsDeploy(t *testing.T) {
	t.Parallel()
	merge := commitNumbered(101)
	for name, tc := range map[string]struct {
		secondMerge *string
		late        string
		firstGoes   bool
	}{
		"a late deploy holds the merge":                      {secondMerge: &merge, late: answerBehind},
		"GitHub does not compare a late deploy":              {secondMerge: &merge, late: answerNotFound},
		"the second row has no merge commit":                 {late: answerBehind},
		"the attributed row is deleted before the next pass": {secondMerge: &merge, late: answerBehind, firstGoes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAttributionRig(t)
			merged := time.Now().Add(-48 * time.Hour)
			rig.merged(t, "acme/widgets", 1, merge, merged)
			first := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(2*time.Hour))
			rig.compares.answer(commitNumbered(1), merge, answerBehind)

			overlapping, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = overlapping.Rollback(rig.ctx) }()
			created := merged.Add(-time.Hour)
			if err := upsertPullRequestRow(rig.ctx, overlapping, DeliveryPullRequest{
				Repo: "Acme/Widgets", Number: 1, Title: "feat: a change", URL: "https://github.com/Acme/Widgets/pull/1",
				Author: "octocat", CreatedAt: &created, MergedAt: &merged, MergeCommitSHA: tc.secondMerge,
			}, false, nil); err != nil {
				t.Fatalf("store the row under GitHub's spelling: %v", err)
			}
			passPool, passPID := oneConnectionPool(t, rig.pool)
			rig.r.pool = passPool
			passed := make(chan error, 1)
			go func() { passed <- rig.r.reconcileDeployAttribution(rig.ctx) }()
			if err, early := storetest.WaitForQueuedBehind(t, overlapping, passPID, passed); early {
				t.Fatalf("the pass ended (%v) while the second row's write was open: the two did not overlap", err)
			}
			if err := overlapping.Commit(rig.ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the pass beside the open write to end", passed); err != nil {
				t.Fatalf("the pass beside the open write: %v", err)
			}
			if got := rig.deployOf(t, "acme/widgets", 1); got != first {
				t.Fatalf("after the first pass the pull request is deployed by %d, want %d", got, first)
			}
			keptMerge, keptAt := rig.attributionOf(t)

			if tc.firstGoes {
				if _, err := rig.pool.Exec(rig.ctx, `delete from delivery_pull_requests where repo = 'acme/widgets' and number = 1`); err != nil {
					t.Fatal(err)
				}
			}
			before, logged := rig.shownDeploys(t), rig.changesOf(t, "Acme/Widgets")
			late := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(3), merged.Add(time.Hour))
			rig.compares.answer(commitNumbered(3), merge, tc.late)
			listed, err := listUnattributedPullRequests(rig.ctx, rig.pool, attributionPassPullRequests)
			if err != nil {
				t.Fatal(err)
			}
			for _, pr := range listed {
				t.Errorf("LIST: the pass's list holds %s#%d, which has the deploy %d", pr.repo, pr.number, first)
			}
			rig.pass(t)

			if got := rig.deployOf(t, "acme/widgets", 1); got != first {
				t.Errorf("KEPT TABLE: after the second pass the pull request is deployed by %d (the late one is %d), want %d still", got, late, first)
			}
			if merge, at := rig.attributionOf(t); merge != keptMerge || !at.Equal(keptAt) {
				t.Errorf("KEPT TABLE: the attribution is of merge %s at %v, want %s at %v still", merge, at, keptMerge, keptAt)
			}
			after := rig.shownDeploys(t)
			want := []string{"Acme/Widgets", "acme/widgets"}
			if tc.firstGoes {
				want = want[:1]
			}
			if len(after) != len(want) {
				t.Errorf("the reader lists %v, want the rows %v", after, want)
			}
			for _, repo := range want {
				if after[repo] != first {
					t.Errorf("READER: %s#1 shows the deploy %d (0 is none, the late one is %d), want %d", repo, after[repo], late, first)
				}
			}
			if before["Acme/Widgets"] == 0 && rig.changesOf(t, "Acme/Widgets") == logged {
				t.Errorf("CHANGE LOG: Acme/Widgets#1 showed no deploy before the second pass, and that pass logged no change of it")
			}
		})
	}
}

func (rig *attributionRig) attributionOf(t *testing.T) (merge string, at time.Time) {
	t.Helper()
	if err := rig.pool.QueryRow(rig.ctx, `select merge_sha, attributed_at from pull_request_deploys where repo = 'acme/widgets' and number = 1`).Scan(&merge, &at); err != nil {
		t.Fatalf("read the attribution of acme/widgets#1: %v", err)
	}
	return merge, at
}

func (rig *attributionRig) shownDeploys(t *testing.T) map[string]int64 {
	t.Helper()
	prs, err := ListPullRequestsInWindow(rig.ctx, rig.pool, time.Unix(0, 0), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	shown := map[string]int64{}
	for _, pr := range prs {
		shown[pr.Repo] = 0
		if pr.Deploy != nil {
			shown[pr.Repo] = pr.Deploy.DeployID
		}
	}
	return shown
}

func (rig *attributionRig) changesOf(t *testing.T, repo string) int {
	t.Helper()
	var logged int
	if err := rig.pool.QueryRow(rig.ctx, `select (select count(*) from delivery_changes where kind = 'pull_request' and repo = $1 and ref = '1')
		+ (select count(*) from delivery_changes_pending where kind = 'pull_request' and repo = $1 and ref = '1')`, repo).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	return logged
}
