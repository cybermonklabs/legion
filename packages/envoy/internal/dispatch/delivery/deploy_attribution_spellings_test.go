package delivery

import (
	"testing"
	"time"
)

// TestARowThatOverlapsTheAttributionKeepsThePullRequestsDeploy: a pull request's row under GitHub's
// spelling of the repository is stored while a pass attributes the row under the setting's. A deploy
// that ended earlier is recorded before the next pass. That pass gives the second row the deploy that
// the pull request has.
func TestARowThatOverlapsTheAttributionKeepsThePullRequestsDeploy(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	merge := commitNumbered(101)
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
		Author: "octocat", CreatedAt: &created, MergedAt: &merged, MergeCommitSHA: new(merge),
	}, false, nil); err != nil {
		t.Fatalf("store the row under GitHub's spelling: %v", err)
	}
	passed := make(chan error, 1)
	go func() { passed <- rig.r.reconcileDeployAttribution(rig.ctx) }()
	ended, waits := false, false
	for deadline := time.Now().Add(20 * time.Second); !ended && !waits; {
		select {
		case err := <-passed:
			if ended = true; err != nil {
				t.Fatalf("the pass beside the open write: %v", err)
			}
		case <-time.After(20 * time.Millisecond):
			if err := rig.pool.QueryRow(rig.ctx, `select exists (select from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock')`).Scan(&waits); err != nil {
				t.Fatal(err)
			}
			if time.Now().After(deadline) {
				t.Fatal("the pass neither ended nor waits for the open write")
			}
		}
	}
	if err := overlapping.Commit(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if !ended {
		if err := <-passed; err != nil {
			t.Fatalf("the pass beside the open write: %v", err)
		}
	}
	t.Logf("the pass waited for the open write: %t", waits)
	if got := rig.deployOf(t, "acme/widgets", 1); got != first {
		t.Fatalf("after the first pass the pull request is deployed by %d, want %d", got, first)
	}

	earlier := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(3), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(3), merge, answerBehind)
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != first {
		t.Errorf("KEPT TABLE: after the second pass the pull request is deployed by %d (the late one is %d), want %d still", got, earlier, first)
	}
	for _, repo := range []string{"acme/widgets", "Acme/Widgets"} {
		var deploy int64
		if err := rig.pool.QueryRow(rig.ctx, `select coalesce(deploy_id, 0) from delivery_pull_requests where repo = $1 and number = 1`, repo).Scan(&deploy); err != nil {
			t.Fatal(err)
		}
		if deploy != first {
			t.Errorf("ROWS: after the second pass %s#1 is deployed by %d (the late one is %d), want %d", repo, deploy, earlier, first)
		}
	}
}
