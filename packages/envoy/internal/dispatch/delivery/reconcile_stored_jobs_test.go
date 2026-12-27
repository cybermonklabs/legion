package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type storedJobsGitHub struct {
	fake *fakeGitHub

	mu     sync.Mutex
	asked  map[string]int
	listed []map[string]any
	jobs   map[string][]map[string]any
	onJobs func()
	onList func()
	paging map[string]string
}

func newStoredJobsGitHub(t *testing.T, runs ...int) *storedJobsGitHub {
	t.Helper()
	g := &storedJobsGitHub{fake: newFakeGitHub(t), asked: map[string]int{}, listed: []map[string]any{}, jobs: map[string][]map[string]any{}, paging: map[string]string{}}
	for _, id := range runs {
		g.listed = append(g.listed, listedRun(id, 0, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
	}
	g.fake.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		listed, onList := g.listed, g.onList
		g.mu.Unlock()
		if onList != nil {
			onList()
		}
		runsPage(t, w, r, listed)
	})
	jobs := func(w http.ResponseWriter, r *http.Request) {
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
	}
	g.fake.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs)
	g.fake.handle("GET /repos/acme/widgets/actions/runs/{id}/attempts/{attempt}/jobs", jobs)
	return g
}

func (g *storedJobsGitHub) beforeRunsListing(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onList = f
}

func (g *storedJobsGitHub) list(runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listed = runs
}

func (g *storedJobsGitHub) answerJobs(run int, jobs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobs[strconv.Itoa(run)] = jobs
}

func (g *storedJobsGitHub) pageJobs(run int, paging string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paging[strconv.Itoa(run)] = paging
}

func (g *storedJobsGitHub) beforeJobs(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onJobs = f
}

func (g *storedJobsGitHub) requests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, asked := range g.asked {
		n += asked
	}
	return n
}

func (g *storedJobsGitHub) requestsOf(run int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[strconv.Itoa(run)]
}

const storedJobsCreated = "2024-01-01T02:00:00Z"

func backfillStoredJobsWindow(ctx context.Context, reconcile *Reconcile, production Production) error {
	since := *ptrTime(storedJobsCreated)
	return reconcile.backfillCheckWindow(ctx, "acme", "widgets", "acme/widgets", ".github/workflows/pr-checks.yml", production, since, since.Add(time.Hour), nil)
}

func requireStoredJobsBackfill(t *testing.T, ctx context.Context, reconcile *Reconcile, production Production) {
	t.Helper()
	if err := backfillStoredJobsWindow(ctx, reconcile, production); err != nil {
		t.Fatalf("backfill the stored jobs fixture window: %v", err)
	}
}

