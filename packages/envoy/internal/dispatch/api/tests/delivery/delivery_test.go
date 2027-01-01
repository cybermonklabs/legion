//go:build testhooks

package delivery_test

import (
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestGetDeliveryTimelineComputesDeployedStatusAndFacets(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	pool := database.Pool
	ctx := t.Context()

	if _, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	merged := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	deployedAt := merged.Add(2 * time.Hour)
	waitingMerged := merged.Add(time.Hour)

	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice') on conflict do nothing`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, priority, created_by, rank) values ('ACME-1', 'ACME', 1, 'x', 'todo', 0, '{"kind":"system","id":"test"}', 'U')`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	issueKey := "ACME-1"
	for _, pr := range []delivery.DeliveryPullRequest{
		{Repo: "acme/widgets", Number: 1, Title: "feat: shipped", URL: "https://github.com/acme/widgets/pull/1", Author: "octocat", MergedAt: &merged, CreatedAt: &merged, IssueKey: &issueKey},
		{Repo: "acme/widgets", Number: 2, Title: "feat: waiting", URL: "https://github.com/acme/widgets/pull/2", Author: "octocat", MergedAt: &waitingMerged, CreatedAt: &waitingMerged},
		{Repo: "acme/other", Number: 3, Title: "feat: elsewhere", URL: "https://github.com/acme/other/pull/3", Author: "octocat", MergedAt: &merged, CreatedAt: &merged},
	} {
		if err := delivery.UpsertPullRequest(ctx, pool, pr); err != nil {
			t.Fatalf("seed PR %s#%d: %v", pr.Repo, pr.Number, err)
		}
	}

	runSuccess := delivery.DeliveryRunConclusionSuccess
	jobSuccess := delivery.DeliveryJobConclusionSuccess
	if err := delivery.UpsertRun(ctx, pool, delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: 100, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "deadbeef",
		HeadCommitAt: merged, StartedAt: deployedAt, CreatedAt: new(merged.Add(time.Minute)), CompletedAt: &deployedAt, Conclusion: &runSuccess,
		URL: "https://github.com/acme/widgets/actions/runs/100", HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	if err := delivery.UpsertRunJobs(ctx, pool, "acme/widgets", 100, nil, []delivery.DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 100, Name: "widgets-release / widgets-release", StartedAt: &deployedAt, CompletedAt: &deployedAt, Conclusion: &jobSuccess},
	}, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("seed run job: %v", err)
	}
	deliverytest.ShipAsALinearHistory(t, pool)

	from := merged.Add(-time.Hour).Format(time.RFC3339)
	to := merged.Add(24 * time.Hour).Format(time.RFC3339)
	window := "from=" + from + "&to=" + to
	body := testserver.GetDeliveryTimeline(t, database, window)
	if len(body.PRs) != 3 {
		t.Fatalf("len(prs) = %d, want 3; body=%+v", len(body.PRs), body)
	}
	status := map[string]delivery.DeployedStatus{}
	for _, pr := range body.PRs {
		status[pr.ID] = pr.DeployedStatus
	}
	if status["acme/widgets#1"] != delivery.DeployedStatusDeployed {
		t.Errorf("acme/widgets#1 deployed_status = %q, want deployed", status["acme/widgets#1"])
	}
	if status["acme/widgets#2"] != delivery.DeployedStatusWaiting {
		t.Errorf("acme/widgets#2 deployed_status = %q, want waiting", status["acme/widgets#2"])
	}
	if status["acme/other#3"] != delivery.DeployedStatusNotTracked {
		t.Errorf("acme/other#3 deployed_status = %q, want not_tracked", status["acme/other#3"])
	}
	if len(body.Runs) != 1 || len(body.Runs[0].PRs) != 1 || body.Runs[0].PRs[0].ID != "acme/widgets#1" || body.Runs[0].PRs[0].Title != "feat: shipped" {
		t.Fatalf("runs = %+v, want one run shipping acme/widgets#1 with its title", body.Runs)
	}
	production := body.Runs[0].Production
	if production == nil || production.Conclusion == nil || *production.Conclusion != delivery.DeliveryJobConclusionSuccess ||
		production.CompletedAt == nil || !production.CompletedAt.Equal(deployedAt) {
		t.Fatalf("runs[0].production = %+v, want the production job's success at %s", production, deployedAt)
	}

	deployedBody := testserver.GetDeliveryTimeline(t, database, window+"&deployed=deployed")
	if len(deployedBody.PRs) != 1 || deployedBody.PRs[0].ID != "acme/widgets#1" {
		t.Fatalf("deployed=deployed filter: prs = %+v, want only acme/widgets#1", deployedBody.PRs)
	}

	priorityBody := testserver.GetDeliveryTimeline(t, database, window+"&priority=P0")
	if len(priorityBody.PRs) != 1 || priorityBody.PRs[0].ID != "acme/widgets#1" {
		t.Fatalf("priority=P0 filter: prs = %+v, want only acme/widgets#1 (the P0 issue's PR)", priorityBody.PRs)
	}
	priorityDigitBody := testserver.GetDeliveryTimeline(t, database, window+"&priority=0")
	if len(priorityDigitBody.PRs) != 1 || priorityDigitBody.PRs[0].ID != "acme/widgets#1" {
		t.Fatalf("priority=0 filter: prs = %+v, want only acme/widgets#1", priorityDigitBody.PRs)
	}

	otherBody := testserver.GetDeliveryTimeline(t, database, window+"&repo=acme/other")
	if len(otherBody.PRs) != 1 || otherBody.PRs[0].ID != "acme/other#3" {
		t.Fatalf("repo=acme/other filter: prs = %+v, want only acme/other#3", otherBody.PRs)
	}
	if len(otherBody.Runs) != 1 || len(otherBody.Runs[0].PRs) != 1 || otherBody.Runs[0].PRs[0].ID != "acme/widgets#1" {
		t.Fatalf("repo=acme/other filter: runs[0].prs = %+v, want the shipped acme/widgets#1 whatever the facets", otherBody.Runs)
	}
}

