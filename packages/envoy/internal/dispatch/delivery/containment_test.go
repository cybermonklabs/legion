package delivery

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/ordertest"
)

func TestProductionApplies(t *testing.T) {
	t.Parallel()
	const jobName = "widgets-release / widgets-release"
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	runs := []deliverydata.DeliveryRun{
		{Repo: "acme/widgets", RunID: 1, HeadCommitAt: base},
		{Repo: "acme/widgets", RunID: 2, HeadCommitAt: base.Add(time.Hour)},
		{Repo: "acme/widgets", RunID: 3, HeadCommitAt: base.Add(2 * time.Hour)},
	}
	jobsByRun := map[int64][]deliverydata.DeliveryRunJob{
		1: {{Name: "other-job", Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base)}},
		2: {{Name: jobName, Conclusion: new(deliverydata.DeliveryJobConclusionFailure), CompletedAt: new(base.Add(time.Hour))}},
		3: {{Name: jobName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base.Add(2 * time.Hour))}},
	}

	judged := deliverydata.ProductionApplies(runs, jobsByRun, deliverydata.Production{JobNames: []string{jobName}})
	if len(judged.Applies) != 1 {
		t.Fatalf("expected 1 apply, got %d", len(judged.Applies))
	}
	if judged.Applies[0].RunID != 3 {
		t.Errorf("expected apply for run 3, got run %d", judged.Applies[0].RunID)
	}
}

func TestProductionAppliesSetsApartOnlyARunWithNoProductionJob(t *testing.T) {
	t.Parallel()
	const jobName = "production-apply / production-apply"
	data, err := os.ReadFile("testdata/dev-only-run-jobs.json")
	if err != nil {
		t.Fatalf("read the recorded job list: %v", err)
	}
	fetched, _, err := DecodeJobsPage(data)
	if err != nil {
		t.Fatalf("decode the recorded job list: %v", err)
	}
	devOnly := RunJobs("acme/widgets", 1, fetched, deliverydata.Production{})

	base := time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC)
	success := deliverydata.DeliveryRunConclusionSuccess
	runs := make([]deliverydata.DeliveryRun, 5)
	for i := range runs {
		runs[i] = deliverydata.DeliveryRun{Repo: "acme/widgets", RunID: int64(i + 1), HeadCommitAt: base.Add(time.Duration(i) * time.Hour), Conclusion: &success}
	}
	setApart := func(runs []deliverydata.DeliveryRun, jobsByRun map[int64][]deliverydata.DeliveryRunJob, jobName string) ([]deliverydata.Apply, []int64) {
		judged := deliverydata.ProductionApplies(runs, jobsByRun, deliverydata.Production{JobNames: []string{jobName}})
		ids := []int64{}
		for _, run := range judged.Unmatched {
			ids = append(ids, run.Run.RunID)
		}
		return judged.Applies, ids
	}
	jobsByRun := map[int64][]deliverydata.DeliveryRunJob{
		1: devOnly,
		2: {{Name: "prod-apply / prod-apply", Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base)}},
		3: {{Name: "production-apply", Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base)}},
		4: {{Name: jobName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base.Add(4 * time.Hour))}},
		5: {{Name: "production", Conclusion: new(deliverydata.DeliveryJobConclusionSkipped)}},
	}
	applies, ids := setApart(runs, jobsByRun, jobName)
	if len(applies) != 1 || applies[0].RunID != 4 {
		t.Fatalf("applies = %+v, want run 4's alone", applies)
	}
	if !slices.Equal(ids, []int64{2, 3, 5}) {
		t.Fatalf("runs set apart = %v, want [2 3 5]: never the dev-only run 1 nor the deploy 4", ids)
	}
	if unmatched := deliverydata.ProductionApplies(runs, jobsByRun, deliverydata.Production{JobNames: []string{jobName}}).Unmatched; !slices.Equal(unmatched[0].JobNames, []string{"prod-apply / prod-apply"}) {
		t.Errorf("run 2's job names = %v, want every job it holds", unmatched[0].JobNames)
	}

	for _, listing := range [][]deliverydata.DeliveryRun{{runs[0]}, {runs[0], runs[3]}} {
		if _, ids := setApart(listing, jobsByRun, "staging-apply / production-apply"); !slices.Equal(ids, []int64{1, 4}[:len(listing)]) {
			t.Fatalf("a typo'd name over runs %d..: runs set apart = %v, want every run of the listing", listing[0].RunID, ids)
		}
	}

	everySkipped := map[int64][]deliverydata.DeliveryRunJob{1: devOnly, 2: RunJobs("acme/widgets", 2, fetched, deliverydata.Production{})}
	if _, ids := setApart(runs[:2], everySkipped, jobName); !slices.Equal(ids, []int64{1, 2}) {
		t.Fatalf("a listing with no production job: runs set apart = %v, want [1 2]", ids)
	}

	const nestedName = "dispatch-apply / staging-e2e / staging-e2e"
	nested := map[int64][]deliverydata.DeliveryRunJob{
		1: {
			{Name: "dispatch-apply / dispatch-apply", Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base)},
			{Name: "dispatch-apply / staging-e2e", Conclusion: new(deliverydata.DeliveryJobConclusionSkipped)},
		},
		2: {{Name: nestedName, Conclusion: new(deliverydata.DeliveryJobConclusionFailure), CompletedAt: new(base)}},
	}
	if applies, ids := setApart(runs[:2], nested, nestedName); len(applies) != 0 || len(ids) != 0 {
		t.Fatalf("a nested call skipped: applies = %+v, set apart = %v, want neither", applies, ids)
	}
}