func listedRun(id, attempt int, started, ended string) map[string]any {
	run := map[string]any{
		"id": id, "head_sha": fmt.Sprintf("%040x", id), "html_url": fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
		"status": "in_progress", "conclusion": nil,
		"run_started_at": started, "created_at": storedJobsCreated, "updated_at": started,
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

func runningCheckRun(id, attempt int, started string) DeliveryRun {
	return DeliveryRun{
		Repo: "acme/widgets", RunID: int64(id), Kind: DeliveryRunKindPRChecks, HeadSHA: fmt.Sprintf("%040x", id),
		HeadCommitAt: *ptrTime("2024-01-01T01:55:00Z"), StartedAt: *ptrTime(started),
		CreatedAt: ptrTime(storedJobsCreated), URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id), RunAttempt: new(attempt),
	}
}

func listedJob(name, started, completed, conclusion string) map[string]any {
	return map[string]any{"name": name, "started_at": started, "completed_at": completed, "conclusion": conclusion}
}

func (g *storedJobsGitHub) endAttempt1WithReleaseFailed(run int) {
	g.list(listedRun(run, 1, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
	g.answerJobs(run,
		listedJob("build", "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success"),
		listedJob("release", "2024-01-01T02:05:00Z", "2024-01-01T02:09:00Z", "failure"))
}

func (g *storedJobsGitHub) endAttempt2WithReleaseSucceeded(run int) {
	g.list(listedRun(run, 2, "2024-01-01T02:20:00Z", "2024-01-01T02:30:00Z"))
	g.answerJobs(run,
		listedJob("build", "2024-01-01T02:20:00Z", "2024-01-01T02:25:00Z", "success"),
		listedJob("release", "2024-01-01T02:25:00Z", "2024-01-01T02:29:00Z", "success"))
}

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
// reads the jobs of each of three completed runs, and the next pass over the same window reads
// none of them again.
func TestAPassReadsNoJobsOfACompletedRunWhoseJobsAreStored(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t, 940, 941, 942)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())

	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requests(); got != 3 {
		t.Fatalf("the first pass read jobs %d times, want once for each of the 3 completed runs", got)
	}
	before := github.requests()
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	read := github.requests() - before
	t.Logf("jobs requests of one pass over 3 completed runs whose jobs are stored: %d", read)
	if read != 0 {
		t.Fatalf("the pass after the jobs were stored read jobs %d times, want none", read)
	}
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
		asMain                bool
		want                  map[string]storedApply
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

			requireJobsReadsOfPasses(t, ctx, reconcile, settings.Production(), github, 970, "under the first settings", 1, 0)
			settings.ProductionJobNames, settings.ProductionApplyStepName = row.afterJobs, row.afterStep
			if row.asMain {
				if err := putSettingsAsMain(ctx, pool, settings); err != nil {
					t.Fatalf("save the settings with main's statement: %v", err)
				}
			} else {
				putDeliverySettings(t, ctx, pool, settings)
			}
			requireJobsReadsOfPasses(t, ctx, reconcile, settings.Production(), github, 970, "after the production settings were saved", row.afterReads, 0)
			requireStoredApply(t, ctx, pool, 970, row.want)
		})
	}
}

// A history window that read the production settings before a change commits stores the run's
// jobs under the old rule whatever it reads after the change, and still records the window
// imported. The run that window read the jobs of, or the run an earlier import proved and that
// window never listed, then holds job rows the new rule does not give, so the next listing of the
// run, here an import of its creation window under the new settings, reads its jobs once and leaves
// each stored job holding the apply step the new settings give, and the listing after it reads none
// of its jobs. The change may commit through this release's PutSettings or main's settings
// statement.
func TestJobsAPassStoredUnderReplacedSettingsAreReadAgain(t *testing.T) {
	t.Parallel()
	release, build := "widgets-release / widgets-release", "widgets-build"
	for _, row := range []struct {
		name   string
		lists  bool
		asMain bool
	}{
		{name: "the racing pass stores the run's jobs"},
		{name: "the racing pass never lists the run an earlier pass proved", lists: true},
		{name: "the racing pass stores the run's jobs while main's settings statement commits the change", asMain: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			settings.ProductionJobNames, settings.ProductionApplyStepName = []string{release}, nil
			putDeliverySettings(t, ctx, pool, settings)
			github := newStoredJobsGitHub(t, 971)
			github.answerJobs(971, releaseAndBuildJobs()...)
			reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
			previous := settings
			since := *ptrTime(storedJobsCreated)
			if row.lists {
				requireJobsReadsOfPasses(t, ctx, reconcile, previous.Production(), github, 971, "under the first settings", 1)
				since = since.Add(time.Hour)
			}
			until := since.Add(time.Hour)
			if _, err := pool.Exec(ctx, `update delivery_check_history set starts_at = $2, through = $2, ends_at = $3 where repo = $1 and automatic`,
				deliveryRepo, since, until); err != nil {
				t.Fatalf("queue the racing window: %v", err)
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
			if err := reconcile.backfillChecksRuns(ctx, "acme", "widgets", previous, until); err != nil {
				t.Fatalf("backfill the racing window: %v", err)
			}
			racingReads := github.requestsOf(971) - before
			if row.lists && racingReads != 0 || !row.lists && racingReads == 0 {
				t.Fatalf("the racing pass read run 971's jobs %d times; the change did not land where the case puts it", racingReads)
			}
			current, err := GetSettings(ctx, pool)
			if err != nil {
				t.Fatalf("read settings after the racing pass: %v", err)
			}
			if !equalPtr(current.ProductionApplyStepName, settings.ProductionApplyStepName) {
				t.Fatalf("the racing pass left the apply step %v, want %q", current.ProductionApplyStepName, *settings.ProductionApplyStepName)
			}
			start, end, through, automatic := checkHistoryBounds(t, pool)
			if !start.Equal(since) || !end.Equal(until) || !through.Equal(until) || !automatic {
				t.Fatalf("the racing window left the range %v to %v through %v, automatic %t; want the range %v to %v, automatic, imported", start, end, through, automatic, since, until)
			}
			requireStoredApply(t, ctx, pool, 971, map[string]storedApply{release: {}, build: {}})

			requireJobsReadsOfPasses(t, ctx, reconcile, current.Production(), github, 971, "after the racing pass", 1)
			requireStoredApply(t, ctx, pool, 971, map[string]storedApply{release: {new("apply"), new(DeliveryJobConclusionFailure)}, build: {}})
			requireJobsReadsOfPasses(t, ctx, reconcile, current.Production(), github, 971, "after the stored jobs follow the new settings", 0)
		})
	}
}

