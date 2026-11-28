package evals

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
)

// TestADaysPartOfAWalksDeployRunsIsTheDaysOwnRead: the deploy runs a walk's batch reads once from
// its first day on (delivery.ReadApplyRows), cut to each later day of the batch
// (delivery.ApplyRows.Since), are the rows that day's own read reads (delivery.ReadApplyRows from
// that day): the same runs in the same order and the same jobs, over every day of deliverytest's
// history.
func TestADaysPartOfAWalksDeployRunsIsTheDaysOwnRead(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx, pool := t.Context(), r.database.Pool
	fixture := deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 5})
	settings := deployRule(t, pool, fixture.DeployRepo)
	applies, err := delivery.ReadApplyRows(ctx, pool, settings, fixture.From)
	if err != nil {
		t.Fatalf("read the deploy runs from %s on: %v", fixture.From, err)
	}
	runs := 0
	for day := fixture.From; day.Before(fixture.To); day = day.AddDate(0, 0, 1) {
		own, err := delivery.ReadApplyRows(ctx, pool, settings, day)
		if err != nil {
			t.Fatalf("read the runs of %s: %v", day, err)
		}
		cut, err := applies.Since(day)
		if err != nil {
			t.Fatalf("cut the runs of %s: %v", day, err)
		}
		if !reflect.DeepEqual(own, cut) {
			t.Errorf("%s: the walk's cut holds %d runs, the day's own read %d, and they differ",
				day.Format("2006-01-02"), len(cut.Runs), len(own.Runs))
		}
		runs += len(own.Runs)
	}
	if runs == 0 {
		t.Fatalf("no day of the history reads a deploy run, so the comparison compares nothing")
	}
	t.Logf("%.0f days, %d day-reads of deploy runs, each equal to its cut of the one read from %s", fixture.To.Sub(fixture.From).Hours()/24, runs, fixture.From.Format("2006-01-02"))
}

