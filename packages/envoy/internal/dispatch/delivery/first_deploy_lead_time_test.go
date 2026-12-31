package delivery_test

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/measures"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAPullRequestMergedBeforeItsRepositorysFirstDeployCountsNoLeadTime(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	const repo = "acme/widgets"
	day := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	first, later := day.Add(10*time.Hour), day.Add(12*time.Hour)
	record := func(commit int, deployedAt time.Time) int64 {
		t.Helper()
		deploy, created, err := delivery.RecordDeploy(ctx, pool, events.NewBroker(), model.Deploy{
			Repo: repo, Program: "widgets", Commit: fmt.Sprintf("%040x", commit), DeployedAt: deployedAt,
			Source: "route", RecordedBy: model.Actor{Kind: "system", ID: "test"},
		})
		if err != nil || !created {
			t.Fatalf("record the deploy at %s: %v, created %t", deployedAt.Format(time.RFC3339), err, created)
		}
		return deploy.ID
	}
	firstDeploy, laterDeploy := record(1, first), record(2, later)

	type shipped struct {
		number       int
		merged       time.Time
		deploy       int64
		timed        bool
		toProduction [3]float64
	}
	prs := []shipped{
		{number: 1, merged: first.Add(-time.Hour), deploy: firstDeploy},
		{number: 2, merged: first, deploy: firstDeploy, timed: true, toProduction: [3]float64{0, 90, 60}},
		{number: 3, merged: first.Add(time.Hour), deploy: laterDeploy, timed: true, toProduction: [3]float64{60, 150, 120}},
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
	builders := []struct {
		name  string
		build func(time.Time, []measures.PR) []measures.DayPart
	}{
		{"merge to production", measures.MergeToProductionDay},
		{"first commit to production", measures.FirstCommitToProductionDay},
		{"open to production", measures.OpenToProductionDay},
	}
	measured := make([]measures.PR, len(read))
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
		measured[i] = measuredPR(pr)
		for b, builder := range builders {
			cell := measures.FoldLeadTime(builder.build(day, measured[i:i+1]))
			switch {
			case !want.timed && cell.N != 0:
				t.Errorf("#%d, merged before the first deploy, counts %d samples in %s, want none", pr.Number, cell.N, builder.name)
			case want.timed && (cell.N != 1 || *cell.MedianMinutes != want.toProduction[b]):
				t.Errorf("#%d's %s is %s, want one sample of %v minutes", pr.Number, builder.name, leadTimeOf(cell), want.toProduction[b])
			}
		}
	}
	if opened := measures.FoldLeadTime(measures.OpenToMergeDay(day, measured)); opened.N != len(prs) || *opened.MaxMinutes != 60 {
		t.Errorf("open to merge is %s, want all %d pull requests, at most 60 minutes: it depends on no deploy", leadTimeOf(opened), len(prs))
	}
	if merged := measures.FoldLeadTime(measures.MergeToProductionDay(day, measured)); merged.N != 2 || *merged.MaxMinutes != 60 {
		t.Errorf("the day's merge to production is %s, want #2's and #3's two samples, at most 60 minutes", leadTimeOf(merged))
	}
}

func leadTimeOf(cell measures.LeadTimeCell) string {
	if cell.N == 0 {
		return "no sample"
	}
	return fmt.Sprintf("%d samples, median %v and at most %v minutes", cell.N, *cell.MedianMinutes, *cell.MaxMinutes)
}

func measuredPR(pr delivery.DeliveryPullRequest) measures.PR {
	measured := measures.PR{
		ID: pr.Repo + "#" + strconv.Itoa(pr.Number), CreatedAt: *pr.CreatedAt, MergedAt: *pr.MergedAt,
		FirstCommitAt: pr.FirstCommitAt, Rework: pr.Rework,
	}
	if pr.Deploy != nil {
		deployedAt := pr.Deploy.DeployedAt
		measured.DeployRunID, measured.DeployedAt, measured.LeadTimed = pr.Deploy.RunID, &deployedAt, pr.Deploy.LeadTimed
	}
	return measured
}
