package delivery_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAPullRequestMergedBeforeItsRepositorysFirstDeployIsNotLeadTimed: a pull request merged
// before its repository's first deploy, attributed to that deploy (the first whose commit holds its
// merge), reads deployed, its stored deploy that deploy, but Dispatch has no record of the deploy
// that shipped it first, so its lead time to production is not known (LeadTimed false). One merged
// at that deploy's deployed_at and attributed to it, and one merged after it and attributed to a
// later deploy, are lead-timed. The pull requests are read as the timeline reads them
// (ListPullRequestsInWindow, ComputeDeployedStatus).
func TestAPullRequestMergedBeforeItsRepositorysFirstDeployIsNotLeadTimed(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	const repo = "acme/widgets"
	day := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	first, later := day.Add(10*time.Hour), day.Add(12*time.Hour)
	record := func(commit int, deployedAt time.Time) int64 {
		t.Helper()
		deploy, created, err := delivery.RecordDeploy(ctx, pool, events.NewBroker(), displaymodel.Deploy{
			Repo: repo, Program: "widgets", Commit: fmt.Sprintf("%040x", commit), DeployedAt: deployedAt,
			Source: "route", RecordedBy: model.Actor{Kind: "system", ID: "test"},
		})
		if err != nil || !created {
			t.Fatalf("record the deploy at %s: %v, created %t", deployedAt.Format(time.RFC3339), err, created)
		}
		return deploy.ID
	}
	firstDeploy, laterDeploy := record(1, first), record(2, later)

	// Each pull request was opened an hour before its merge, its first commit half an hour before
	// that, and is stored with the deploy the attribution step stores for it.
	type shipped struct {
		number int
		merged time.Time
		deploy int64
		// timed is whether its lead time to production is known: its merge is at or after the
		// repository's first deploy.
		timed bool
	}
	prs := []shipped{
		{number: 1, merged: first.Add(-time.Hour), deploy: firstDeploy},
		{number: 2, merged: first, deploy: firstDeploy, timed: true},
		{number: 3, merged: first.Add(time.Hour), deploy: laterDeploy, timed: true},
	}
	for _, pr := range prs {
		opened, firstCommit := pr.merged.Add(-time.Hour), pr.merged.Add(-90*time.Minute)
		merge := fmt.Sprintf("%040x", 100+pr.number)
		if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
			Repo: repo, Number: pr.number, Title: "feat: a change", URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, pr.number),
			Author: "octocat", CreatedAt: &opened, MergedAt: &pr.merged, FirstCommitAt: &firstCommit, MergeCommitSHA: &merge,
		}); err != nil {
			t.Fatalf("store %s#%d: %v", repo, pr.number, err)
		}
		if _, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id) values (lower($1), $2, $3, $4)`,
			repo, pr.number, merge, pr.deploy); err != nil {
			t.Fatalf("attribute %s#%d to deploy %d: %v", repo, pr.number, pr.deploy, err)
		}
	}

	read, err := delivery.ListPullRequestsInWindow(ctx, pool, day, day.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("read the window's pull requests: %v", err)
	}
	deployedRepos, err := delivery.ReadDeployedRepositories(ctx, pool)
	if err != nil {
		t.Fatalf("read the deployed repositories: %v", err)
	}
	if len(read) != len(prs) {
		t.Fatalf("the window holds %d pull requests, want %d", len(read), len(prs))
	}
	for i, pr := range read {
		want := prs[i]
		if pr.Number != want.number {
			t.Fatalf("the window's pull request %d is #%d, want #%d, in merge order", i, pr.Number, want.number)
		}
		if pr.Deploy == nil || pr.Deploy.DeployID != want.deploy || pr.Deploy.LeadTimed != want.timed {
			t.Fatalf("#%d's stored deploy is %+v, want deploy %d, lead-timed %t", pr.Number, pr.Deploy, want.deploy, want.timed)
		}
		if status := delivery.ComputeDeployedStatus(pr, repo, deployedRepos); status != delivery.DeployedStatusDeployed {
			t.Errorf("#%d is %q, want deployed", pr.Number, status)
		}
	}
}
