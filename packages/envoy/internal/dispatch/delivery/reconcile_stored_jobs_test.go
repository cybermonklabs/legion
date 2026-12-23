package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// storedJobsGitHub answers a deploy workflow whose run listing holds runs, and the jobs listing of
// each run, counting the jobs requests each run is read with. A run's jobs listing holds one
// finished job until answerJobs gives it others. The run listing holds every run whatever window a
// request names, unless listByCreation makes it hold only the runs created in that window.
type storedJobsGitHub struct {
	fake *fakeGitHub

	mu       sync.Mutex
	asked    map[string]int
	listed   []map[string]any
	jobs     map[string][]map[string]any
	onJobs   func()
	onList   func()
	windowed bool
	paging   map[string]string
}

// newStoredJobsGitHub lists each of runs completed, of no attempt, until list lists others.
func newStoredJobsGitHub(t *testing.T, runs ...int) *storedJobsGitHub {
	t.Helper()
	g := &storedJobsGitHub{fake: newFakeGitHub(t), asked: map[string]int{}, listed: []map[string]any{}, jobs: map[string][]map[string]any{}, paging: map[string]string{}}
	g.fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	for _, id := range runs {
		g.listed = append(g.listed, listedRun(id, 0, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
	}
	g.fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		listed, windowed, onList := g.listed, g.windowed, g.onList
		g.mu.Unlock()
		if onList != nil {
			onList()
		}
		if windowed {
			since, until, err := parseCreatedWindow(r.URL.Query().Get("created"))
			if err != nil {
				refuseRequest(t, w, "%v", err)
				return
			}
			listed = slices.DeleteFunc(slices.Clone(listed), func(run map[string]any) bool {
				created, err := time.Parse(time.RFC3339, run["created_at"].(string))
				return err != nil || created.Before(since) || created.After(until)
			})
		}
		mustEncode(t, w, map[string]any{"total_count": len(listed), "workflow_runs": listed})
	})
	g.fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	g.fake.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		run := r.PathValue("id")
		g.mu.Lock()
		g.asked[run]++
		jobs, answered := g.jobs[run]
		onJobs, paging := g.onJobs, g.paging[run]
		g.mu.Unlock()
		if onJobs != nil {
			onJobs()
		}
		if !answered {
			jobs = []map[string]any{listedJob("build", "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success")}
		}
		// Pages of 40, the page size the reconcile asks for, each linking the next while jobs remain.
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		start, end := min((page-1)*40, len(jobs)), min(page*40, len(jobs))
		switch {
		case paging == "empty" && page > 1:
			start = end
		case paging == "repeat" && page > 1:
			start, end = 0, min(40, len(jobs))
		}
		if page*40 < len(jobs) {
			githubtest.LinkNextPage(w, r, page+1)
		}
		mustEncode(t, w, map[string]any{"total_count": len(jobs), "jobs": jobs[start:end]})
	})
	return g
}

// listByCreation makes the run listing hold only the runs created in the window a request names,
// as GitHub's created qualifier does.
func (g *storedJobsGitHub) listByCreation() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.windowed = true
}

// beforeRunsListing makes each deploy run listing request run f before it is answered.
func (g *storedJobsGitHub) beforeRunsListing(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onList = f
}

// list makes the deploy workflow's run listing hold runs, in place of the runs it held.
func (g *storedJobsGitHub) list(runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listed = runs
}

// answerJobs makes run's jobs listing hold jobs.
func (g *storedJobsGitHub) answerJobs(run int, jobs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobs[strconv.Itoa(run)] = jobs
}

// pageJobs makes run's jobs listing answer every page but its first with no job where paging is
// "empty", or with the first page's jobs again where it is "repeat", though it counts every job,
// and answer each page whole again where paging is "".
func (g *storedJobsGitHub) pageJobs(run int, paging string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paging[strconv.Itoa(run)] = paging
}

// beforeJobs makes each jobs request run f before it is answered.
func (g *storedJobsGitHub) beforeJobs(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onJobs = f
}

// requests is how many jobs requests every run was read with so far.
func (g *storedJobsGitHub) requests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, asked := range g.asked {
		n += asked
	}
	return n
}

// requestsOf is how many jobs requests run was read with so far.
func (g *storedJobsGitHub) requestsOf(run int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[strconv.Itoa(run)]
}