// TestALinearHistoryWithNoDeployShipsNothing: a history with a merged pull request and no production
// Apply ships as a linear one with no deploy, no attribution and no current build.
func TestALinearHistoryWithNoDeployShipsNothing(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx, pool := t.Context(), database.Pool
	if _, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	merged := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
		Repo: "acme/widgets", Number: 1, Title: "feat: waiting", URL: "https://github.com/acme/widgets/pull/1",
		Author: "octocat", MergedAt: &merged, CreatedAt: &merged,
	}); err != nil {
		t.Fatalf("seed the merged pull request: %v", err)
	}
	deliverytest.ShipAsALinearHistory(t, pool)
	var deploys, attributed, pointers int
	if err := pool.QueryRow(ctx, `select (select count(*) from deploys), (select count(*) from pull_request_deploys),
		(select count(*) from deploys where repo = 'acme/widgets' and program = 'delivery' and current)`).Scan(&deploys, &attributed, &pointers); err != nil {
		t.Fatal(err)
	}
	if deploys != 0 || attributed != 0 || pointers != 0 {
		t.Fatalf("a history with no deploy shipped %d deploys, %d attributions and %d current rows; want none", deploys, attributed, pointers)
	}
}

func TestDeliveryProductionRuleSelectsLaterAppliedListedJob(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx, pool := t.Context(), database.Pool
	const stoodDownName, appliedName, step = "production-apply / production-apply", "production / production-apply", "Run apply"
	settings := delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{stoodDownName, appliedName}, ProductionApplyStepName: new(step),
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml", PopulationAuthors: []string{"octocat"},
	}
	if _, err := delivery.PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	merged := time.Date(2024, 4, 1, 10, 0, 0, 0, time.UTC)
	created, started := merged.Add(time.Minute), merged.Add(2*time.Hour)
	stoodDownAt, appliedAt := started.Add(time.Hour), started.Add(2*time.Hour)
	runSuccess, jobSuccess, jobSkipped := delivery.DeliveryRunConclusionSuccess, delivery.DeliveryJobConclusionSuccess, delivery.DeliveryJobConclusionSkipped
	run := delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: 704, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "deadbeef",
		HeadCommitAt: created, CreatedAt: &created, StartedAt: started, CompletedAt: new(appliedAt), Conclusion: &runSuccess,
		URL: "https://github.com/acme/widgets/actions/runs/704", HeadBranch: new("main"), Event: new("push"),
	}
	jobs := []delivery.DeliveryRunJob{
		{Repo: run.Repo, RunID: run.RunID, Name: stoodDownName, StartedAt: new(started), CompletedAt: new(stoodDownAt), Conclusion: &jobSuccess, ApplyStep: new(step), ApplyStepConclusion: &jobSkipped},
		{Repo: run.Repo, RunID: run.RunID, Name: appliedName, StartedAt: new(started), CompletedAt: new(appliedAt), Conclusion: &jobSuccess, ApplyStep: new(step), ApplyStepConclusion: &jobSuccess},
	}
	if err := delivery.UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	if err := delivery.UpsertRunJobs(ctx, pool, run.Repo, run.RunID, nil, jobs, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("seed run jobs: %v", err)
	}
	pr := delivery.DeliveryPullRequest{Repo: run.Repo, Number: 704, Title: "feat: applied", URL: "https://github.com/acme/widgets/pull/704", Author: "octocat", CreatedAt: &merged, MergedAt: &merged}
	if err := delivery.UpsertPullRequest(ctx, pool, pr); err != nil {
		t.Fatalf("seed pull request: %v", err)
	}
	production := settings.Production()
	applies := delivery.ProductionApplies([]delivery.DeliveryRun{run}, map[int64][]delivery.DeliveryRunJob{run.RunID: jobs}, production).Applies
	if len(applies) != 1 || applies[0].RunID != run.RunID || !applies[0].CompletedAt.Equal(appliedAt) {
		t.Fatalf("containment applies = %+v, want run %d at %s", applies, run.RunID, appliedAt)
	}
	deliverytest.ShipAsALinearHistory(t, pool)
	waiting, err := delivery.ListPullRequestsWaitingAt(ctx, pool, run.Repo, stoodDownAt.Add(30*time.Minute))
	if err != nil {
		t.Fatalf("list waiting pull requests: %v", err)
	}
	if len(waiting) != 1 || waiting[0].Deploy == nil || waiting[0].Deploy.RunID == nil || *waiting[0].Deploy.RunID != run.RunID || !waiting[0].Deploy.DeployedAt.Equal(appliedAt) {
		t.Fatalf("SQL waiting result = %+v, want run %d at %s", waiting, run.RunID, appliedAt)
	}
	timing := measures.DeployJobs([]delivery.DeliveryRun{run}, map[int64][]delivery.DeliveryRunJob{run.RunID: jobs}, []measures.DeployJobCard{{
		CardID: "production_apply", Production: production,
	}}, measures.ShownDays(appliedAt))["production_apply"]
	if timing.Total.N != 1 || timing.Total.Success != 1 {
		t.Fatalf("Pipeline production timing = %+v, want one applied job", timing.Total)
	}
	body := testserver.GetDeliveryTimeline(t, database, "from="+merged.Add(-time.Hour).Format(time.RFC3339)+"&to="+appliedAt.Add(time.Hour).Format(time.RFC3339))
	if len(body.Runs) != 1 || body.Runs[0].Production == nil || body.Runs[0].Production.Conclusion == nil ||
		*body.Runs[0].Production.Conclusion != jobSuccess || body.Runs[0].Production.CompletedAt == nil || !body.Runs[0].Production.CompletedAt.Equal(appliedAt) {
		t.Fatalf("timeline production = %+v, want success at %s", body.Runs, appliedAt)
	}
}