// A pass whose production settings a change replaces after it read them records no deploy: it
// stored its runs' jobs under the old rule, which names no apply step, so both main deploy runs
// would pass it, though run 973's apply step failed. The change commits at the pass's first runs
// listing, the history import of the range the first save queued. The next pass, under the new
// settings, reads both runs' jobs again and records run 974 alone.
func TestAPassWhoseProductionSettingsWereReplacedRecordsNoDeploys(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	release := "widgets-release / widgets-release"
	github := newStoredJobsGitHub(t)
	broker, client := events.NewBroker(), github.fake.newTestClient()
	reconcile := NewReconcile(pool, client, broker, NewAttributor())
	for _, deploy := range []struct {
		id    int
		apply string
	}{{973, "failure"}, {974, "success"}} {
		run := listedRun(deploy.id, 0, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z")
		run["head_branch"], run["event"] = "main", "push"
		github.fake.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d", deploy.id), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, run)
		})
		job := listedJob(release, "2024-01-01T02:00:00Z", "2024-01-01T02:09:00Z", "success")
		job["id"], job["run_attempt"] = deploy.id*10+1, 1
		job["steps"] = []map[string]any{{"name": "apply", "status": "completed", "conclusion": deploy.apply}}
		github.answerJobs(deploy.id, job)
	}
	storeDeployRuns := func(settings DeliverySettings) {
		t.Helper()
		for _, id := range []string{"973", "974"} {
			payload := map[string]string{"kind": "workflow", "action": "completed", "run_id": id}
			if stored, err := storeDeployDelivery(ctx, fakeIntakeClock(), pool, client, settings, payload); err != nil || !stored {
				t.Fatalf("store deploy run %s: stored=%t, %v", id, stored, err)
			}
		}
	}
	storeDeployRuns(settings)
	settings.ProductionApplyStepName = new("apply")
	var change sync.Once
	github.beforeRunsListing(func() {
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
	storeDeployRuns(settings)
	reconcile.runOnce(ctx)
	if got := recorded(); !slices.Equal(got, []int64{974}) {
		t.Fatalf("the pass under the new settings recorded deploys of runs %v, want 974 alone", got)
	}
}

// A completed run of 41 jobs whose jobs listing is not whole, its second page coming back empty or
// repeating the first page's jobs though GitHub counts the 41st, records no final-listing proof, so
// the next import of the run's window, which lists the run again, reads its jobs again. A listing
// of the run's attempt that is not whole fails the window and stores no job; the listing of the
// latest attempt, which the import reads for a run GitHub names no attempt of, is stored as it
// stands and fails nothing. Once a pass lists every job, the 41 jobs and the proof stand, at the
// attempt the run listing names or at 0 where GitHub names none, and the pass after it reads none.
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
			settings := seedDeliverySettings(t, ctx, pool)
			github := newStoredJobsGitHub(t)
			github.list(listedRun(980, row.attempt, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
			jobs := make([]map[string]any, 41)
			for i := range jobs {
				jobs[i] = listedJob(fmt.Sprintf("shard-%02d", i), "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success")
			}
			github.answerJobs(980, jobs...)
			github.pageJobs(980, row.paging)
			reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
			stored := func() (int, *int) {
				t.Helper()
				var attempt *int
				if err := pool.QueryRow(ctx, `select jobs_final_attempt from delivery_runs where repo = 'acme/widgets' and run_id = 980`).Scan(&attempt); err != nil {
					t.Fatalf("read run 980's proof: %v", err)
				}
				jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 980)
				if err != nil {
					t.Fatalf("read run 980's stored jobs: %v", err)
				}
				return len(jobs), attempt
			}
			pass := func() (int, error) {
				t.Helper()
				before := github.requestsOf(980)
				err := backfillStoredJobsWindow(ctx, reconcile, settings.Production())
				return github.requestsOf(980) - before, err
			}

			for i := range 2 {
				reads, err := pass()
				if row.attempt == 0 {
					if reads == 0 || err != nil {
						t.Fatalf("pass %d over the latest attempt's listing that is not whole read run 980's jobs %d times and returned %v, want them read and no error", i+1, reads, err)
					}
					if _, proof := stored(); proof != nil {
						t.Fatalf("pass %d over the latest attempt's listing that is not whole recorded the proof %s, want none", i+1, describeAttempt(proof))
					}
					continue
				}
				if reads == 0 || err == nil {
					t.Fatalf("pass %d over the attempt's listing that is not whole read run 980's jobs %d times and returned %v, want them read and the window failed", i+1, reads, err)
				}
				if jobs, proof := stored(); jobs != 0 || proof != nil {
					t.Fatalf("pass %d over the attempt's listing that is not whole stored %d jobs and the proof %s, want nothing stored", i+1, jobs, describeAttempt(proof))
				}
			}
			github.pageJobs(980, "")
			if _, err := pass(); err != nil {
				t.Fatalf("the pass over a whole listing: %v", err)
			}
			if jobs, proof := stored(); jobs != 41 || proof == nil || *proof != row.attempt {
				t.Fatalf("a whole listing stored %d jobs and the proof %v, want 41 and attempt %d", jobs, describeAttempt(proof), row.attempt)
			}
			if reads, err := pass(); reads != 0 || err != nil {
				t.Fatalf("the pass after a whole listing read run 980's jobs with %d requests and returned %v, want none and no error", reads, err)
			}
		})
	}
}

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