// listedRun is run id as a workflow-runs listing holds it: created at 02:00, which a re-run keeps,
// its attempt (none where attempt is 0) started at started, and completed with success at ended,
// or in progress where ended is empty.
func listedRun(id, attempt int, started, ended string) map[string]any {
	run := map[string]any{
		"id": id, "head_sha": fmt.Sprintf("%040x", id), "html_url": fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
		"status": "in_progress", "conclusion": nil,
		"run_started_at": started, "created_at": "2024-01-01T02:00:00Z", "updated_at": started,
		"head_commit": map[string]any{"timestamp": "2024-01-01T01:55:00Z"}, "pull_requests": []any{},
	}
	if attempt != 0 {
		run["run_attempt"] = attempt
	}
	if ended != "" {
		run["status"], run["conclusion"], run["updated_at"] = "completed", "success", ended
	}
	return run
}

// runningDeployRun is deploy run id as the intake stores it while its attempt runs, started at
// started: created at 02:00, as listedRun lists it, and not yet ended.
func runningDeployRun(id, attempt int, started string) DeliveryRun {
	return DeliveryRun{
		Repo: "acme/widgets", RunID: int64(id), Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", id),
		HeadCommitAt: *ptrTime("2024-01-01T01:55:00Z"), StartedAt: *ptrTime(started),
		CreatedAt: ptrTime("2024-01-01T02:00:00Z"), URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id), RunAttempt: new(attempt),
	}
}

// listedJob is a job of a jobs listing, started at started and finished with conclusion at
// completed.
func listedJob(name, started, completed, conclusion string) map[string]any {
	return map[string]any{"name": name, "started_at": started, "completed_at": completed, "conclusion": conclusion}
}