func TestProductionAppliesMatchesEveryListedName(t *testing.T) {
	t.Parallel()
	const oldName, newName = "production-apply / production-apply", "production / production-apply"
	production := deliverydata.Production{JobNames: []string{newName, oldName}}
	base := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	success := deliverydata.DeliveryRunConclusionSuccess
	runs := make([]deliverydata.DeliveryRun, 4)
	for i := range runs {
		runs[i] = deliverydata.DeliveryRun{Repo: "acme/widgets", RunID: int64(i + 1), HeadCommitAt: base.Add(time.Duration(i) * time.Hour), Conclusion: &success}
	}
	jobsByRun := map[int64][]deliverydata.DeliveryRunJob{
		1: {{Name: oldName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base.Add(time.Hour))}},
		2: {{Name: newName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base.Add(2 * time.Hour))}},
		3: {{Name: "prod / apply", Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base)}},
		4: {{Name: "production", Conclusion: new(deliverydata.DeliveryJobConclusionSkipped)}},
	}
	judged := deliverydata.ProductionApplies(runs, jobsByRun, production)
	var applied []int64
	for _, apply := range judged.Applies {
		applied = append(applied, apply.RunID)
	}
	if !slices.Equal(applied, []int64{1, 2}) {
		t.Fatalf("applies = %v, want runs 1 (old name) and 2 (new name)", applied)
	}
	if len(judged.Unmatched) != 1 || judged.Unmatched[0].Run.RunID != 3 || !slices.Equal(judged.Unmatched[0].JobNames, []string{"prod / apply"}) {
		t.Fatalf("unmatched = %+v, want run 3 alone, naming its job", judged.Unmatched)
	}
	alone := deliverydata.ProductionApplies([]deliverydata.DeliveryRun{runs[0], runs[3]}, jobsByRun, production)
	if len(alone.Unmatched) != 1 || alone.Unmatched[0].Run.RunID != 4 {
		t.Fatalf("unmatched without a run of the new name = %+v, want run 4", alone.Unmatched)
	}
}

func TestProductionAppliesDoesNotSetApartASkippedCallerOfEverySuccessfulListedName(t *testing.T) {
	t.Parallel()
	const selectedName, otherName = "production / deploy", "production-apply / deploy"
	base := time.Date(2026, 10, 15, 3, 0, 0, 0, time.UTC)
	success := deliverydata.DeliveryRunConclusionSuccess
	runs := []deliverydata.DeliveryRun{
		{Repo: "acme/widgets", RunID: 1, HeadCommitAt: base, Conclusion: &success},
		{Repo: "acme/widgets", RunID: 2, HeadCommitAt: base.Add(time.Hour), Conclusion: &success},
	}
	jobsByRun := map[int64][]deliverydata.DeliveryRunJob{
		1: {
			{Name: selectedName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base)},
			{Name: otherName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base.Add(time.Hour))},
		},
		2: {{Name: "production-apply", Conclusion: new(deliverydata.DeliveryJobConclusionSkipped)}},
	}

	judged := deliverydata.ProductionApplies(runs, jobsByRun, deliverydata.Production{JobNames: []string{selectedName, otherName}})
	if len(judged.Applies) != 1 || !judged.Applies[0].CompletedAt.Equal(base) {
		t.Fatalf("applies = %+v, want selectedName's earlier apply", judged.Applies)
	}
	if len(judged.Unmatched) != 0 {
		t.Fatalf("unmatched = %+v, want none: otherName was proven real by run 1", judged.Unmatched)
	}
}