// TestAReadOfSeveralDaysAnswersEachDaysOwnReads: over every day of deliverytest's history read at
// once, and every other day read at once, each day's part of the reads of several days
// (delivery.ListPullRequestsOnDays, ReadDaysDeploys and ReadCIDays) is what that day's own reads
// answer (ListPullRequestsInWindow, ReadDeploys and ReadCIRows), and each day's delivery rows as a
// page reads them (readDeliveryDays, the deploy runs of the days' windows alone, bounded as the
// routes bound a window's) are the rows the day builds of every deploy run created from its start
// on (delivery.ReadApplyRows, which the walk reads once a batch).
func TestAReadOfSeveralDaysAnswersEachDaysOwnReads(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx, pool := t.Context(), r.database.Pool
	fixture := deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 8})
	settings := deployRule(t, pool, fixture.DeployRepo)
	projects, err := delivery.ListProjectSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	held, err := readDeployRepos(ctx, pool)
	if err != nil {
		t.Fatalf("read the repositories that hold a delivery run: %v", err)
	}
	// The repositories kept are those a deploy source reads, each under its source's rule
	// (refresh.keptRepos).
	var repos []keptRepo
	for _, repo := range held {
		for _, rule := range delivery.DeployRules(projects) {
			if delivery.RuleKey(rule.DeployRepo) == delivery.RuleKey(repo.name) {
				repo.rule = rule
				repo.rule.DeployRepo = repo.name
				repos = append(repos, repo)
			}
		}
	}
	cards := measures.DeployCardJobNames(measures.DeployCards(settings))
	var every, others []time.Time
	for day := fixture.From; day.Before(fixture.To); day = day.AddDate(0, 0, 1) {
		if len(every)%2 == 0 {
			others = append(others, day)
		}
		every = append(every, day)
	}
	prsRead, deploysRead, earlierRead, checksRead, pushesRead, shipped := 0, 0, 0, 0, 0, 0
	for _, days := range [][]time.Time{every, others} {
		prs, refused, err := delivery.ListPullRequestsOnDays(ctx, pool, days)
		if err != nil {
			t.Fatalf("read the pull requests of %d days: %v", len(days), err)
		}
		deploys, err := delivery.ReadDaysDeploys(ctx, pool, settings, days, true)
		if err != nil {
			t.Fatalf("read the deploys of %d days: %v", len(days), err)
		}
		for i, day := range days {
			if refused[i] != nil || deploys.Refused[i] != nil {
				t.Fatalf("%s: the read of %d days refused the day (%v, %v), whose windows hold far fewer pull requests than the bound", day.Format(time.DateOnly), len(days), refused[i], deploys.Refused[i])
			}
		}
		ci, err := delivery.ReadCIDays(ctx, pool, settings.DeployRepo, days, cards, true)
		if err != nil {
			t.Fatalf("read the CI runs of %d days: %v", len(days), err)
		}
		reads, err := r.registry.readDeliveryDays(ctx, repos, days, nil, nil, true)
		if err != nil {
			t.Fatalf("read the delivery rows of %d days: %v", len(days), err)
		}
		for i, day := range days {
			what, end := day.Format(time.DateOnly), day.AddDate(0, 0, 1)
			ownPRs, err := delivery.ListPullRequestsInWindow(ctx, pool, day, end)
			if err != nil {
				t.Fatalf("%s: read the pull requests: %v", what, err)
			}
			if !reflect.DeepEqual(prs[i], ownPRs) {
				t.Errorf("%s: the read of %d days holds %d pull requests of the day, the day's own read %d, and they differ", what, len(days), len(prs[i]), len(ownPRs))
			}
			ownDeploys, err := delivery.ReadDeploys(ctx, pool, settings, day, end)
			if err != nil {
				t.Fatalf("%s: read the deploys: %v", what, err)
			}
			if !reflect.DeepEqual(deploys.Deploys[i], ownDeploys) {
				t.Errorf("%s: the read of %d days holds %d deploy runs of the day and %d earlier pull requests, the day's own read %d and %d, and they differ",
					what, len(days), len(deploys.Deploys[i].Started.Runs), len(deploys.Deploys[i].Earlier.PullRequests), len(ownDeploys.Started.Runs),
					len(ownDeploys.Earlier.PullRequests))
			}
			ownCI, err := delivery.ReadCIRows(ctx, pool, settings.DeployRepo, day, end, cards)
			if err != nil {
				t.Fatalf("%s: read the CI runs: %v", what, err)
			}
			if ci[i].Refused != nil || !reflect.DeepEqual(ci[i].CIRows, ownCI) {
				t.Errorf("%s: the read of %d days holds %d PR-checks and %d push runs of the day (refused: %v), the day's own read %d and %d, and they differ",
					what, len(days), len(ci[i].Checks.Runs), len(ci[i].Deploys.Runs), ci[i].Refused, len(ownCI.Checks.Runs), len(ownCI.Deploys.Runs))
			}
			walked := map[string]*delivery.ApplyRows{}
			for _, repo := range repos {
				one := repo.rule
				applies, err := delivery.ReadApplyRows(ctx, pool, one, day)
				if err != nil {
					t.Fatalf("%s: read the deploy runs of %s from the day on: %v", what, repo.name, err)
				}
				walked[repo.name] = &applies
			}
			own, err := r.registry.readDeliveryDays(ctx, repos, []time.Time{day}, walked, nil, true)
			if err != nil {
				t.Fatalf("%s: read the delivery rows with every deploy run from the day on: %v", what, err)
			}
			if !reflect.DeepEqual(reads[i], own[0]) {
				t.Errorf("%s: the delivery rows the read of %d days builds of the day differ from those it builds of every deploy run created from the day on",
					what, len(days))
			}
			prsRead, deploysRead, earlierRead, checksRead, pushesRead = prsRead+len(ownPRs), deploysRead+len(ownDeploys.Started.Runs),
				earlierRead+len(ownDeploys.Earlier.PullRequests), checksRead+len(ownCI.Checks.Runs), pushesRead+len(ownCI.Deploys.Runs)
			for _, prs := range ownDeploys.ShippedBy(delivery.MergedRows{PullRequests: ownPRs, ApplyRuns: walked[settings.DeployRepo].Runs,
				ApplyJobs: walked[settings.DeployRepo].Jobs}, settings) {
				shipped += len(prs)
			}
		}
	}
	if prsRead == 0 || deploysRead == 0 || earlierRead == 0 || checksRead == 0 || pushesRead == 0 || shipped == 0 {
		t.Fatalf("the days read %d pull requests, %d deploy runs, %d earlier pull requests, %d PR-checks runs, %d push runs and %d shipped pull requests, and each must be some for the comparison to compare them",
			prsRead, deploysRead, earlierRead, checksRead, pushesRead, shipped)
	}
	t.Logf("%d days read at once and %d every other: %d pull requests, %d deploy runs shipping %d, %d earlier pull requests, %d PR-checks runs and %d push runs, each day's as its own reads read it",
		len(every), len(others), prsRead, deploysRead, shipped, earlierRead, checksRead, pushesRead)
}