// endAttempt1WithReleaseFailed makes the deploy workflow's run listing hold only run's attempt 1,
// started at 02:00 and ended at 02:10, and run's jobs listing hold build, succeeded at 02:05, and
// release, failed at 02:09.
func (g *storedJobsGitHub) endAttempt1WithReleaseFailed(run int) {
	g.list(listedRun(run, 1, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
	g.answerJobs(run,
		listedJob("build", "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success"),
		listedJob("release", "2024-01-01T02:05:00Z", "2024-01-01T02:09:00Z", "failure"))
}

// endAttempt2WithReleaseSucceeded makes the deploy workflow's run listing hold only run's attempt
// 2, started at 02:20 and ended at 02:30, and run's jobs listing hold build, succeeded at 02:25,
// and release, succeeded at 02:29.
func (g *storedJobsGitHub) endAttempt2WithReleaseSucceeded(run int) {
	g.list(listedRun(run, 2, "2024-01-01T02:20:00Z", "2024-01-01T02:30:00Z"))
	g.answerJobs(run,
		listedJob("build", "2024-01-01T02:20:00Z", "2024-01-01T02:25:00Z", "success"),
		listedJob("release", "2024-01-01T02:25:00Z", "2024-01-01T02:29:00Z", "success"))
}

// requireStoredJob fails t unless run's stored job name finished with conclusion at completed.
func requireStoredJob(t *testing.T, ctx context.Context, pool *store.Pool, run int64, name string, conclusion DeliveryJobConclusion, completed string) {
	t.Helper()
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", run)
	if err != nil {
		t.Fatalf("list the stored jobs of run %d: %v", run, err)
	}
	for _, job := range jobs {
		if job.Name != name {
			continue
		}
		if job.Conclusion == nil || *job.Conclusion != conclusion || !sameTime(job.CompletedAt, *ptrTime(completed)) {
			t.Fatalf("run %d's stored job %q = %+v, want it finished with %s at %s", run, name, job, conclusion, completed)
		}
		return
	}
	t.Fatalf("run %d's stored jobs %+v hold no job %q", run, jobs, name)
}

// A pass reads no jobs of a completed run whose jobs it stored after the run ended: the first pass
// reads the jobs of each of three completed runs, finished every one, and the next pass, whose
// listing holds the same three runs, reads none of them again. Each pass's jobs line counts the
// runs it read and the runs it skipped.
//
//nolint:paralleltest // it reads the pass's jobs line through the default logger (logtest.SetDefault), which the reconcile logs to.
func TestAPassReadsNoJobsOfACompletedRunWhoseJobsAreStored(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t, 940, 941, 942)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	var records logtest.Recorder
	logtest.SetDefault(t, &records)

	reconcile.runOnce(ctx)
	if got := github.requests(); got != 3 {
		t.Fatalf("the first pass read jobs %d times, want once for each of the 3 completed runs", got)
	}
	requireJobsLines(t, &records, jobsLine{read: 3, skipped: 0})
	before := github.requests()
	reconcile.runOnce(ctx)
	read := github.requests() - before
	t.Logf("jobs requests of one pass over 3 completed runs whose jobs are stored: %d", read)
	if read != 0 {
		t.Fatalf("the pass after the jobs were stored read jobs %d times, want none", read)
	}
	requireJobsLines(t, &records, jobsLine{read: 3, skipped: 0}, jobsLine{read: 0, skipped: 3})
}

// A production-settings change undoes the final-listing proof: a run's stored jobs hold the apply
// step the production job names and apply step named when they were read (RunJobs), so the pass
// after a change of either reads a proved run's jobs again, once, and its stored apply steps follow
// the new settings. While the settings stay as they were, no pass reads the proved run's jobs,
// though only its production job holds an apply step; saving the same settings again, or adding a
// production job name none of the run's jobs holds, reads none of them. A change main's release
// commits with its own settings statement, as it does during a rolling deploy, reads the run again
// the same way.
func TestAProductionSettingsChangeReadsAProvedRunsJobsAgain(t *testing.T) {
	t.Parallel()
	release, build := "widgets-release / widgets-release", "widgets-build"
	for _, row := range []struct {
		name                  string
		beforeJobs, afterJobs []string
		beforeStep, afterStep *string
		afterReads            int
		// asMain commits the change with main's settings statement (putSettingsAsMain).
		asMain bool
		want   map[string]storedApply
	}{
		{
			name: "the apply step is renamed", beforeJobs: []string{release}, beforeStep: new("apply"),
			afterJobs: []string{release}, afterStep: new("apply-v2"), afterReads: 1,
			want: map[string]storedApply{release: {new("apply-v2"), new(DeliveryJobConclusionSuccess)}, build: {}},
		},
		{
			name: "an apply step is set where none was", beforeJobs: []string{release},
			afterJobs: []string{release}, afterStep: new("apply"), afterReads: 1,
			want: map[string]storedApply{release: {new("apply"), new(DeliveryJobConclusionFailure)}, build: {}},
		},
		{
			name: "the run's other job joins the production jobs", beforeJobs: []string{release}, beforeStep: new("apply"),
			afterJobs: []string{release, build}, afterStep: new("apply"), afterReads: 1,
			want: map[string]storedApply{release: {new("apply"), new(DeliveryJobConclusionFailure)}, build: {new("apply"), new(DeliveryJobConclusionSuccess)}},
		},
		{
			name: "the apply step is cleared", beforeJobs: []string{release}, beforeStep: new("apply"),
			afterJobs: []string{release}, afterReads: 1,
			want: map[string]storedApply{release: {}, build: {}},
		},
		{
			name: "a listed job leaves the production jobs", beforeJobs: []string{release, build}, beforeStep: new("apply"),
			afterJobs: []string{release}, afterStep: new("apply"), afterReads: 1,
			want: map[string]storedApply{release: {new("apply"), new(DeliveryJobConclusionFailure)}, build: {}},
		},
		{
			name: "the same settings are saved again", beforeJobs: []string{release}, beforeStep: new("apply"),
			afterJobs: []string{release}, afterStep: new("apply"), afterReads: 0,
			want: map[string]storedApply{release: {new("apply"), new(DeliveryJobConclusionFailure)}, build: {}},
		},
		{
			name: "a job name none of the run's jobs holds joins the production jobs", beforeJobs: []string{release}, beforeStep: new("apply"),
			afterJobs: []string{release, "widgets-deploy"}, afterStep: new("apply"), afterReads: 0,
			want: map[string]storedApply{release: {new("apply"), new(DeliveryJobConclusionFailure)}, build: {}},
		},
		{
			name: "main's settings statement renames the apply step", beforeJobs: []string{release}, beforeStep: new("apply"),
			afterJobs: []string{release}, afterStep: new("apply-v2"), afterReads: 1, asMain: true,
			want: map[string]storedApply{release: {new("apply-v2"), new(DeliveryJobConclusionSuccess)}, build: {}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			settings.ProductionJobNames, settings.ProductionApplyStepName = row.beforeJobs, row.beforeStep
			putDeliverySettings(t, ctx, pool, settings)
			github := newStoredJobsGitHub(t, 970)
			github.answerJobs(970, releaseAndBuildJobs()...)
			reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())

			requireJobsReadsOfPasses(t, ctx, reconcile, github, 970, "under the first settings", 1, 0)
			settings.ProductionJobNames, settings.ProductionApplyStepName = row.afterJobs, row.afterStep
			if row.asMain {
				if err := putSettingsAsMain(ctx, pool, settings); err != nil {
					t.Fatalf("save the settings with main's statement: %v", err)
				}
			} else {
				putDeliverySettings(t, ctx, pool, settings)
			}
			requireJobsReadsOfPasses(t, ctx, reconcile, github, 970, "after the production settings were saved", row.afterReads, 0)
			requireStoredApply(t, ctx, pool, 970, row.want)
		})
	}
}