func requireJobsReadsOfPasses(t *testing.T, ctx context.Context, reconcile *Reconcile, production Production, github *storedJobsGitHub, run int, when string, want ...int) {
	t.Helper()
	for i, w := range want {
		before := github.requestsOf(run)
		requireStoredJobsBackfill(t, ctx, reconcile, production)
		if got := github.requestsOf(run) - before; got != w {
			t.Fatalf("pass %d %s read run %d's jobs %d times, want %d", i+1, when, run, got, w)
		}
	}
}

type storedApply struct {
	step       *string
	conclusion *DeliveryJobConclusion
}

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

// A run whose stored jobs were read while it ran is read again once it has completed: the stored
// listing holds an unfinished job, so it may be missing some, and the pass reads the run's jobs and
// stores them finished.
func TestARunWhoseStoredJobsWereReadWhileItRanIsReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t, 950)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: "acme/widgets", RunID: 950, Kind: DeliveryRunKindPRChecks, HeadSHA: fmt.Sprintf("%040x", 950),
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

	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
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
	settings := seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := UpsertRun(ctx, pool, runningCheckRun(960, 1, "2024-01-01T02:00:00Z")); err != nil {
		t.Fatalf("store the running run: %v", err)
	}
	build := listedJob("build", "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success")
	github.answerJobs(960, build)
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, github.fake.newTestClient(), fakeIntakeClock(), &SettingsCache{})
	jobs.read(ctx, runKey{repo: "acme/widgets", runID: 960})
	requireStoredJob(t, ctx, pool, 960, "build", DeliveryJobConclusionSuccess, "2024-01-01T02:05:00Z")

	github.answerJobs(960, build, listedJob("release", "2024-01-01T02:06:00Z", "2024-01-01T02:09:00Z", "success"))
	github.list(listedRun(960, 1, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
	before := github.requestsOf(960)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(960) - before; got != 1 {
		t.Fatalf("the pass read the jobs of the ended run %d times, want once: its stored jobs were listed while it ran", got)
	}
	requireStoredJob(t, ctx, pool, 960, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:09:00Z")
}

// A re-run is read again once its new attempt ends: GitHub keeps a run's ID and creation time on a
// re-run, so an import of the run's creation window lists the run again, now of attempt 2, while
// the jobs stored are attempt 1's. That import stores attempt 2's jobs, and the import after it
// reads none.
func TestARerunRunIsReadAgainOnceItsNewAttemptEnds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	github.endAttempt1WithReleaseFailed(970)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	requireStoredJob(t, ctx, pool, 970, "release", DeliveryJobConclusionFailure, "2024-01-01T02:09:00Z")

	github.endAttempt2WithReleaseSucceeded(970)
	before := github.requestsOf(970)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(970) - before; got != 1 {
		t.Fatalf("the pass that lists attempt 2 ended read the run's jobs %d times, want once: its stored jobs are attempt 1's", got)
	}
	requireStoredJob(t, ctx, pool, 970, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")

	before = github.requestsOf(970)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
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
	settings := seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	github.endAttempt1WithReleaseFailed(980)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	requireStoredJob(t, ctx, pool, 980, "release", DeliveryJobConclusionFailure, "2024-01-01T02:09:00Z")

	github.list(listedRun(980, 2, "2024-01-01T02:20:00Z", ""))
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())

	github.endAttempt2WithReleaseSucceeded(980)
	before := github.requestsOf(980)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(980) - before; got != 1 {
		t.Fatalf("the pass that lists attempt 2 ended read the run's jobs %d times, want once: its stored jobs are attempt 1's", got)
	}
	requireStoredJob(t, ctx, pool, 980, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")
}

// A listing of attempt 1's jobs that lands after a re-run's start was stored marks nothing
// complete and fails nothing: the re-run starts while the pass reads attempt 1's jobs, and the
// intake stores its attempt 2 before the pass stores that listing, every job of it finished. The
// pass that lists attempt 2 ended reads the run's jobs and stores attempt 2's.
func TestAJobsListingOfAReplacedAttemptLeavesTheRerunToBeRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	github.endAttempt1WithReleaseFailed(990)
	var rerun sync.Once
	github.beforeJobs(func() {
		rerun.Do(func() {
			github.list(listedRun(990, 2, "2024-01-01T02:20:00Z", ""))
			if err := UpsertRun(ctx, pool, runningCheckRun(990, 2, "2024-01-01T02:20:00Z")); err != nil {
				t.Errorf("store the re-run's start: %v", err)
			}
		})
	})
	if err := backfillStoredJobsWindow(ctx, reconcile, settings.Production()); err != nil {
		t.Fatalf("attempt 1's late jobs read returned %v, want no error: a newer attempt overtook it", err)
	}

	github.endAttempt2WithReleaseSucceeded(990)
	before := github.requestsOf(990)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(990) - before; got != 1 {
		t.Fatalf("the pass that lists attempt 2 ended read the run's jobs %d times, want once: its stored jobs are attempt 1's", got)
	}
	requireStoredJob(t, ctx, pool, 990, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")
}