func TestGetDeliveryTimelineAnswersThePullRequestsStillWaitingAtFrom(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	pool := database.Pool
	ctx := t.Context()
	if _, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release / release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat", "hubot"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	from := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := from.Add(d); return &v }
	day := 24 * time.Hour
	for _, pr := range []delivery.DeliveryPullRequest{
		{Repo: "acme/widgets", Number: 11, Title: "feat: shipped before", Author: "octocat", MergedAt: at(-3 * day)},
		{Repo: "acme/widgets", Number: 10, Title: "feat: still waiting", Author: "octocat", MergedAt: at(-2 * day)},
		{Repo: "acme/widgets", Number: 12, Title: "feat: ships later", Author: "hubot", MergedAt: at(-1 * day)},
		{Repo: "acme/other", Number: 13, Title: "feat: elsewhere", Author: "octocat", MergedAt: at(-1 * day)},
		{Repo: "acme/widgets", Number: 15, Title: "feat: never ships", Author: "octocat", MergedAt: at(-6 * time.Hour)},
		{Repo: "acme/widgets", Number: 14, Title: "feat: in window", Author: "octocat", MergedAt: at(time.Hour)},
	} {
		pr.URL = "https://github.com/" + pr.Repo + "/pull/" + strconv.Itoa(pr.Number)
		pr.CreatedAt = pr.MergedAt
		if err := delivery.UpsertPullRequest(ctx, pool, pr); err != nil {
			t.Fatalf("seed PR %s#%d: %v", pr.Repo, pr.Number, err)
		}
	}
	runSuccess := delivery.DeliveryRunConclusionSuccess
	jobSuccess := delivery.DeliveryJobConclusionSuccess
	for _, run := range []struct {
		id         int64
		head, done *time.Time
	}{
		{id: 200, head: at(-2*day - 12*time.Hour), done: at(-2*day - 11*time.Hour)},
		{id: 201, head: at(-12 * time.Hour), done: at(2 * time.Hour)},
	} {
		if err := delivery.UpsertRun(ctx, pool, delivery.DeliveryRun{
			Repo: "acme/widgets", RunID: run.id, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha" + strconv.FormatInt(run.id, 10),
			HeadCommitAt: *run.head, StartedAt: *run.head, CompletedAt: run.done, Conclusion: &runSuccess,
			URL: "https://github.com/acme/widgets/actions/runs/" + strconv.FormatInt(run.id, 10), HeadBranch: new("main"), Event: new("push"),
		}); err != nil {
			t.Fatalf("seed run %d: %v", run.id, err)
		}
		if err := delivery.UpsertRunJobs(ctx, pool, "acme/widgets", run.id, nil, []delivery.DeliveryRunJob{
			{Repo: "acme/widgets", RunID: run.id, Name: "release / release", StartedAt: run.head, CompletedAt: run.done, Conclusion: &jobSuccess},
		}, delivery.ListedAfterEnd(nil)); err != nil {
			t.Fatalf("seed run %d's job: %v", run.id, err)
		}
	}
	deliverytest.ShipAsALinearHistory(t, pool)

	window := "from=" + from.Format(time.RFC3339) + "&to=" + from.Add(day).Format(time.RFC3339)
	body := testserver.GetDeliveryTimeline(t, database, window)
	want := []delivery.DeliveryWaitingPRView{
		{MergedAt: *at(-2 * day), DeployedAt: at(2 * time.Hour)},
		{MergedAt: *at(-1 * day), DeployedAt: at(2 * time.Hour)},
		{MergedAt: *at(-6 * time.Hour)},
	}
	if !waitingEqual(body.Waiting, want) {
		t.Fatalf("waiting = %+v, want #10 and #12 shipped by run 201 after from, then #15 never shipped", body.Waiting)
	}

	octocat := testserver.GetDeliveryTimeline(t, database, window+"&author=octocat")
	if !waitingEqual(octocat.Waiting, []delivery.DeliveryWaitingPRView{want[0], want[2]}) {
		t.Fatalf("author=octocat waiting = %+v, want #10 and #15", octocat.Waiting)
	}
}