// A pass that read the production settings before a change commits stores under the old rule
// whatever it reads after the change, and records its progress after the change deleted every
// progress row. The run that pass read the jobs of, or the run an earlier pass proved and that pass
// never listed, was created more than reconcileOverlap before the end of the pass's last window:
// the next pass, under the new settings, still lists it and leaves each stored job holding the
// apply step the new settings give, and the pass after reads none of its jobs. The change may
// commit through this release's PutSettings or main's settings statement.
func TestJobsAPassStoredUnderReplacedSettingsAreReadAgain(t *testing.T) {
	t.Parallel()
	release, build := "widgets-release / widgets-release", "widgets-build"
	for _, row := range []struct {
		name string
		// lists makes the change commit during the racing pass's first run listing, which starts after
		// the run's creation, once an earlier pass has proved the run; else it commits during the
		// racing pass's read of the run's jobs.
		lists bool
		// atMostOnce lets the pass after the racing one read the run's jobs once or not at all, so
		// long as the stored jobs follow the new settings after it; else it reads them exactly once.
		atMostOnce bool
		// asMain commits the change with main's settings statement (putSettingsAsMain).
		asMain bool
	}{
		{name: "the racing pass stores the run's jobs", atMostOnce: true},
		{name: "the racing pass never lists the run an earlier pass proved", lists: true},
		{name: "the racing pass stores the run's jobs while main's settings statement commits the change", atMostOnce: true, asMain: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			settings.ProductionJobNames, settings.ProductionApplyStepName = []string{release}, nil
			putDeliverySettings(t, ctx, pool, settings)
			github := newStoredJobsGitHub(t, 971)
			github.listByCreation()
			github.answerJobs(971, releaseAndBuildJobs()...)
			reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
			// Run 971 was created at 02:00 on 1 January, 34 hours before every pass.
			reconcile.clock = clocktest.New(time.Date(2024, 1, 2, 12, 0, 0, 0, time.UTC))
			if row.lists {
				requireJobsReadsOfPasses(t, ctx, reconcile, github, 971, "under the first settings", 1)
			}
			settings.ProductionApplyStepName = new("apply")
			var change sync.Once
			changeOnce := func() {
				change.Do(func() {
					var err error
					if row.asMain {
						err = putSettingsAsMain(ctx, pool, settings)
					} else {
						_, err = PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"})
					}
					if err != nil {
						t.Errorf("change the production apply step during the racing pass: %v", err)
					}
				})
			}
			if row.lists {
				github.beforeRunsListing(changeOnce)
			} else {
				github.beforeJobs(changeOnce)
			}

			before := github.requestsOf(971)
			reconcile.runOnce(ctx)
			racingReads := github.requestsOf(971) - before
			if row.lists && racingReads != 0 || !row.lists && racingReads == 0 {
				t.Fatalf("the racing pass read run 971's jobs %d times; the change did not land where the case puts it", racingReads)
			}
			var progressRows int
			if err := pool.QueryRow(ctx, `select count(*) from delivery_reconcile_progress where step = $1`, runsStep(DeliveryRunKindDeploy)).Scan(&progressRows); err != nil {
				t.Fatalf("read the deploy runs' progress: %v", err)
			}
			if progressRows != 1 {
				t.Fatalf("the racing pass left %d deploy-runs progress rows after the change deleted them, want the one it recorded", progressRows)
			}
			before = github.requestsOf(971)
			reconcile.runOnce(ctx)
			if got := github.requestsOf(971) - before; got > 1 || !row.atMostOnce && got != 1 {
				t.Fatalf("the pass after the racing one read run 971's jobs %d times, want once (at most once: %t)", got, row.atMostOnce)
			}
			requireStoredApply(t, ctx, pool, 971, map[string]storedApply{release: {new("apply"), new(DeliveryJobConclusionFailure)}, build: {}})
			requireJobsReadsOfPasses(t, ctx, reconcile, github, 971, "after the stored jobs follow the new settings", 0)
		})
	}
}