func TestProductionAppliesCountsOnlyAJobThatApplied(t *testing.T) {
	t.Parallel()
	const name, step = "production / production-apply", "Run ./.github/actions/apply"
	production := deliverydata.Production{JobNames: []string{name}, ApplyStep: new(step)}
	base := time.Date(2026, 10, 15, 2, 0, 0, 0, time.UTC)
	success := deliverydata.DeliveryRunConclusionSuccess
	job := func(applyStep *string, stepConclusion *deliverydata.DeliveryJobConclusion) []deliverydata.DeliveryRunJob {
		return []deliverydata.DeliveryRunJob{{Name: name, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(base), ApplyStep: applyStep, ApplyStepConclusion: stepConclusion}}
	}
	runs := make([]deliverydata.DeliveryRun, 5)
	for i := range runs {
		runs[i] = deliverydata.DeliveryRun{Repo: "acme/widgets", RunID: int64(i + 1), HeadCommitAt: base, Conclusion: &success}
	}
	jobsByRun := map[int64][]deliverydata.DeliveryRunJob{
		1: job(new(step), new(deliverydata.DeliveryJobConclusionSuccess)),
		2: job(new(step), new(deliverydata.DeliveryJobConclusionSkipped)),
		3: job(new(step), nil),
		4: job(nil, nil),
		5: job(new("Run something else"), new(deliverydata.DeliveryJobConclusionSkipped)),
	}
	judged := deliverydata.ProductionApplies(runs, jobsByRun, production)
	var applied []int64
	for _, apply := range judged.Applies {
		applied = append(applied, apply.RunID)
	}
	if !slices.Equal(applied, []int64{1, 4, 5}) {
		t.Fatalf("applies = %v, want 1 (applied), 4 (stored before steps) and 5 (read for another step)", applied)
	}
	if len(judged.StepMissing) != 1 || judged.StepMissing[0].RunID != 3 {
		t.Fatalf("step-missing = %+v, want run 3 alone", judged.StepMissing)
	}
	if len(judged.Unmatched) != 0 {
		t.Fatalf("unmatched = %+v, want none: every run holds the production job", judged.Unmatched)
	}
	if got := production.Conclusion(jobsByRun[2][0]); got == nil || *got != deliverydata.DeliveryJobConclusionSkipped {
		t.Fatalf("the stood-down job's conclusion = %v, want skipped", got)
	}
}

func TestARunsProductionJobIsTheSameInEveryListingOrder(t *testing.T) {
	t.Parallel()
	const first, second = "production / deploy", "production-apply / deploy"
	production := deliverydata.Production{JobNames: []string{second, first}}
	base := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name string
		jobs []deliverydata.DeliveryRunJob
		want string
	}{
		{
			name: "two listed jobs succeeded together",
			jobs: []deliverydata.DeliveryRunJob{
				{Name: second, StartedAt: new(base), CompletedAt: new(base.Add(time.Hour)), Conclusion: new(deliverydata.DeliveryJobConclusionSuccess)},
				{Name: first, StartedAt: new(base.Add(time.Minute)), CompletedAt: new(base.Add(time.Hour)), Conclusion: new(deliverydata.DeliveryJobConclusionSuccess)},
				{Name: "build", StartedAt: new(base), CompletedAt: new(base.Add(time.Minute)), Conclusion: new(deliverydata.DeliveryJobConclusionSuccess)},
			},
			want: first,
		},
		{
			name: "no listed job succeeded, both started together",
			jobs: []deliverydata.DeliveryRunJob{
				{Name: second, StartedAt: new(base), CompletedAt: new(base.Add(time.Hour)), Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
				{Name: first, StartedAt: new(base), CompletedAt: new(base.Add(2 * time.Hour)), Conclusion: new(deliverydata.DeliveryJobConclusionFailure)},
				{Name: "build", StartedAt: new(base), CompletedAt: new(base.Add(time.Minute)), Conclusion: new(deliverydata.DeliveryJobConclusionSuccess)},
			},
			want: first,
		},
		{
			name: "no listed job succeeded, one never started",
			jobs: []deliverydata.DeliveryRunJob{
				{Name: first, Conclusion: new(deliverydata.DeliveryJobConclusionSkipped)},
				{Name: second, StartedAt: new(base), CompletedAt: new(base.Add(time.Hour)), Conclusion: new(deliverydata.DeliveryJobConclusionCancelled)},
			},
			want: second,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ordertest.EveryOrder(test.jobs, func(listed []deliverydata.DeliveryRunJob) {
				if got := production.Job(listed); got == nil || got.Name != test.want {
					t.Fatalf("Production.Job of jobs listed %q = %+v, want %s", jobNames(listed), got, test.want)
				}
			})
		})
	}
}