func waitingEqual(got, want []delivery.DeliveryWaitingPRView) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !got[i].MergedAt.Equal(want[i].MergedAt) || (got[i].DeployedAt == nil) != (want[i].DeployedAt == nil) ||
			(got[i].DeployedAt != nil && !got[i].DeployedAt.Equal(*want[i].DeployedAt)) {
			return false
		}
	}
	return true
}

func TestGetDeliveryTimelineCreditsAMergeQueueMergeToTheDeployCreatedAfterIt(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	pool := database.Pool
	ctx := t.Context()
	if _, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release / release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	merged := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	opened := merged.Add(-time.Hour)
	if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
		Repo: "acme/widgets", Number: 1, Title: "feat: through the merge queue", URL: "https://github.com/acme/widgets/pull/1",
		Author: "octocat", CreatedAt: &opened, MergedAt: &merged,
	}); err != nil {
		t.Fatalf("seed PR: %v", err)
	}
	runSuccess, jobSuccess := delivery.DeliveryRunConclusionSuccess, delivery.DeliveryJobConclusionSuccess
	for _, run := range []struct {
		id                           int64
		head, created, started, done time.Time
	}{
		{id: 699, head: merged.Add(-50 * time.Minute), created: merged.Add(-40 * time.Minute), started: merged.Add(5 * time.Minute), done: merged.Add(15 * time.Minute)},
		{id: 700, head: merged.Add(-20 * time.Minute), created: merged.Add(time.Minute), started: merged.Add(time.Minute), done: merged.Add(30 * time.Minute)},
		{id: 701, head: merged.Add(10 * time.Minute), created: merged.Add(11 * time.Minute), started: merged.Add(11 * time.Minute), done: merged.Add(70 * time.Minute)},
	} {
		if err := delivery.UpsertRun(ctx, pool, delivery.DeliveryRun{
			Repo: "acme/widgets", RunID: run.id, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha" + strconv.FormatInt(run.id, 10),
			HeadCommitAt: run.head, StartedAt: run.started, CreatedAt: &run.created, CompletedAt: &run.done, Conclusion: &runSuccess,
			URL: "https://github.com/acme/widgets/actions/runs/" + strconv.FormatInt(run.id, 10), HeadBranch: new("main"), Event: new("push"),
		}); err != nil {
			t.Fatalf("seed run %d: %v", run.id, err)
		}
		if err := delivery.UpsertRunJobs(ctx, pool, "acme/widgets", run.id, nil, []delivery.DeliveryRunJob{
			{Repo: "acme/widgets", RunID: run.id, Name: "release / release", StartedAt: &run.started, CompletedAt: &run.done, Conclusion: &jobSuccess},
		}, delivery.ListedAfterEnd(nil)); err != nil {
			t.Fatalf("seed run %d's job: %v", run.id, err)
		}
	}
	deliverytest.ShipAsALinearHistory(t, pool)
	recordDeployBefore(t, pool, "acme/widgets", merged.Add(-time.Hour))

	window := "from=" + merged.Add(-10*time.Minute).Format(time.RFC3339) + "&to=" + merged.Add(24*time.Hour).Format(time.RFC3339)
	body := testserver.GetDeliveryTimeline(t, database, window)
	if len(body.PRs) != 1 || body.PRs[0].DeployRun == nil || *body.PRs[0].DeployRun != 700 ||
		body.PRs[0].DeployedAt == nil || !body.PRs[0].DeployedAt.Equal(merged.Add(30*time.Minute)) {
		t.Fatalf("prs = %+v, want #1 shipped by run 700 at %s", body.PRs, merged.Add(30*time.Minute))
	}
	measured := getDeliveryMeasures(t, database, window)
	assertMeasuresSpread(t, "merge_to_production", measured.Measures.LeadTime.MergeToProduction, 30, 30, 30)
}