// A pass whose production settings a change replaces after it read them records no deploy: it
// stored its runs' jobs under the old rule, which names no apply step, so both main deploy runs
// would pass it, though run 973's apply step failed. The next pass, under the new settings, reads
// both runs' jobs again and records run 974 alone.
func TestAPassWhoseProductionSettingsWereReplacedRecordsNoDeploys(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	release := "widgets-release / widgets-release"
	github := newStoredJobsGitHub(t)
	var runs []map[string]any
	for _, deploy := range []struct {
		id    int
		apply string
	}{{973, "failure"}, {974, "success"}} {
		run := listedRun(deploy.id, 0, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z")
		run["head_branch"], run["event"] = "main", "push"
		runs = append(runs, run)
		job := listedJob(release, "2024-01-01T02:00:00Z", "2024-01-01T02:09:00Z", "success")
		job["steps"] = []map[string]any{{"name": "apply", "status": "completed", "conclusion": deploy.apply}}
		github.answerJobs(deploy.id, job)
	}
	github.list(runs...)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	settings.ProductionApplyStepName = new("apply")
	var change sync.Once
	github.beforeJobs(func() {
		change.Do(func() {
			if _, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"}); err != nil {
				t.Errorf("change the production apply step during the pass: %v", err)
			}
		})
	})

	recorded := func() []int64 {
		t.Helper()
		rows, err := pool.Query(ctx, `select run_id from deploys where source = 'delivery_run' order by run_id`)
		if err != nil {
			t.Fatalf("read the recorded deploys: %v", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("read the recorded deploys: %v", err)
		}
		return ids
	}
	reconcile.runOnce(ctx)
	if got := recorded(); len(got) != 0 {
		t.Fatalf("the pass whose production settings were replaced recorded deploys of runs %v, want none", got)
	}
	reconcile.runOnce(ctx)
	if got := recorded(); !slices.Equal(got, []int64{974}) {
		t.Fatalf("the pass under the new settings recorded deploys of runs %v, want 974 alone", got)
	}
}

// A completed run of 41 jobs whose jobs listing is not whole, its second page coming back empty or
// repeating the first page's jobs though GitHub counts the 41st, records no final-listing proof,
// so the next pass, which lists the run again, reads its jobs again. Once a pass lists every job,
// the proof stands, at the attempt the run listing names or at 0 where GitHub names none, and the
// pass after it reads none.
func TestARunWhoseJobsListingCameBackShortIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		attempt int
		paging  string
	}{
		{"its second page comes back empty, at attempt 1", 1, "empty"},
		{"its second page comes back empty, of a run GitHub names no attempt of", 0, "empty"},
		{"its second page repeats the first, at attempt 1", 1, "repeat"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			github := newStoredJobsGitHub(t)
			github.list(listedRun(980, row.attempt, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
			jobs := make([]map[string]any, 41)
			for i := range jobs {
				jobs[i] = listedJob(fmt.Sprintf("shard-%02d", i), "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success")
			}
			github.answerJobs(980, jobs...)
			github.pageJobs(980, row.paging)
			reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
			proof := func() *int {
				t.Helper()
				var attempt *int
				if err := pool.QueryRow(ctx, `select jobs_final_attempt from delivery_runs where repo = 'acme/widgets' and run_id = 980`).Scan(&attempt); err != nil {
					t.Fatalf("read run 980's proof: %v", err)
				}
				return attempt
			}
			passReads := func() int {
				t.Helper()
				before := github.requestsOf(980)
				reconcile.runOnce(ctx)
				return github.requestsOf(980) - before
			}

			if reads := passReads(); reads == 0 {
				t.Fatal("the first pass read none of run 980's jobs")
			}
			if got := proof(); got != nil {
				t.Fatalf("the listing that is not whole recorded a final-listing proof of attempt %d, want none", *got)
			}
			if reads := passReads(); reads == 0 {
				t.Fatal("the pass after the listing that is not whole read run 980's jobs 0 times, want them read again")
			}
			github.pageJobs(980, "")
			passReads()
			if got := proof(); got == nil || *got != row.attempt {
				t.Fatalf("a whole listing recorded the proof %v, want attempt %d", got, row.attempt)
			}
			if reads := passReads(); reads != 0 {
				t.Fatalf("the pass after a whole listing read run 980's jobs with %d requests, want none", reads)
			}
		})
	}
}

