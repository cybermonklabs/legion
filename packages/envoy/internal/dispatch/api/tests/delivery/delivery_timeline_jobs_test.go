//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type timelineJobsRun struct {
	id         int64
	hours      int
	conclusion delivery.DeliveryRunConclusion
	jobs       []delivery.DeliveryRunJob
	failed     []string
	root       string
}

func everyJobOf(t *testing.T, pool *store.Pool, repo string, runs []delivery.DeliveryRun) map[int64][]delivery.DeliveryRunJob {
	t.Helper()
	var ids []int64
	for _, run := range runs {
		if run.Repo != repo {
			t.Fatalf("run %d is of %s, want %s, the deploy repository", run.RunID, run.Repo, repo)
		}
		ids = append(ids, run.RunID)
	}
	var names []string
	if err := pool.QueryRow(t.Context(), `select array_agg(distinct name) from delivery_run_jobs where repo = $1 and run_id = any($2)`, repo, ids).Scan(&names); err != nil {
		t.Fatalf("read the names of the runs' jobs: %v", err)
	}
	jobs, err := delivery.ListRunJobsForRuns(t.Context(), pool, repo, ids, names)
	if err != nil {
		t.Fatalf("ListRunJobsForRuns: %v", err)
	}
	return jobs
}

func TestTheTimelineAnswersWhatEveryJobOfItsRunsAnswers(t *testing.T) {
	t.Parallel()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	pool := database.Pool
	fixture := deliverytest.Seed(t, pool, deliveryseed.Spec{})
	ctx := t.Context()
	repo := fixture.DeployRepo
	productionJob := fixture.Settings.ProductionJobNames[0]
	base := fixture.To.Add(-72 * time.Hour)
	at := func(minutes int) *time.Time { v := base.Add(time.Duration(minutes) * time.Minute); return &v }
	success, failure, skipped := delivery.DeliveryJobConclusionSuccess, delivery.DeliveryJobConclusionFailure, delivery.DeliveryJobConclusionSkipped
	added := []timelineJobsRun{
		{id: 8_000_000_001, hours: 0, conclusion: delivery.DeliveryRunConclusionFailure, jobs: []delivery.DeliveryRunJob{
			{Name: "build / image", StartedAt: at(1), CompletedAt: at(7), Conclusion: &failure},
			{Name: "build / deploy-verdict", StartedAt: at(1), CompletedAt: at(3), Conclusion: &failure},
			{Name: "lint", StartedAt: at(1), CompletedAt: at(2), Conclusion: &success},
			{Name: "production-release", Conclusion: &skipped},
		}, failed: []string{"build / deploy-verdict", "build / image"}, root: "build / image"},
		{id: 8_000_000_002, hours: 2, conclusion: delivery.DeliveryRunConclusionFailure, jobs: []delivery.DeliveryRunJob{
			{Name: "build / image", StartedAt: at(121), CompletedAt: at(126), Conclusion: &success},
			{Name: "staging-e2e / run", StartedAt: at(127), CompletedAt: at(140), Conclusion: &failure},
			{Name: productionJob, StartedAt: at(127), CompletedAt: at(133), Conclusion: &failure},
		}, failed: []string{productionJob, "staging-e2e / run"}, root: productionJob},
		{id: 8_000_000_003, hours: 4, conclusion: delivery.DeliveryRunConclusionFailure, jobs: []delivery.DeliveryRunJob{
			{Name: "build / image", StartedAt: at(241), CompletedAt: at(246), Conclusion: &success},
			{Name: productionJob, StartedAt: at(247), CompletedAt: at(253), Conclusion: &success},
			{Name: "page-oncall", StartedAt: at(254), CompletedAt: at(258), Conclusion: &failure},
			{Name: "release-verdict", StartedAt: at(254), CompletedAt: at(256), Conclusion: &failure},
		}, failed: []string{"page-oncall", "release-verdict"}, root: "release-verdict"},
		{id: 8_000_000_004, hours: 6, conclusion: delivery.DeliveryRunConclusionSuccess, jobs: []delivery.DeliveryRunJob{
			{Name: "lint", StartedAt: at(361), CompletedAt: at(362), Conclusion: &failure},
			{Name: "build / image", StartedAt: at(361), CompletedAt: at(366), Conclusion: &success},
			{Name: productionJob, StartedAt: at(367), CompletedAt: at(373), Conclusion: &success},
		}, failed: []string{"lint"}, root: "lint"},
	}
	for _, run := range added {
		created := base.Add(time.Duration(run.hours) * time.Hour)
		if err := delivery.UpsertRun(ctx, pool, delivery.DeliveryRun{
			Repo: repo, RunID: run.id, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha" + strconv.FormatInt(run.id, 10),
			HeadCommitAt: created.Add(-time.Minute), StartedAt: created, CreatedAt: &created, CompletedAt: new(created.Add(time.Hour)),
			Conclusion: new(run.conclusion), URL: "https://github.com/" + repo + "/actions/runs/" + strconv.FormatInt(run.id, 10),
			HeadBranch: new("main"), Event: new("push"),
		}); err != nil {
			t.Fatalf("add run %d: %v", run.id, err)
		}
		for i := range run.jobs {
			run.jobs[i].Repo, run.jobs[i].RunID = repo, run.id
		}
		if err := delivery.UpsertRunJobs(ctx, pool, repo, run.id, nil, run.jobs, delivery.ListedAfterEnd(nil)); err != nil {
			t.Fatalf("add run %d's jobs: %v", run.id, err)
		}
	}

	s := testserver.DirectServer(deps)
	from, to := fixture.To.AddDate(0, 0, -7), fixture.To
	pop, err := api.ServerReadDeliveryPopulationForTest(s, ctx, fixture.Settings, from, to, url.Values{}, true)
	if err != nil {
		t.Fatalf("read the timeline's population: %v", err)
	}
	allByRun := everyJobOf(t, pool, repo, slices.Concat(core.DeliveryPopulationApplyRunsForTest(&pop), core.DeliveryPopulationWindowRunsForTest(&pop)))
	every := pop
	(*core.DeliveryPopulationJobsByRunForTest(&every)) = make(map[int64][]delivery.DeliveryRunJob, len(core.DeliveryPopulationApplyRunsForTest(&pop)))
	(*core.DeliveryPopulationWindowJobsForTest(&every)) = make(map[int64][]delivery.DeliveryRunJob, len(core.DeliveryPopulationWindowRunsForTest(&pop)))
	read, held := 0, 0
	for _, run := range core.DeliveryPopulationApplyRunsForTest(&pop) {
		jobs := allByRun[run.RunID]
		(*core.DeliveryPopulationJobsByRunForTest(&every))[run.RunID] = jobs
		read, held = read+len((*core.DeliveryPopulationJobsByRunForTest(&pop))[run.RunID]), held+len(jobs)
	}
	if read >= held {
		t.Errorf("the timeline read %d jobs of its %d apply runs, which hold %d: want the production and the failed ones alone, fewer than every job", read, len(core.DeliveryPopulationApplyRunsForTest(&pop)), held)
	}
	windowRead, windowHeld := 0, 0
	for _, run := range core.DeliveryPopulationWindowRunsForTest(&pop) {
		jobs := allByRun[run.RunID]
		(*core.DeliveryPopulationWindowJobsForTest(&every))[run.RunID] = jobs
		windowRead, windowHeld = windowRead+len((*core.DeliveryPopulationWindowJobsForTest(&pop))[run.RunID]), windowHeld+len(jobs)
	}
	if windowRead >= windowHeld {
		t.Errorf("the timeline's measures read %d jobs of its %d window deploy runs, which hold %d: want the judged production jobs alone, fewer than every job", windowRead, len(core.DeliveryPopulationWindowRunsForTest(&pop)), windowHeld)
	}

	got := core.DeliveryTimelineComputeForTest(fixture.Settings, pop, from, to, to)
	want := core.DeliveryTimelineComputeForTest(fixture.Settings, every, from, to, to)
	gotBody, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	wantBody, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !bytes.Equal(gotBody, wantBody) {
		for i := range max(len(got.Runs), len(want.Runs)) {
			if read, all := runJSON(t, got.Runs, i), runJSON(t, want.Runs, i); !bytes.Equal(read, all) {
				t.Fatalf("the timeline from the jobs read differs from the timeline from every job, first at runs[%d]:\n read:  %s\n every: %s", i, read, all)
			}
		}
		t.Fatal("the timeline from the jobs read differs from the timeline from every job outside runs[]")
	}
	window := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}.Encode()
	assertSameTree(t, "the timeline route", asJSONTree(t, testserver.ReadDeliveryBody(t, database, "timeline", window)), asJSONTree(t, gotBody))

	for _, run := range added {
		index := slices.IndexFunc(want.Runs, func(view delivery.DeliveryRunView) bool { return view.ID == run.id })
		if index < 0 {
			t.Fatalf("run %d is not on the timeline", run.id)
		}
		view := want.Runs[index]
		var failed []string
		for _, job := range view.FailedJobs {
			failed = append(failed, job.Name)
		}
		if !slices.Equal(failed, run.failed) || view.RootFailingJob == nil || view.RootFailingJob.Name != run.root {
			t.Errorf("run %d lists failed jobs %q and root %+v, want %q and %s", run.id, failed, view.RootFailingJob, run.failed, run.root)
		}
	}
}

func runJSON(t *testing.T, runs []delivery.DeliveryRunView, i int) []byte {
	t.Helper()
	if i >= len(runs) {
		return []byte("(none)")
	}
	data, err := json.Marshal(runs[i])
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return data
}