func seedDeliveryIssueFacts(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice') on conflict do nothing`,
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by) values
			('ACME', 1, 'acme/arch', 'main', 1, '{"kind":"system","id":"test"}'),
			('ACME', 2, 'acme/docs', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (900, 'ACME', 'c1', '{}'), (901, 'ACME', 'd1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			('ACME', 'platform', 'The platform', '', null, 900, 1),
			('ACME', 'api', 'Public API', '', 'platform', 900, 1),
			('ACME', 'docs', 'Documentation', '', null, 901, 2)`,
		`insert into issues (key, project_key, number, title, status, priority, created_by, rank) values
			('ACME-1', 'ACME', 1, 'Ship widgets', 'todo', 0, '{"kind":"system","id":"test"}', 'U'),
			('ACME-3', 'ACME', 3, 'Tidy docs', 'todo', null, '{"kind":"system","id":"test"}', 'W')`,
		`insert into issues (key, project_key, number, title, status, priority, parent_key, created_by, rank) values
			('ACME-2', 'ACME', 2, 'Widget child', 'todo', 2, 'ACME-1', '{"kind":"system","id":"test"}', 'V'),
			('ACME-4', 'ACME', 4, 'Follow-up fix', 'todo', null, 'ACME-1', '{"kind":"system","id":"test"}', 'X')`,
		`insert into issue_components (issue_key, mode, reason) values ('ACME-1', 'explicit', null), ('ACME-3', 'none', 'chore')`,
		`insert into issue_component_members (issue_key, project_key, component_id) values ('ACME-1', 'ACME', 'api')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed issue facts: %v\n%s", err, statement)
		}
	}
}