// releaseAndBuildJobs is a jobs listing of two jobs that both succeeded: the release job, whose
// step apply failed and step apply-v2 succeeded, and the build job, whose step apply succeeded.
func releaseAndBuildJobs() []map[string]any {
	release := listedJob("widgets-release / widgets-release", "2024-01-01T02:00:00Z", "2024-01-01T02:09:00Z", "success")
	release["steps"] = []map[string]any{
		{"name": "apply", "status": "completed", "conclusion": "failure"},
		{"name": "apply-v2", "status": "completed", "conclusion": "success"},
	}
	build := listedJob("widgets-build", "2024-01-01T02:00:00Z", "2024-01-01T02:04:00Z", "success")
	build["steps"] = []map[string]any{{"name": "apply", "status": "completed", "conclusion": "success"}}
	return []map[string]any{release, build}
}

func putDeliverySettings(t *testing.T, ctx context.Context, pool *store.Pool, settings DeliverySettings) {
	t.Helper()
	if _, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"}); err != nil {
		t.Fatalf("put delivery_settings %+v: %v", settings, err)
	}
}

// putSettingsAsMain saves settings on a connection of its own with the statement main's
// PutSettings runs, as main's release writes them beside this one during a rolling deploy: it
// deletes every progress row and touches no run.
func putSettingsAsMain(ctx context.Context, pool *store.Pool, settings DeliverySettings) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `
		with cleared as (delete from delivery_reconcile_progress)
		insert into delivery_settings (
			singleton, deploy_repo, deploy_workflow_path, production_job_names, production_apply_step_name,
			pr_checks_workflow_path, population_authors, excluded_repos,
			staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name, updated_by
		)
		values (true, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, '{"kind":"system","id":"delivery-main"}')
		on conflict (singleton) do update set
			deploy_repo = excluded.deploy_repo,
			deploy_workflow_path = excluded.deploy_workflow_path,
			production_job_names = excluded.production_job_names,
			production_apply_step_name = excluded.production_apply_step_name,
			pr_checks_workflow_path = excluded.pr_checks_workflow_path,
			population_authors = excluded.population_authors,
			excluded_repos = excluded.excluded_repos,
			staging_e2e_job_name = excluded.staging_e2e_job_name,
			staging_apply_job_name = excluded.staging_apply_job_name,
			pr_checks_rollup_job_name = excluded.pr_checks_rollup_job_name,
			last_event_at = null,
			last_reconcile_at = null,
			last_error = null,
			updated_by = excluded.updated_by,
			updated_at = now()`,
		settings.DeployRepo, settings.DeployWorkflowPath, settings.ProductionJobNames, settings.ProductionApplyStepName,
		settings.PRChecksWorkflowPath, settings.PopulationAuthors, settings.ExcludedRepos,
		settings.StagingE2EJobName, settings.StagingApplyJobName, settings.PRChecksRollupJobName)
	return err
}

// requireJobsReadsOfPasses runs one pass per count of want and fails t unless each read run's jobs
// that many times.
func requireJobsReadsOfPasses(t *testing.T, ctx context.Context, reconcile *Reconcile, github *storedJobsGitHub, run int, when string, want ...int) {
	t.Helper()
	for i, w := range want {
		before := github.requestsOf(run)
		reconcile.runOnce(ctx)
		if got := github.requestsOf(run) - before; got != w {
			t.Fatalf("pass %d %s read run %d's jobs %d times, want %d", i+1, when, run, got, w)
		}
	}
}

// storedApply is a stored job's apply step and that step's conclusion, both nil for a job that is
// not a production job or where no apply step is set.
type storedApply struct {
	step       *string
	conclusion *DeliveryJobConclusion
}

// requireStoredApply fails t unless run's stored jobs are the jobs want names, each with its apply
// step and conclusion.
func requireStoredApply(t *testing.T, ctx context.Context, pool *store.Pool, run int64, want map[string]storedApply) {
	t.Helper()
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", run)
	if err != nil {
		t.Fatalf("list run %d's stored jobs: %v", run, err)
	}
	got := make(map[string]storedApply, len(jobs))
	for _, job := range jobs {
		got[job.Name] = storedApply{job.ApplyStep, job.ApplyStepConclusion}
	}
	if !maps.EqualFunc(got, want, func(a, b storedApply) bool {
		return equalPtr(a.step, b.step) && equalPtr(a.conclusion, b.conclusion)
	}) {
		t.Fatalf("run %d's stored jobs = %+v, want the apply steps %s", run, jobs, describeStoredApply(want))
	}
}