func TestAppliesCompletingTogetherAreOrderedTheSameInEveryOrder(t *testing.T) {
	t.Parallel()
	const jobName = "production / production-apply"
	merged := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
	completed := merged.Add(30 * time.Minute)
	success := deliverydata.DeliveryRunConclusionSuccess
	runs := []deliverydata.DeliveryRun{
		{RunID: 9, CreatedAt: new(merged.Add(time.Minute)), StartedAt: merged.Add(time.Minute), Conclusion: &success},
		{RunID: 7, CreatedAt: new(merged.Add(2 * time.Minute)), StartedAt: merged.Add(2 * time.Minute), Conclusion: &success},
		{RunID: 8, CreatedAt: new(merged.Add(3 * time.Minute)), StartedAt: merged.Add(3 * time.Minute), Conclusion: &success},
	}
	jobsByRun := map[int64][]deliverydata.DeliveryRunJob{
		9: {{Name: jobName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(completed)}},
		7: {{Name: jobName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(completed)}},
		8: {{Name: jobName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(completed.Add(time.Second))}},
	}
	production := deliverydata.Production{JobNames: []string{jobName}}
	runIDs := func(applies []deliverydata.Apply) []int64 {
		ids := make([]int64, len(applies))
		for i, apply := range applies {
			ids[i] = apply.RunID
		}
		return ids
	}
	t.Run("ProductionApplies", func(t *testing.T) {
		ordertest.EveryOrder(runs, func(listed []deliverydata.DeliveryRun) {
			order := make([]int64, len(listed))
			for i, run := range listed {
				order[i] = run.RunID
			}
			if got := runIDs(deliverydata.ProductionApplies(listed, jobsByRun, production).Applies); !slices.Equal(got, []int64{7, 9, 8}) {
				t.Fatalf("ProductionApplies of runs listed %v = %v, want [7 9 8]: by completion, then run id", order, got)
			}
		})
	})
}

func TestProductionAppliesReadsTheRunsCreation(t *testing.T) {
	t.Parallel()
	const jobName = "widgets-release / widgets-release"
	merged := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	success := deliverydata.DeliveryRunConclusionSuccess
	runs := []deliverydata.DeliveryRun{
		{RunID: 1, HeadCommitAt: merged.Add(-10 * time.Minute), CreatedAt: new(merged.Add(2 * time.Minute)), StartedAt: merged.Add(2 * time.Minute), Conclusion: &success},
		{RunID: 2, HeadCommitAt: merged.Add(20 * time.Minute), StartedAt: merged.Add(25 * time.Minute), Conclusion: &success},
		{RunID: 3, HeadCommitAt: merged.Add(-40 * time.Minute), CreatedAt: new(merged.Add(-30 * time.Minute)), StartedAt: merged.Add(15 * time.Minute), Conclusion: &success},
	}
	jobsByRun := map[int64][]deliverydata.DeliveryRunJob{}
	for i, run := range runs {
		jobsByRun[run.RunID] = []deliverydata.DeliveryRunJob{{Name: jobName, Conclusion: new(deliverydata.DeliveryJobConclusionSuccess), CompletedAt: new(merged.Add(time.Duration(30+10*i) * time.Minute))}}
	}
	judged := deliverydata.ProductionApplies(runs, jobsByRun, deliverydata.Production{JobNames: []string{jobName}})
	created := map[int64]time.Time{}
	for _, apply := range judged.Applies {
		created[apply.RunID] = apply.CreatedAt
	}
	if !created[1].Equal(merged.Add(2*time.Minute)) || !created[2].Equal(merged.Add(25*time.Minute)) || !created[3].Equal(merged.Add(-30*time.Minute)) {
		t.Fatalf("applies' creation = %v, want run 1's created_at, run 2's start (no created_at), run 3's created_at", created)
	}
}