func deliveryPRIDs(prs []delivery.DeliveryPRView) []string {
	ids := make([]string, len(prs))
	for i, pr := range prs {
		ids[i] = pr.ID
	}
	slices.Sort(ids)
	return ids
}

func TestGetDeliveryTimelineJoinsIssueFactsAndCountsFacets(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx := t.Context()
	if _, err := delivery.PutSettings(ctx, database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat", "hubot"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	seedDeliveryIssueFacts(t, database)

	merged := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	key := func(k string) *string { return &k }
	for _, pr := range []delivery.DeliveryPullRequest{
		{Repo: "acme/widgets", Number: 1, Title: "feat: ship the api", Author: "octocat", IssueKey: key("ACME-1")},
		{Repo: "acme/widgets", Number: 2, Title: "fix: child widget", Author: "hubot", IssueKey: key("ACME-2"), Rework: true},
		{Repo: "acme/widgets", Number: 5, Title: "fix: follow up the launch", Author: "octocat", IssueKey: key("ACME-4")},
		{Repo: "acme/other", Number: 3, Title: "docs: tidy", Author: "octocat", IssueKey: key("ACME-3")},
		{Repo: "acme/other", Number: 4, Title: "chore: no issue", Author: "hubot"},
	} {
		pr.URL = "https://github.com/" + pr.Repo + "/pull/" + strconv.Itoa(pr.Number)
		at := merged.Add(time.Duration(pr.Number) * time.Minute)
		pr.MergedAt, pr.CreatedAt = &at, &at
		if err := delivery.UpsertPullRequest(ctx, database.Pool, pr); err != nil {
			t.Fatalf("seed PR %s#%d: %v", pr.Repo, pr.Number, err)
		}
	}
	window := "from=" + merged.Add(-time.Hour).Format(time.RFC3339) + "&to=" + merged.Add(time.Hour).Format(time.RFC3339)

	body := testserver.GetDeliveryTimeline(t, database, window)
	byID := map[string]delivery.DeliveryPRView{}
	for _, pr := range body.PRs {
		byID[pr.ID] = pr
	}
	for id, want := range map[string]struct {
		title, priority, from *string
		components            []string
	}{
		"acme/widgets#1": {key("Ship widgets"), key("P0"), nil, []string{"ACME/api"}},
		"acme/widgets#2": {key("Widget child"), key("P2"), nil, []string{"ACME/api"}},
		"acme/widgets#5": {key("Follow-up fix"), key("P0"), key("ACME-1"), []string{"ACME/api"}},
		"acme/other#3":   {key("Tidy docs"), nil, nil, []string{}},
		"acme/other#4":   {nil, nil, nil, []string{}},
	} {
		got := byID[id]
		if !reflect.DeepEqual(got.IssueTitle, want.title) || !reflect.DeepEqual(got.Priority, want.priority) ||
			!reflect.DeepEqual(got.PriorityFrom, want.from) || !reflect.DeepEqual(got.Components, want.components) {
			t.Errorf("%s: issue_title=%v priority=%v priority_from=%v components=%v, want %v %v %v %v", id,
				core.DerefForTest(got.IssueTitle), core.DerefForTest(got.Priority), core.DerefForTest(got.PriorityFrom), got.Components,
				core.DerefForTest(want.title), core.DerefForTest(want.priority), core.DerefForTest(want.from), want.components)
		}
	}
	wantComponents := map[string]delivery.DeliveryComponentView{
		"ACME/platform": {Title: "The platform"},
		"ACME/api":      {Title: "Public API", Parent: key("ACME/platform")},
		"ACME/docs":     {Title: "Documentation"},
	}
	if !reflect.DeepEqual(body.Components, wantComponents) {
		t.Errorf("components = %+v, want %+v", body.Components, wantComponents)
	}
	if want := map[string]string{"ACME-1": "Ship widgets", "ACME-2": "Widget child", "ACME-3": "Tidy docs", "ACME-4": "Follow-up fix"}; !reflect.DeepEqual(body.IssueTitles, want) {
		t.Errorf("issue_titles = %v, want %v", body.IssueTitles, want)
	}

	for query, want := range map[string][]string{
		"component=ACME/platform":                  {"acme/widgets#1", "acme/widgets#2", "acme/widgets#5"},
		"component=__no_component__":               {"acme/other#3"},
		"component=__no_issue__":                   {"acme/other#4"},
		"priority=__no_priority__":                 {"acme/other#3"},
		"priority=P0":                              {"acme/widgets#1", "acme/widgets#5"},
		"priority=p2&priority=__no_issue__":        {"acme/other#4", "acme/widgets#2"},
		"parent_agent=__no_session__&author=hubot": {"acme/other#4", "acme/widgets#2"},
		"q=CHILD":       {"acme/widgets#2"},
		"q=widgets%233": {},
		"q=other%233":   {"acme/other#3"},
	} {
		got := deliveryPRIDs(testserver.GetDeliveryTimeline(t, database, window+"&"+query).PRs)
		if !slices.Equal(got, want) {
			t.Errorf("%s: prs = %v, want %v", query, got, want)
		}
	}

	counted := testserver.GetDeliveryTimeline(t, database, window+"&repo=acme/widgets")
	wantCounts := map[string]map[string]int{
		"repo":         {"acme/widgets": 3, "acme/other": 2},
		"parent_agent": {"__no_session__": 3},
		"session":      {},
		"issue":        {"ACME-1": 1, "ACME-2": 1, "ACME-4": 1},
		"priority":     {"P0": 2, "P2": 1},
		"component":    {"ACME/api": 3},
		"author":       {"octocat": 2, "hubot": 1},
		"rework":       {"value": 2, "rework": 1},
		"deployed":     {"waiting": 3},
	}
	if !reflect.DeepEqual(counted.FacetCounts, wantCounts) {
		t.Errorf("facet_counts under repo=acme/widgets = %v, want %v", counted.FacetCounts, wantCounts)
	}
	searched := testserver.GetDeliveryTimeline(t, database, window+"&repo=acme/widgets&q=api")
	if got := searched.FacetCounts["repo"]; !reflect.DeepEqual(got, map[string]int{"acme/widgets": 1}) {
		t.Errorf("facet_counts.repo under q=api = %v, want only acme/widgets#1's repository", got)
	}
	wantColors := map[string]map[string]int{
		"repo":         {"acme/widgets": 3, "acme/other": 2},
		"author":       {"octocat": 3, "hubot": 2},
		"priority":     {"P0": 2, "P2": 1, "__no_priority__": 1, "__no_issue__": 1},
		"component":    {"ACME/api": 3, "__no_component__": 1, "__no_issue__": 1},
		"parent_agent": {"__no_session__": 5},
	}
	if !reflect.DeepEqual(counted.ColorCounts, wantColors) {
		t.Errorf("color_counts = %v, want %v (no facet applied)", counted.ColorCounts, wantColors)
	}
}

func TestGetDeliveryTimelineFacetsComponentsOfEverySource(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx := t.Context()
	if _, err := delivery.PutSettings(ctx, database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	seedDeliveryIssueFacts(t, database)
	for _, statement := range []string{
		`update issue_components set mode = 'explicit', reason = null where issue_key = 'ACME-3'`,
		`insert into issue_component_members (issue_key, project_key, component_id) values ('ACME-3', 'ACME', 'docs')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("attach ACME-3 to docs: %v\n%s", err, statement)
		}
	}
	merged := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	key := func(k string) *string { return &k }
	for _, pr := range []delivery.DeliveryPullRequest{
		{Repo: "acme/widgets", Number: 1, Title: "feat: ship the api", Author: "octocat", IssueKey: key("ACME-1")},
		{Repo: "acme/widgets", Number: 3, Title: "docs: tidy", Author: "octocat", IssueKey: key("ACME-3")},
	} {
		pr.URL = "https://github.com/" + pr.Repo + "/pull/" + strconv.Itoa(pr.Number)
		at := merged.Add(time.Duration(pr.Number) * time.Minute)
		pr.MergedAt, pr.CreatedAt = &at, &at
		if err := delivery.UpsertPullRequest(ctx, database.Pool, pr); err != nil {
			t.Fatalf("seed PR %s#%d: %v", pr.Repo, pr.Number, err)
		}
	}
	window := "from=" + merged.Add(-time.Hour).Format(time.RFC3339) + "&to=" + merged.Add(time.Hour).Format(time.RFC3339)

	body := testserver.GetDeliveryTimeline(t, database, window)
	components := map[string][]string{}
	for _, pr := range body.PRs {
		components[pr.ID] = pr.Components
	}
	if want := map[string][]string{"acme/widgets#1": {"ACME/api"}, "acme/widgets#3": {"ACME/docs"}}; !reflect.DeepEqual(components, want) {
		t.Fatalf("pull request components = %v, want %v", components, want)
	}
	if got, want := body.FacetCounts["component"], map[string]int{"ACME/api": 1, "ACME/docs": 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("facet_counts.component = %v, want %v", got, want)
	}
	if _, ok := body.Components["ACME/docs"]; !ok {
		t.Fatalf("components = %+v, want acme/docs' docs among them", body.Components)
	}
	if got := deliveryPRIDs(testserver.GetDeliveryTimeline(t, database, window+"&component=ACME/docs").PRs); !slices.Equal(got, []string{"acme/widgets#3"}) {
		t.Fatalf("component=ACME/docs: prs = %v, want acme/widgets#3", got)
	}
}

func TestGetDeliveryTimelineSurfacesReconcileErrorOnFreshness(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx := t.Context()
	if _, err := delivery.PutSettings(ctx, database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	if err := delivery.RecordReconcileError(ctx, database.Pool, "the installation lacks Actions: read on acme/widgets"); err != nil {
		t.Fatalf("seed reconcile error: %v", err)
	}

	body := testserver.GetDeliveryTimeline(t, database, "")
	if body.Freshness.LastError == nil || *body.Freshness.LastError != "the installation lacks Actions: read on acme/widgets" {
		t.Fatalf("freshness.last_error = %v, want the recorded permission failure by name", body.Freshness.LastError)
	}
}

func TestNewDeliveryRowGivesEveryColourFacetAValue(t *testing.T) {
	t.Parallel()
	bare := core.NewDeliveryRowForTest(delivery.DeliveryPRView{Repo: "acme/widgets", Author: "octocat", Components: []string{}})
	for _, facet := range core.DeliveryColorFacetsForTest {
		if len(core.DeliveryRowValuesForTest(&bare)[facet]) == 0 {
			t.Fatalf("a pull request with no issue and no session has no %s value: %v", facet, core.DeliveryRowValuesForTest(&bare))
		}
	}
	if got := core.DeliveryRowValuesForTest(&bare)["rework"]; len(got) != 1 || got[0] != core.DeliveryReworkValueForTest {
		t.Fatalf("rework = %v, want [%s] for a pull request that is not rework", got, core.DeliveryReworkValueForTest)
	}
}