func equalPtr[T comparable](a, b *T) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func describeStoredApply(want map[string]storedApply) string {
	names := slices.Sorted(maps.Keys(want))
	parts := make([]string, 0, len(names))
	for _, name := range names {
		step, conclusion := "none", "none"
		if w := want[name]; w.step != nil {
			step = *w.step
			if w.conclusion != nil {
				conclusion = string(*w.conclusion)
			}
		}
		parts = append(parts, fmt.Sprintf("%s: %s, %s", name, step, conclusion))
	}
	return strings.Join(parts, "; ")
}

// jobsLine is one pass's jobs line: its jobs_read and jobs_skipped.
type jobsLine struct {
	read, skipped int64
}

// requireJobsLines fails t unless the jobs lines records holds are want, one a pass, in order.
func requireJobsLines(t *testing.T, records *logtest.Recorder, want ...jobsLine) {
	t.Helper()
	var got []jobsLine
	for _, record := range records.Records() {
		if record.Message != "dispatch delivery: reconcile workflow run jobs" {
			continue
		}
		var line jobsLine
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "jobs_read":
				line.read = attr.Value.Int64()
			case "jobs_skipped":
				line.skipped = attr.Value.Int64()
			}
			return true
		})
		got = append(got, line)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the passes' jobs lines (jobs_read, jobs_skipped) = %v, want %v", got, want)
	}
}

// A run whose stored jobs were read while it ran is read again once it has completed: the stored
// listing holds an unfinished job, so it may be missing some, and the pass reads the run's jobs and
// stores them finished.
func TestARunWhoseStoredJobsWereReadWhileItRanIsReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t, 950)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	// The jobs read while the run ran: one job, not yet finished.
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: "acme/widgets", RunID: 950, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", 950),
		HeadCommitAt: *ptrTime("2024-01-01T01:55:00Z"), StartedAt: *ptrTime("2024-01-01T02:00:00Z"),
		URL: "https://github.com/acme/widgets/actions/runs/950",
	}); err != nil {
		t.Fatalf("store the running run: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 950, nil, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 950, Name: "build", StartedAt: ptrTime("2024-01-01T02:00:00Z")},
	}, ListedWhileRunning()); err != nil {
		t.Fatalf("store the jobs read while the run ran: %v", err)
	}

	reconcile.runOnce(ctx)
	if got := github.requestsOf(950); got != 1 {
		t.Fatalf("the pass read the jobs of the completed run %d times, want once: its stored jobs were read while it ran", got)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 950)
	if err != nil {
		t.Fatalf("list the stored jobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].CompletedAt == nil {
		t.Fatalf("stored jobs %+v, want the one job finished", jobs)
	}
}