func TestComputeDeployedStatus(t *testing.T) {
	t.Parallel()
	deployed := &deliverydata.PullRequestDeploy{DeployID: 1, DeployedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	deployedRepos := map[string]bool{"acme/legion": true}
	for _, test := range []struct {
		name string
		pr   deliverydata.DeliveryPullRequest
		want deliverydata.DeployedStatus
	}{
		{"deployed in the deploy repository", deliverydata.DeliveryPullRequest{Repo: "acme/widgets", Deploy: deployed}, deliverydata.DeployedStatusDeployed},
		{"waiting in the deploy repository", deliverydata.DeliveryPullRequest{Repo: "acme/widgets"}, deliverydata.DeployedStatusWaiting},
		{"deployed in a repository with deploys", deliverydata.DeliveryPullRequest{Repo: "Acme/Legion", Deploy: deployed}, deliverydata.DeployedStatusDeployed},
		{"waiting in a repository with deploys", deliverydata.DeliveryPullRequest{Repo: "acme/legion"}, deliverydata.DeployedStatusWaiting},
		{"not tracked elsewhere", deliverydata.DeliveryPullRequest{Repo: "acme/other"}, deliverydata.DeployedStatusNotTracked},
	} {
		if got := deliverydata.ComputeDeployedStatus(test.pr, "acme/widgets", deployedRepos); got != test.want {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheJudgedJobNamesJudgeARunAsItsEveryJobDoes(t *testing.T) {
	t.Parallel()
	const deploy, nested, step = "production / production-apply", "dispatch-apply / staging-e2e / staging-e2e", "Run ./.github/actions/apply"
	production := deliverydata.Production{JobNames: []string{deploy, nested}, ApplyStep: new(step)}
	if got, want := production.JudgedJobNames(), []string{deploy, nested, "production", "dispatch-apply", "dispatch-apply / staging-e2e"}; !slices.Equal(got, want) {
		t.Fatalf("JudgedJobNames = %q, want %q: each listed name and each caller a skipped call of it is listed under", got, want)
	}
	base := time.Date(2026, 10, 16, 8, 0, 0, 0, time.UTC)
	success := deliverydata.DeliveryRunConclusionSuccess
	ran := func(name string, conclusion deliverydata.DeliveryJobConclusion, applyStep *string, stepConclusion *deliverydata.DeliveryJobConclusion) deliverydata.DeliveryRunJob {
		return deliverydata.DeliveryRunJob{Name: name, Conclusion: new(conclusion), CompletedAt: new(base), ApplyStep: applyStep, ApplyStepConclusion: stepConclusion}
	}
	other := []deliverydata.DeliveryRunJob{
		ran("build", deliverydata.DeliveryJobConclusionSuccess, nil, nil),
		ran("production-apply", deliverydata.DeliveryJobConclusionSkipped, nil, nil),
		ran("dispatch-apply / dispatch-apply", deliverydata.DeliveryJobConclusionSuccess, nil, nil),
	}
	every := map[int64][]deliverydata.DeliveryRunJob{
		1: append(slices.Clone(other), ran(deploy, deliverydata.DeliveryJobConclusionSuccess, new(step), new(deliverydata.DeliveryJobConclusionSuccess))),
		2: append(slices.Clone(other), ran(deploy, deliverydata.DeliveryJobConclusionSuccess, new(step), new(deliverydata.DeliveryJobConclusionSkipped))),
		3: append(slices.Clone(other), ran(deploy, deliverydata.DeliveryJobConclusionSuccess, new(step), nil)),
		4: append(slices.Clone(other), ran(nested, deliverydata.DeliveryJobConclusionSuccess, new(step), new(deliverydata.DeliveryJobConclusionSuccess))),
		5: append(slices.Clone(other), ran("production", deliverydata.DeliveryJobConclusionSkipped, nil, nil)),
		6: append(slices.Clone(other), ran("dispatch-apply / staging-e2e", deliverydata.DeliveryJobConclusionSkipped, nil, nil)),
		7: append(slices.Clone(other), ran("dispatch-apply", deliverydata.DeliveryJobConclusionSkipped, nil, nil)),
		8: slices.Clone(other),
	}
	runs := make([]deliverydata.DeliveryRun, len(every))
	for i := range runs {
		runs[i] = deliverydata.DeliveryRun{Repo: "acme/widgets", RunID: int64(i + 1), HeadCommitAt: base, Conclusion: &success}
	}
	judgedNames := production.JudgedJobNames()
	named := map[int64][]deliverydata.DeliveryRunJob{}
	for id, jobs := range every {
		for _, job := range jobs {
			if slices.Contains(judgedNames, job.Name) {
				named[id] = append(named[id], job)
			}
		}
	}
	runIDs := func(listed []deliverydata.DeliveryRun) []int64 {
		ids := make([]int64, len(listed))
		for i, run := range listed {
			ids[i] = run.RunID
		}
		return ids
	}
	applyIDs := func(applies []deliverydata.Apply) []int64 {
		ids := make([]int64, len(applies))
		for i, apply := range applies {
			ids[i] = apply.RunID
		}
		return ids
	}
	unmatchedIDs := func(unmatched []deliverydata.UnmatchedRun) []int64 {
		ids := make([]int64, len(unmatched))
		for i, run := range unmatched {
			ids[i] = run.Run.RunID
		}
		return ids
	}
	withoutNested := append(slices.Clone(runs[:3]), runs[4:]...)
	cases := []struct {
		name          string
		listing       []deliverydata.DeliveryRun
		wantApplies   []int64
		wantMissing   []int64
		wantUnmatched []int64
	}{
		{"all rules exercised with both real listed names", runs, []int64{1, 4}, []int64{3}, []int64{8}},
		{"only deploy real so nested callers stay unmatched", withoutNested, []int64{1}, []int64{3}, []int64{6, 7, 8}},
		{"no real listed name so every skipped caller is unmatched", runs[4:], nil, nil, []int64{5, 6, 7, 8}},
		{"single skipped caller alone", []deliverydata.DeliveryRun{runs[4]}, nil, nil, []int64{5}},
		{"single unmatched run alone", []deliverydata.DeliveryRun{runs[7]}, nil, nil, []int64{8}},
	}
	for _, tc := range cases {
		want, got := deliverydata.ProductionApplies(tc.listing, every, production), deliverydata.ProductionApplies(tc.listing, named, production)
		if gotIDs := applyIDs(want.Applies); !slices.Equal(gotIDs, tc.wantApplies) {
			t.Errorf("%s: every-job applies = %v, want %v", tc.name, gotIDs, tc.wantApplies)
		}
		if gotIDs := runIDs(want.StepMissing); !slices.Equal(gotIDs, tc.wantMissing) {
			t.Errorf("%s: every-job step_missing = %v, want %v", tc.name, gotIDs, tc.wantMissing)
		}
		if gotIDs := unmatchedIDs(want.Unmatched); !slices.Equal(gotIDs, tc.wantUnmatched) {
			t.Errorf("%s: every-job unmatched = %v, want %v", tc.name, gotIDs, tc.wantUnmatched)
		}
		if !slices.Equal(got.Applies, want.Applies) {
			t.Errorf("%s: over runs %v, the deploys judged by name = %+v, want %+v", tc.name, runIDs(tc.listing), got.Applies, want.Applies)
		}
		if !slices.Equal(runIDs(got.StepMissing), runIDs(want.StepMissing)) {
			t.Errorf("%s: over runs %v, the runs missing their step judged by name = %v, want %v", tc.name, runIDs(tc.listing), runIDs(got.StepMissing), runIDs(want.StepMissing))
		}
		if gotUnmatched, wantUnmatched := unmatchedIDs(got.Unmatched), unmatchedIDs(want.Unmatched); !slices.Equal(gotUnmatched, wantUnmatched) {
			t.Errorf("%s: over runs %v, the unmatched runs judged by name = %v, want %v", tc.name, runIDs(tc.listing), gotUnmatched, wantUnmatched)
		}
	}
}
