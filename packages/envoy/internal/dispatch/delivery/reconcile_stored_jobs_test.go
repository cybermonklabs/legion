package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// storedJobsGitHub answers a deploy workflow whose run listing holds runs, and the jobs listing of
// each run, counting the jobs requests each run is read with. A run's jobs listing holds one
// finished job until answerJobs gives it others.
type storedJobsGitHub struct {
	fake *fakeGitHub

	mu     sync.Mutex
	asked  map[string]int
	listed []map[string]any
	jobs   map[string][]map[string]any
	onJobs func()
}

// newStoredJobsGitHub lists each of runs completed, of no attempt, until list lists others.
func newStoredJobsGitHub(t *testing.T, runs ...int) *storedJobsGitHub {
	t.Helper()
	g := &storedJobsGitHub{fake: newFakeGitHub(t), asked: map[string]int{}, listed: []map[string]any{}, jobs: map[string][]map[string]any{}}
	g.fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	for _, id := range runs {
		g.listed = append(g.listed, listedRun(id, 0, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
	}
	g.fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		listed := g.listed
		g.mu.Unlock()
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
		onJobs := g.onJobs
		g.mu.Unlock()
		if onJobs != nil {
			onJobs()
		}
		if !answered {
			jobs = []map[string]any{listedJob("build", "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success")}
		}
		mustEncode(t, w, map[string]any{"total_count": len(jobs), "jobs": jobs})
	})
	return g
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