// A run whose jobs the job intake listed while it ran is read again once it ends, though every job
// of that listing had finished: GitHub creates a job's dependants a moment after that job ends, so
// a listing made while the run runs may lack jobs the run has still to create. The pass stores the
// job the run created after that listing.
func TestARunWhoseJobsWereListedWhileItRanIsReadAgainOnceItEnds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	// The run as the intake stores it when it starts, and its jobs as the job intake lists them
	// once build has finished, before GitHub has created release.
	if err := UpsertRun(ctx, pool, runningDeployRun(960, 1, "2024-01-01T02:00:00Z")); err != nil {
		t.Fatalf("store the running run: %v", err)
	}
	build := listedJob("build", "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success")
	github.answerJobs(960, build)
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, github.fake.newTestClient(), fakeIntakeClock(), nil)
	jobs.read(ctx, runKey{repo: "acme/widgets", runID: 960}, Production{})
	requireStoredJob(t, ctx, pool, 960, "build", DeliveryJobConclusionSuccess, "2024-01-01T02:05:00Z")

	// The run ends, with release, which GitHub created after that listing.
	github.answerJobs(960, build, listedJob("release", "2024-01-01T02:06:00Z", "2024-01-01T02:09:00Z", "success"))
	github.list(listedRun(960, 1, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
	before := github.requestsOf(960)
	reconcile.runOnce(ctx)
	if got := github.requestsOf(960) - before; got != 1 {
		t.Fatalf("the pass read the jobs of the ended run %d times, want once: its stored jobs were listed while it ran", got)
	}
	requireStoredJob(t, ctx, pool, 960, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:09:00Z")
}

// A run re-run inside the hour the pass looks back over is read again once its new attempt ends:
// GitHub keeps a run's id and creation on a re-run, so the pass lists the run again, now of attempt
// 2, while the jobs it stored are attempt 1's. The pass stores attempt 2's jobs, and the pass after
// it reads none.
func TestARerunRunIsReadAgainOnceItsNewAttemptEnds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	// Attempt 1 ends with release failed, and a pass stores its jobs.
	github.endAttempt1WithReleaseFailed(970)
	reconcile.runOnce(ctx)
	requireStoredJob(t, ctx, pool, 970, "release", DeliveryJobConclusionFailure, "2024-01-01T02:09:00Z")

	// Attempt 2 re-runs the run and ends with release succeeded.
	github.endAttempt2WithReleaseSucceeded(970)
	before := github.requestsOf(970)
	reconcile.runOnce(ctx)
	if got := github.requestsOf(970) - before; got != 1 {
		t.Fatalf("the pass that lists attempt 2 ended read the run's jobs %d times, want once: its stored jobs are attempt 1's", got)
	}
	requireStoredJob(t, ctx, pool, 970, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")

	before = github.requestsOf(970)
	reconcile.runOnce(ctx)
	if got := github.requestsOf(970) - before; got != 0 {
		t.Fatalf("the pass after attempt 2's jobs were stored read them %d times, want none", got)
	}
}

// A re-run whose new attempt a write stored while it ran is read again once that attempt ends:
// the stored row is of attempt 2 before any pass sees attempt 2 end, and the jobs stored are still
// attempt 1's. The pass that lists attempt 2 ended stores attempt 2's jobs.
func TestARerunRunStoredWhileItRanIsReadAgainOnceItEnds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	// Attempt 1 ends with release failed, and a pass stores its jobs.
	github.endAttempt1WithReleaseFailed(980)
	reconcile.runOnce(ctx)
	requireStoredJob(t, ctx, pool, 980, "release", DeliveryJobConclusionFailure, "2024-01-01T02:09:00Z")

	// Attempt 2 runs, and a pass stores the run so.
	github.list(listedRun(980, 2, "2024-01-01T02:20:00Z", ""))
	reconcile.runOnce(ctx)

	// Attempt 2 ends with release succeeded.
	github.endAttempt2WithReleaseSucceeded(980)
	before := github.requestsOf(980)
	reconcile.runOnce(ctx)
	if got := github.requestsOf(980) - before; got != 1 {
		t.Fatalf("the pass that lists attempt 2 ended read the run's jobs %d times, want once: its stored jobs are attempt 1's", got)
	}
	requireStoredJob(t, ctx, pool, 980, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")
}

// A listing of attempt 1's jobs that lands after a re-run's start was stored marks nothing
// complete: the re-run starts while the pass reads attempt 1's jobs, and the intake stores its
// attempt 2 before the pass stores that listing, every job of it finished. The pass that lists
// attempt 2 ended reads the run's jobs and stores attempt 2's.
func TestAJobsListingOfAReplacedAttemptLeavesTheRerunToBeRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	github.endAttempt1WithReleaseFailed(990)
	var rerun sync.Once
	github.beforeJobs(func() {
		rerun.Do(func() {
			// Attempt 2 starts: GitHub lists it running, and the intake stores it so.
			github.list(listedRun(990, 2, "2024-01-01T02:20:00Z", ""))
			if err := UpsertRun(ctx, pool, runningDeployRun(990, 2, "2024-01-01T02:20:00Z")); err != nil {
				t.Errorf("store the re-run's start: %v", err)
			}
		})
	})
	reconcile.runOnce(ctx)

	// Attempt 2 ends with release succeeded.
	github.endAttempt2WithReleaseSucceeded(990)
	before := github.requestsOf(990)
	reconcile.runOnce(ctx)
	if got := github.requestsOf(990) - before; got != 1 {
		t.Fatalf("the pass that lists attempt 2 ended read the run's jobs %d times, want once: its stored jobs are attempt 1's", got)
	}
	requireStoredJob(t, ctx, pool, 990, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")
}
