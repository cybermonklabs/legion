package delivery

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARowThatOverlapsTheAttributionShowsThePullRequestsDeploy: a pull request's row under GitHub's
// spelling of the repository is stored while a pass attributes the row under the setting's. A deploy
// that ended earlier is recorded before the next pass. After that pass each row of the pull request
// shows the deploy that the first one gave it, whatever GitHub answers, and a row that showed none
// before is in the change log. No pass looks for another deploy of either row, also where the second
// one is stored after the pass has given the deploys of other rows. A pass that listed the second row
// before the first one had its deploy stores nothing of what it found.
func TestARowThatOverlapsTheAttributionShowsThePullRequestsDeploy(t *testing.T) {
	t.Parallel()
	merge := commitNumbered(101)
	for name, tc := range map[string]struct {
		secondMerge *string
		late        string
		listed      bool
	}{
		"a late deploy holds the merge":                {secondMerge: &merge, late: answerBehind},
		"GitHub does not compare a late deploy":        {secondMerge: &merge, late: answerNotFound},
		"the second row has no merge commit":           {late: answerBehind},
		"a pass listed the second row before all that": {secondMerge: &merge, late: answerBehind, listed: true},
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
			if tc.listed {
				if stored, err := attributePullRequest(rig.ctx, rig.pool, unattributedPullRequest{
					repo: "Acme/Widgets", number: 1, merge: merge, mergedAt: merged,
				}, late); err != nil || stored {
					t.Errorf("the pass that listed the second row stored the late deploy: %t (%v), want that it stores nothing", stored, err)
				}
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

// TestADeployThatTheReleaseBeforeIsStoringStays: a server of the release before writes without the
// lease. Its transaction holds the deploy of a pull request's only row, and a pass has found another deploy
// that holds the merge. Meanwhile the second row is stored, which waits for that transaction's mark on the
// item. The pass stores nothing, and after the next one both rows show the first deploy.
func TestADeployThatTheReleaseBeforeIsStoringStays(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merge, merged := commitNumbered(101), time.Now().Add(-48*time.Hour)
	rig.merged(t, "acme/widgets", 1, merge, merged)
	first := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(2*time.Hour))
	late := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(3), merged.Add(time.Hour))

	earlier, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = earlier.Rollback(rig.ctx) }()
	if _, err := earlier.Exec(rig.ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		values ('acme/widgets', 1, $1, $2) on conflict (repo, number) do nothing`, merge, first); err != nil {
		t.Fatal(err)
	}
	second, secondPID := oneConnectionPool(t, rig.pool)
	stored := make(chan error, 1)
	go func() {
		_, err := second.Exec(rig.ctx, `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, merge_commit_sha)
			values ('Acme/Widgets', 1, 'feat: a change', 'https://github.com/Acme/Widgets/pull/1', 'octocat', $1, $2)`, merged, merge)
		stored <- err
	}()
	if err, answered := storetest.WaitForQueuedBehind(t, earlier, secondPID, stored); answered {
		t.Fatalf("the second row was stored (%v) while the earlier release's write of the item was open", err)
	}
	pool, pid := oneConnectionPool(t, rig.pool)
	attributed := make(chan error, 1)
	go func() {
		_, err := attributePullRequest(rig.ctx, pool, unattributedPullRequest{repo: "Acme/Widgets", number: 1, merge: merge, mergedAt: merged}, late)
		attributed <- err
	}()
	if err, answered := storetest.WaitForQueuedBehind(t, earlier, pid, attributed); answered {
		t.Fatalf("the pass's write ended (%v) while the earlier release's was open: the two did not overlap", err)
	}
	if err := earlier.Commit(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second row to be stored", stored); err != nil {
		t.Fatalf("store the second row as the release before: %v", err)
	}
	if err := testwait.Receive(t, "the pass's write beside the earlier release's to end", attributed); err != nil {
		t.Fatal(err)
	}
	rig.pass(t)
	if got := rig.deployOf(t, "acme/widgets", 1); got != first {
		t.Errorf("KEPT TABLE: the pull request is deployed by %d (the pass's is %d), want %d still", got, late, first)
	}
	for _, repo := range []string{"Acme/Widgets", "acme/widgets"} {
		if got := rig.shownDeploys(t)[repo]; got != first {
			t.Errorf("READER: %s#1 shows the deploy %d (0 is none, the pass's is %d), want %d", repo, got, late, first)
		}
	}
}

// TestARowTakesTheDeployOfAnotherRowOnlyForTheLastMerge: a server of the release before can leave a row
// of a pull request without the deploy that the other row has. The next pass gives it that deploy where it
// has the same merge. Where it merged again and that commit is not known yet, the pass gives it none, and
// its issue gets no event.
func TestARowTakesTheDeployOfAnotherRowOnlyForTheLastMerge(t *testing.T) {
	t.Parallel()
	merge, merged := commitNumbered(101), time.Now().Add(-48*time.Hour)
	for name, tc := range map[string]struct {
		merge  string
		merged time.Time
		takes  bool
		runs   []string
	}{
		"the row has the same merge":                       {merge: merge, merged: merged, takes: true, runs: []string{"900"}},
		"the commit of the row's later merge is not known": {merged: merged.Add(2 * time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAttributionRig(t)
			seedDeployedIssues(t, rig.ctx, rig.pool)
			rig.merged(t, "acme/widgets", 1, merge, merged)
			deploy := rig.deployedBy(t, commitNumbered(1), merged.Add(time.Hour), "900")
			rig.compares.answer(commitNumbered(1), merge, answerBehind)
			rig.pass(t)
			rig.mergedOf(t, "Acme/Widgets", 1, tc.merge, tc.merged, new(deployedIssue))
			rig.leftWithDeploy(t, "Acme/Widgets", nil)

			rig.pass(t)
			want := map[string]int64{"acme/widgets": deploy, "Acme/Widgets": 0}
			if tc.takes {
				want["Acme/Widgets"] = deploy
			}
			if shown := rig.shownDeploys(t); !maps.Equal(shown, want) {
				t.Errorf("after the pass the pull request shows the deploys %v, want %v", shown, want)
			}
			if got := rig.eventRuns(t); !slices.Equal(got, tc.runs) {
				t.Errorf("%s has the deployed events of the runs %v, want %v", deployedIssue, got, tc.runs)
			}
		})
	}
}

// TestAPassWaitsForAPullRequestHoldingNothingOfAnother: two pull requests have a deploy in one of their two
// rows alone. A pass gives the first one's other row the deploy, and then waits for the second one, whose
// second merge is being stored. The store's last write is to the change log. It ends, since the pass holds
// nothing of the first pull request any more, and the pass ends after it.
func TestAPassWaitsForAPullRequestHoldingNothingOfAnother(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	for _, repo := range []string{"acme/widgets", "Acme/Widgets"} {
		for number := range 2 {
			rig.merged(t, repo, number+1, commitNumbered(101+number), merged)
			rig.compares.answer(commitNumbered(1), commitNumbered(101+number), answerBehind)
		}
	}
	deploy := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.pass(t)
	rig.leftWithDeploy(t, "Acme/Widgets", nil)

	second, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(rig.ctx) }()
	if err := lockPullRequestRows(rig.ctx, second, PullRequestKey{Repo: "acme/widgets", Number: 2}); err != nil {
		t.Fatal(err)
	}
	pool, pid := oneConnectionPool(t, rig.pool)
	taken := make(chan error, 1)
	go func() { taken <- takeDeploysOfOtherRows(rig.ctx, pool) }()
	if err, early := storetest.WaitForQueuedBehind(t, second, pid, taken); early {
		t.Fatalf("the pass gave the deploys of other rows (%v) while a store held the second pull request: the two did not overlap", err)
	}
	if err := upsertPullRequestRow(rig.ctx, second, rowOfMerge("acme/widgets", 2, commitNumbered(202), merged.Add(2*time.Hour), nil), false, nil); err != nil {
		t.Fatalf("store the second merge while the pass waits for its rows: %v", err)
	}
	if err := second.Commit(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass to give the deploys of other rows", taken); err != nil {
		t.Fatalf("the pass that waited for the store: %v", err)
	}

	for number, want := range map[int]int64{1: deploy, 2: 0} {
		var deploys []int64
		if err := rig.pool.QueryRow(rig.ctx, `select array_agg(coalesce(deploy_id, 0) order by repo collate "C") from delivery_pull_requests where number = $1`, number).Scan(&deploys); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(deploys, []int64{want, want}) {
			t.Errorf("the rows of acme/widgets#%d have the deploys %v, want %d in both", number, deploys, want)
		}
	}
}

// TestEachRowWhoseDeployChangesIsInTheChangeLog: a pull request has a row for each spelling of its
// repository. A pass finds the deploy for both. Then one row is left without it, and a pass gives it back.
// Then the second merge, stored in the other row, clears both. Each time the row is in the change log, so
// the open pages learn of it.
func TestEachRowWhoseDeployChangesIsInTheChangeLog(t *testing.T) {
	t.Parallel()
	const one, other = "acme/widgets", "Acme/Widgets"
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	for _, repo := range []string{one, other} {
		rig.merged(t, repo, 1, commitNumbered(101), merged)
	}
	deploy := rig.deployed(t, one, "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
	for _, step := range []struct {
		when string
		do   func()
		rows []string
		want int64
	}{
		{when: "a pass finds the deploy", do: func() { rig.pass(t) }, rows: []string{one, other}, want: deploy},
		{when: "a pass gives a row the other one's deploy", do: func() {
			rig.leftWithDeploy(t, other, nil)
			rig.pass(t)
		}, rows: []string{other}, want: deploy},
		{when: "the second merge clears the deploy", do: func() {
			rig.merged(t, one, 1, commitNumbered(102), merged.Add(2*time.Hour))
		}, rows: []string{other}},
	} {
		before := map[string]int{}
		for _, repo := range step.rows {
			before[repo] = rig.changesOf(t, repo)
		}
		step.do()
		if shown := rig.shownDeploys(t); shown[one] != step.want || shown[other] != step.want {
			t.Fatalf("%s: the pull request shows the deploys %v, want %d in both rows", step.when, shown, step.want)
		}
		for _, repo := range step.rows {
			if rig.changesOf(t, repo) == before[repo] {
				t.Errorf("%s: the change of %s#1 is not in the change log", step.when, repo)
			}
		}
	}
}

// TestARowTakesNoDeployThatASecondMergeClears: a pass is about to give a pull request's one row the deploy
// of the other. In that time the second merge is stored in the other row, which clears its deploy. The row
// takes nothing, and the next pass gives both rows the deploy that holds the second merge.
func TestARowTakesNoDeployThatASecondMergeClears(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merged := time.Now().Add(-48 * time.Hour)
	for _, repo := range []string{"acme/widgets", "Acme/Widgets"} {
		rig.merged(t, repo, 1, commitNumbered(101), merged)
	}
	rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
	rig.pass(t)
	rig.leftWithDeploy(t, "Acme/Widgets", nil)

	second, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(rig.ctx) }()
	if err := upsertPullRequestRow(rig.ctx, second, rowOfMerge("acme/widgets", 1, commitNumbered(102), merged.Add(2*time.Hour), nil), false, nil); err != nil {
		t.Fatalf("store the second merge: %v", err)
	}
	pool, pid := oneConnectionPool(t, rig.pool)
	taken := make(chan error, 1)
	go func() { taken <- takeDeploysOfOtherRows(rig.ctx, pool) }()
	if err, early := storetest.WaitForQueuedBehind(t, second, pid, taken); early {
		t.Fatalf("the pass gave the deploys of other rows (%v) while the write of the second merge was open: the two did not overlap", err)
	}
	if err := second.Commit(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass to give the deploys of other rows", taken); err != nil {
		t.Fatal(err)
	}
	if shown, want := rig.shownDeploys(t), map[string]int64{"acme/widgets": 0, "Acme/Widgets": 0}; !maps.Equal(shown, want) {
		t.Errorf("once the second merge is stored the pull request shows the deploys %v, want %v", shown, want)
	}

	ofSecond := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(2), merged.Add(3*time.Hour))
	rig.compares.answer(commitNumbered(2), commitNumbered(102), answerBehind)
	rig.pass(t)
	if shown, want := rig.shownDeploys(t), map[string]int64{"acme/widgets": ofSecond, "Acme/Widgets": ofSecond}; !maps.Equal(shown, want) {
		t.Errorf("after the next pass the pull request shows the deploys %v, want %v", shown, want)
	}
}

// TestAnIssueGetsTheEventOfADeployOnceUnderTwoSpellings: a pull request has a row for each spelling of its
// repository, and one deploy. However its rows come to that deploy and to the issue, the issue gets the
// event once, and no pass lists the pull request for that event again. Where each row has an issue of its
// own, each issue gets the event, and where a row has another deploy, its issue gets that one's event too.
func TestAnIssueGetsTheEventOfADeployOnceUnderTwoSpellings(t *testing.T) {
	t.Parallel()
	const one, other = "acme/widgets", "Acme/Widgets"
	type steps struct {
		*attributionRig
		stored func(repo string, issue *string)
		ship   func()
	}
	issue, otherIssue := new(deployedIssue), new(deployedOtherIssue)
	for name, tc := range map[string]struct {
		run        func(t *testing.T, s steps)
		runs, also []string
	}{
		"both rows are there": {run: func(_ *testing.T, s steps) {
			s.stored(one, issue)
			s.stored(other, issue)
			s.ship()
		}},
		"the other row comes after the event": {run: func(t *testing.T, s steps) {
			s.stored(one, issue)
			s.ship()
			s.eventRuns(t)
			s.stored(other, issue)
		}},
		"the other row gets the issue after the event": {run: func(t *testing.T, s steps) {
			s.stored(one, issue)
			s.stored(other, nil)
			s.ship()
			s.eventRuns(t)
			s.stored(other, issue)
		}},
		"the other row comes between the list and the write": {run: func(t *testing.T, s steps) {
			s.stored(one, issue)
			s.ship()
			listed, err := listUnrecordedShipped(s.ctx, s.pool, one)
			if err != nil || len(listed) != 1 {
				t.Fatalf("the rows without the event of their deploy are %v (%v), want %s#1 alone", listed, err, one)
			}
			s.eventRuns(t)
			s.stored(other, issue)
			if wrote, err := recordDeployedEvent(s.ctx, s.pool, events.NewBroker(), listed[0]); err != nil || wrote {
				t.Errorf("the write of the row that was listed first recorded the event again: %t (%v)", wrote, err)
			}
		}},
		"a row that was listed is stored again before its write": {run: func(t *testing.T, s steps) {
			s.stored(one, issue)
			s.stored(other, issue)
			s.ship()
			listed, err := listUnrecordedShipped(s.ctx, s.pool, one)
			if err != nil || len(listed) != 2 || listed[0].Repo != other {
				t.Fatalf("the rows without the event of their deploy are %v (%v), want %s#1 and %s#1", listed, err, other, one)
			}
			s.eventRuns(t)
			if _, err := s.pool.Exec(s.ctx, `delete from delivery_pull_requests where repo = $1 and number = 1`, other); err != nil {
				t.Fatalf("delete the row of %s: %v", other, err)
			}
			s.stored(other, issue)
			s.pass(t)
			if wrote, err := recordDeployedEvent(s.ctx, s.pool, events.NewBroker(), listed[0]); err != nil || wrote {
				t.Errorf("the write of the row that was stored again recorded the event again: %t (%v)", wrote, err)
			}
		}},
		"one row moves to another issue after the event": {run: func(t *testing.T, s steps) {
			s.stored(one, issue)
			s.stored(other, issue)
			s.ship()
			s.eventRuns(t)
			s.stored(other, otherIssue)
		}},
		"the other row has a deploy without its event": {runs: []string{"900", "901"}, run: func(t *testing.T, s steps) {
			s.stored(one, issue)
			s.ship()
			s.eventRuns(t)
			s.stored(other, issue)
			s.leftWithDeploy(t, other, new(s.deployedBy(t, commitNumbered(2), time.Now().Add(-40*time.Hour), "901")))
		}},
		"each row has an issue of its own": {also: []string{"900"}, run: func(_ *testing.T, s steps) {
			s.stored(one, issue)
			s.stored(other, otherIssue)
			s.ship()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAttributionRig(t)
			seedDeployedIssues(t, rig.ctx, rig.pool)
			merged := time.Now().Add(-48 * time.Hour)
			tc.run(t, steps{
				attributionRig: rig,
				stored:         func(repo string, issue *string) { rig.mergedOf(t, repo, 1, commitNumbered(101), merged, issue) },
				ship: func() {
					rig.deployedBy(t, commitNumbered(1), merged.Add(time.Hour), "900")
					rig.compares.answer(commitNumbered(1), commitNumbered(101), answerBehind)
					rig.pass(t)
				},
			})
			want := tc.runs
			if want == nil {
				want = []string{"900"}
			}
			if got := rig.eventRuns(t); !slices.Equal(got, want) {
				t.Errorf("%s has the deployed events of the runs %v, want each of %v once", deployedIssue, got, want)
			}
			if got := rig.runsOf(t, deployedOtherIssue); !slices.Equal(got, tc.also) {
				t.Errorf("%s has the deployed events of the runs %v, want %v", deployedOtherIssue, got, tc.also)
			}
			if listed, err := listUnrecordedShipped(rig.ctx, rig.pool, one); err != nil || len(listed) != 0 {
				t.Errorf("the next pass lists %v (%v) for the event that the issue has, want none", listed, err)
			}
		})
	}
}

// TestAPassThatLostItsLeaseAttributesNoDeploy: one of a pull request's two rows has a deploy. Once another
// server holds the reconcile's lease, both writes of the pass that held it before are refused, and the
// other row takes no deploy.
func TestAPassThatLostItsLeaseAttributesNoDeploy(t *testing.T) {
	t.Parallel()
	rig := newAttributionRig(t)
	merge, merged := commitNumbered(101), time.Now().Add(-48*time.Hour)
	rig.merged(t, "acme/widgets", 1, merge, merged)
	rig.merged(t, "Acme/Widgets", 1, merge, merged)
	deploy := rig.deployed(t, "acme/widgets", "renderer", commitNumbered(1), merged.Add(time.Hour))
	rig.leftWithDeploy(t, "Acme/Widgets", &deploy)
	for name, write := range map[string]func(context.Context) error{
		"the deploys of other rows": func(ctx context.Context) error { return takeDeploysOfOtherRows(ctx, rig.pool) },
		"the deploy it found": func(ctx context.Context) error {
			_, err := attributePullRequest(ctx, rig.pool, unattributedPullRequest{repo: "acme/widgets", number: 1, merge: merge, mergedAt: merged}, deploy)
			return err
		},
	} {
		fence, err := duty.AdvanceGeneration(rig.ctx, rig.pool, deliveryReconcileLease)
		if err != nil {
			t.Fatal(err)
		}
		former, end := duty.WithFence(rig.ctx, fence)
		defer end()
		if _, err := duty.AdvanceGeneration(rig.ctx, rig.pool, deliveryReconcileLease); err != nil {
			t.Fatal(err)
		}
		if err := write(former); !errors.Is(err, duty.ErrFenced) {
			t.Errorf("%s: a pass that lost its lease wrote with %v, want %v", name, err, duty.ErrFenced)
		}
	}
	if shown := rig.shownDeploys(t); shown["acme/widgets"] != 0 {
		t.Errorf("acme/widgets#1 shows the deploy %d of a pass that lost its lease, want none", shown["acme/widgets"])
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

func (rig *attributionRig) leftWithDeploy(t *testing.T, repo string, deploy *int64) {
	t.Helper()
	tx, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(rig.ctx) }()
	if _, err := tx.Exec(rig.ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(rig.ctx, `update delivery_pull_requests set deploy_id = $2, deploy_merge_sha = null, deploy_attributed_at = null
		where repo = $1`, repo, deploy); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(rig.ctx); err != nil {
		t.Fatal(err)
	}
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
