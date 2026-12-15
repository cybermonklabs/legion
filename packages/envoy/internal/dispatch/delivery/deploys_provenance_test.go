package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// provenanceRig writes GitHub's answers for deploy runs of acme/widgets as this release's intake
// stores them, each job with its GitHub id, and reads the deploys RecordProductionDeploys makes.
type provenanceRig struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	settings DeliverySettings
	created  time.Time
}

// newProvenanceRig saves settings that name names as the production jobs.
func newProvenanceRig(t *testing.T, ctx context.Context, pool *store.Pool, created time.Time, names ...string) provenanceRig {
	t.Helper()
	settings, err := PutSettings(ctx, pool, DeliverySettings{
		DeployRepo:           "acme/widgets",
		DeployWorkflowPath:   ".github/workflows/deploy.yml",
		ProductionJobNames:   names,
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors:    []string{"octocat"},
		ExcludedRepos:        []string{},
	}, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	return provenanceRig{t: t, ctx: ctx, pool: pool, settings: settings, created: created}
}

func (r provenanceRig) at(minutes int) time.Time {
	return r.created.Add(time.Duration(minutes) * time.Minute)
}

func (r provenanceRig) done(minutes int) *time.Time { return new(r.at(minutes)) }

// answer stores GitHub's answer for run id at commit id: attempt with status, run_started_at
// started, and its end at done where status is completed.
func (r provenanceRig) answer(id int64, attempt int, status string, started time.Time, done *time.Time) {
	r.t.Helper()
	conclusion, updated := "null", started
	if done != nil {
		conclusion, updated = `"success"`, *done
	}
	var item workflowRunItem
	if err := json.Unmarshal(fmt.Appendf(nil, `{"id":%d,"run_attempt":%d,"head_sha":"%040d","head_branch":"main","event":"push",
		"html_url":"https://github.com/acme/widgets/actions/runs/%d","status":%q,"conclusion":%s,"created_at":%q,"run_started_at":%q,"updated_at":%q}`,
		id, attempt, id, id, status, conclusion, r.created.Format(time.RFC3339), started.Format(time.RFC3339), updated.Format(time.RFC3339)), &item); err != nil {
		r.t.Fatal(err)
	}
	if err := UpsertRun(r.ctx, r.pool, StoredRun("acme/widgets", DeliveryRunKindDeploy, fetchedRunFromItem(item))); err != nil {
		r.t.Fatalf("store attempt %d of run %d: %v", attempt, id, err)
	}
}

// githubJob is one job of a GitHub jobs listing: GitHub's id, its name, started at started and
// finished with conclusion at done, or running where done is nil. attempt is the run_attempt
// GitHub names on it, the listing's where it is zero.
type githubJob struct {
	id         int64
	attempt    int
	name       string
	started    time.Time
	done       *time.Time
	conclusion string
}

// listingBody is GitHub's jobs listing of attempt of run id, at commit id, holding jobs.
func listingBody(t *testing.T, id int64, attempt int, jobs ...githubJob) []byte {
	t.Helper()
	items := make([]map[string]any, len(jobs))
	for i, job := range jobs {
		item := map[string]any{"id": job.id, "name": job.name, "run_attempt": cmp.Or(job.attempt, attempt), "head_sha": fmt.Sprintf("%040d", id),
			"status": "in_progress", "conclusion": nil, "started_at": job.started.Format(time.RFC3339), "completed_at": nil, "steps": []any{}}
		if job.done != nil {
			item["status"], item["conclusion"], item["completed_at"] = "completed", job.conclusion, job.done.Format(time.RFC3339)
		}
		items[i] = item
	}
	body, err := json.Marshal(map[string]any{"total_count": len(jobs), "jobs": items})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// listing stores GitHub's jobs listing of attempt of run id as the intake stores it.
func (r provenanceRig) listing(id int64, attempt int, jobs ...githubJob) {
	r.t.Helper()
	fetched, _, err := DecodeJobsPage(listingBody(r.t, id, attempt, jobs...))
	if err != nil {
		r.t.Fatal(err)
	}
	rows := RunJobs("acme/widgets", id, fetched, r.settings.Production())
	if err := UpsertRunJobs(r.ctx, r.pool, "acme/widgets", id, rows, JobsComplete(rows)); err != nil {
		r.t.Fatalf("store attempt %d's listing of run %d: %v", attempt, id, err)
	}
}

// record runs RecordProductionDeploys and answers how many deploys it wrote.
func (r provenanceRig) record() int {
	r.t.Helper()
	written, err := RecordProductionDeploys(r.ctx, r.pool, r.settings)
	if err != nil {
		r.t.Fatalf("record production deploys: %v", err)
	}
	return written
}

// requireDeploy requires run id's deploy to name attempt, commit id, the completion done, the
// deployed_at deployed, and to owe its deploy.recorded events where owes is set.
func (r provenanceRig) requireDeploy(when string, id int64, attempt int, done, deployed time.Time, owes bool) {
	r.t.Helper()
	var got *int
	var commit string
	var completed, at time.Time
	var owing bool
	if err := r.pool.QueryRow(r.ctx, `select run_attempt, commit_sha, run_completed_at, deployed_at, fanned_out_at is null from deploys
		where source = 'delivery_run' and run_id = $1`, id).Scan(&got, &commit, &completed, &at, &owing); err != nil {
		r.t.Fatalf("%s: read the deploy of run %d: %v", when, id, err)
	}
	if got == nil || *got != attempt || commit != fmt.Sprintf("%040d", id) || !completed.Equal(done) || !at.Equal(deployed) || owing != owes {
		r.t.Fatalf("%s: run %d's deploy names attempt %s, commit %s, completion %s, deployed_at %s, owing events %v; want attempt %d, commit %040d, completion %s, deployed_at %s, owing %v",
			when, id, deployAttemptText(got), commit, completed, at, owing, attempt, id, done, deployed, owes)
	}
}

// announced marks every deploy's deploy.recorded events appended, as the fan-out worker does once it
// has announced them.
func (r provenanceRig) announced() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `update deploys set fanned_out_at = now(), fan_out_cursor = null where fanned_out_at is null`); err != nil {
		r.t.Fatal(err)
	}
}

// previousRun is a deploy run of acme/widgets at commit id as the release before the deploy
// provenance tables stores GitHub's answer for it: attempt, started at started, created at created,
// and completed with success at done where done is set.
func previousRun(id int64, attempt int, created, started time.Time, done *time.Time) DeliveryRun {
	run := DeliveryRun{
		Repo: "acme/widgets", RunID: id, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040d", id), HeadCommitAt: created,
		StartedAt: started, CreatedAt: &created, URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
		HeadBranch: new("main"), Event: new("push"), RunAttempt: &attempt,
	}
	if done != nil {
		run.CompletedAt, run.Conclusion = done, new(DeliveryRunConclusionSuccess)
	}
	return run
}

// previousJob is a job as the release before the deploy provenance tables lists it: started at
// started, and finished with conclusion at done, or running where done is nil.
func previousJob(id int64, name string, started time.Time, done *time.Time, conclusion DeliveryJobConclusion) DeliveryRunJob {
	job := DeliveryRunJob{Repo: "acme/widgets", RunID: id, Name: name, StartedAt: &started, CompletedAt: done}
	if done != nil {
		job.Conclusion = &conclusion
	}
	return job
}

// TestAQueuedAttemptsBorrowedStartFromBeforeTheUpgradeNamesNoAttempt: the release before stored run
// 100's queued attempt 2 with attempt 1's run_started_at, which is after the run's creation, while
// its deploy still names attempt 1. After the upgrade a listing of attempt 2 names the production
// job attempt 2 kept from attempt 1. The deploy keeps attempt 1 and its completion, and owes no
// deploy.recorded event: a queued answer names no start of the attempt it is of.
func TestAQueuedAttemptsBorrowedStartFromBeforeTheUpgradeNamesNoAttempt(t *testing.T) {
	t.Parallel()
	database := storetest.OpenBeforeDeliveryProvenance(t)
	ctx := t.Context()
	r := newProvenanceRig(t, ctx, database.Pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), "widgets-release / widgets-release")
	previous := previousRelease{t: t, ctx: ctx, pool: database.Pool}
	production := r.settings.ProductionJobNames[0]

	previous.run(previousRun(100, 1, r.created, r.at(1), r.done(10)))
	previous.jobs("acme/widgets", 100, []DeliveryRunJob{previousJob(100, production, r.at(2), r.done(5), DeliveryJobConclusionSuccess)})
	if written := previous.deploys(r.settings); written != 1 {
		t.Fatalf("the previous release recorded %d deploys, want run 100's", written)
	}
	previous.run(previousRun(100, 2, r.created, r.at(1), nil))
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	r.listing(100, 2, githubJob{id: 1002, name: production, started: r.at(2), done: r.done(5), conclusion: "success"})
	r.record()
	r.requireDeploy("after a listing of the queued attempt", 100, 1, r.at(5), r.at(5), false)
}

// TestAReRunThatFinishesAfterTheUpgradeMovesTheDeployOnce: run 100's attempt 1 deployed from us
// before the upgrade, and its re-run's jobs were still running when the upgrade ran. Once this
// release reads the re-run's production jobs pass, after the upgrade, the deploy moves to attempt 2,
// at the completion of the first of them, once. In one sequence attempt 1 skipped eu, so the
// release before stored attempt 2's running eu in its place before the upgrade; in the other the
// re-run kept us from attempt 1, and lists it in the same statement as eu.
func TestAReRunThatFinishesAfterTheUpgradeMovesTheDeployOnce(t *testing.T) {
	t.Parallel()
	const us, eu = "widgets-release / us", "widgets-release / eu"
	for _, test := range []struct {
		name string
		// before writes, as the release before, attempt 1's jobs and its deploy, and attempt 2's
		// while its jobs run; after lists attempt 2 once eu passed at 12:25.
		before func(r provenanceRig, previous previousRelease)
		after  func(r provenanceRig)
	}{
		{"the re-run ran the job attempt 1 skipped", func(r provenanceRig, previous previousRelease) {
			previous.jobs("acme/widgets", 100, []DeliveryRunJob{
				previousJob(100, us, r.at(2), r.done(5), DeliveryJobConclusionSuccess),
				{Repo: "acme/widgets", RunID: 100, Name: eu, Conclusion: new(DeliveryJobConclusionSkipped)},
			})
			if written := previous.deploys(r.settings); written != 1 {
				r.t.Fatalf("the previous release recorded %d deploys, want run 100's", written)
			}
			previous.run(previousRun(100, 2, r.created, r.at(20), nil))
			previous.jobs("acme/widgets", 100, []DeliveryRunJob{previousJob(100, us, r.at(22), nil, ""), previousJob(100, eu, r.at(21), nil, "")})
		}, func(r provenanceRig) {
			r.listing(100, 2,
				githubJob{id: 2001, name: us, started: r.at(22), done: r.done(26), conclusion: "success"},
				githubJob{id: 2002, name: eu, started: r.at(21), done: r.done(25), conclusion: "success"})
		}},
		{"the re-run kept a job of attempt 1 and lists it with the new job", func(r provenanceRig, previous previousRelease) {
			previous.jobs("acme/widgets", 100, []DeliveryRunJob{
				previousJob(100, us, r.at(2), r.done(5), DeliveryJobConclusionSuccess),
				previousJob(100, eu, r.at(2), r.done(6), DeliveryJobConclusionFailure),
			})
			if written := previous.deploys(r.settings); written != 1 {
				r.t.Fatalf("the previous release recorded %d deploys, want run 100's", written)
			}
			previous.run(previousRun(100, 2, r.created, r.at(20), nil))
			previous.jobs("acme/widgets", 100, []DeliveryRunJob{
				previousJob(100, us, r.at(2), r.done(5), DeliveryJobConclusionSuccess),
				previousJob(100, eu, r.at(21), nil, ""),
			})
		}, func(r provenanceRig) {
			r.listing(100, 2,
				githubJob{id: 2001, name: us, started: r.at(2), done: r.done(5), conclusion: "success"},
				githubJob{id: 2002, name: eu, started: r.at(21), done: r.done(25), conclusion: "success"})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.OpenBeforeDeliveryProvenance(t)
			ctx := t.Context()
			r := newProvenanceRig(t, ctx, database.Pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), us, eu)
			previous := previousRelease{t: t, ctx: ctx, pool: database.Pool}
			previous.run(previousRun(100, 1, r.created, r.at(1), r.done(10)))
			test.before(r, previous)
			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("migrate: %v", err)
			}

			r.answer(100, 2, "completed", r.at(20), r.done(30))
			test.after(r)
			if written := r.record(); written != 1 {
				t.Fatalf("the first pass after attempt 2's production job passed wrote %d deploys, want run 100's move", written)
			}
			r.requireDeploy("after the re-run's production job passed", 100, 2, r.at(25), r.at(5), false)
			if written := r.record(); written != 0 {
				t.Fatalf("the next pass wrote %d deploys, want none", written)
			}
			r.requireDeploy("after the next pass", 100, 2, r.at(25), r.at(5), false)
		})
	}
}

// TestThePreviousReleasesDeployWriteIsNeitherRewoundNorOwedAgain: this release records run 100's
// attempt 1, and a newer build, run 200, deploys. While the release rolls, the release before
// stores run 100's re-run, whose production job passes, moves the deploy to attempt 2, which owes
// its deploy.recorded events, and the fan-out announces them. This release's next pass, before it
// has read attempt 2 itself and after, keeps the deploy on attempt 2 and that job's completion and
// owes no event again.
func TestThePreviousReleasesDeployWriteIsNeitherRewoundNorOwedAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	r := newProvenanceRig(t, ctx, pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), "widgets-release / widgets-release")
	previous := previousRelease{t: t, ctx: ctx, pool: pool}
	production := r.settings.ProductionJobNames[0]

	r.answer(100, 1, "completed", r.at(1), r.done(10))
	r.listing(100, 1, githubJob{id: 1001, name: production, started: r.at(2), done: r.done(5), conclusion: "success"})
	r.answer(200, 1, "completed", r.at(40), r.done(50))
	r.listing(200, 1, githubJob{id: 3001, name: production, started: r.at(41), done: r.done(45), conclusion: "success"})
	if written := r.record(); written != 2 {
		t.Fatalf("this release recorded %d deploys, want runs 100 and 200", written)
	}

	previous.run(previousRun(100, 2, r.created, r.at(60), r.done(70)))
	previous.jobs("acme/widgets", 100, []DeliveryRunJob{previousJob(100, production, r.at(61), r.done(65), DeliveryJobConclusionSuccess)})
	if written := previous.deploys(r.settings); written != 1 {
		t.Fatalf("the previous release recorded %d deploys, want run 100's move", written)
	}
	r.requireDeploy("after the previous release moved it", 100, 2, r.at(65), r.at(65), true)
	r.announced()

	r.record()
	r.requireDeploy("after this release's pass before it read attempt 2", 100, 2, r.at(65), r.at(65), false)
	r.answer(100, 2, "completed", r.at(60), r.done(70))
	r.listing(100, 2, githubJob{id: 1002, name: production, started: r.at(61), done: r.done(65), conclusion: "success"})
	r.record()
	r.requireDeploy("after this release read attempt 2", 100, 2, r.at(65), r.at(65), false)
	if written := r.record(); written != 0 {
		t.Fatalf("the pass after this release read attempt 2 wrote %d deploys, want none", written)
	}
}

// TestAPassingJobThePreviousReleaseStoredIsRecoveredByItsOwnReads: run 100 was created a month ago,
// every runs backfill has finished, and the reconcile pass's run listing reaches it no more. This
// release recorded its attempt 1. While the release rolls, the release before stores the re-run's
// attempt 2 and its passing production job, and loses its deploy pass and every later delivery.
// This release's next reconcile pass reads, for run 100 alone, the listing of its jobs of every
// attempt and attempt 2's start, and moves the deploy to attempt 2; the pass after it reads nothing
// more.
func TestAPassingJobThePreviousReleaseStoredIsRecoveredByItsOwnReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	finished := time.Now().UTC()
	r := newProvenanceRig(t, ctx, pool, finished.Add(-30*24*time.Hour).Truncate(time.Minute), "widgets-release / widgets-release")
	for _, backfill := range []struct{ step, path string }{
		{backfillStep(DeliveryRunKindDeploy), ".github/workflows/deploy.yml"},
		{backfillStep(DeliveryRunKindPRChecks), ".github/workflows/pr-checks.yml"},
		{createdAtBackfillStep, ".github/workflows/deploy.yml"},
	} {
		if err := StartBackfillProgress(ctx, pool, backfill.step, runsProgressScope("acme/widgets", backfill.path), finished, finished); err != nil {
			t.Fatalf("finish the %s backfill: %v", backfill.step, err)
		}
	}
	previous := previousRelease{t: t, ctx: ctx, pool: pool}
	production := r.settings.ProductionJobNames[0]
	r.answer(100, 1, "completed", r.at(1), r.done(10))
	attempt1 := githubJob{id: 1001, name: production, started: r.at(2), done: r.done(5), conclusion: "success"}
	r.listing(100, 1, attempt1)
	if written := r.record(); written != 1 {
		t.Fatalf("this release recorded %d deploys, want run 100's", written)
	}

	rerun := finished.Truncate(time.Minute).Add(-time.Hour)
	at := func(minutes int) time.Time { return rerun.Add(time.Duration(minutes) * time.Minute) }
	previous.run(previousRun(100, 2, r.created, rerun, new(at(30))))
	previous.jobs("acme/widgets", 100, []DeliveryRunJob{previousJob(100, production, at(1), new(at(10)), DeliveryJobConclusionSuccess)})

	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	noRuns(t, fake)
	var mu sync.Mutex
	var reads []string
	read := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reads = append(reads, r.URL.Path+"?"+r.URL.RawQuery)
	}
	fake.handle("GET /repos/acme/widgets/actions/runs/100/", func(w http.ResponseWriter, request *http.Request) {
		read(request)
		switch request.URL.Path {
		case "/repos/acme/widgets/actions/runs/100/jobs":
			_, _ = w.Write(listingBody(t, 100, 1, attempt1,
				githubJob{id: 2001, attempt: 2, name: production, started: at(1), done: new(at(10)), conclusion: "success"}))
		case "/repos/acme/widgets/actions/runs/100/attempts/2":
			mustEncode(t, w, map[string]any{"id": 100, "run_attempt": 2, "head_sha": fmt.Sprintf("%040d", 100), "head_branch": "main",
				"event": "push", "html_url": "https://github.com/acme/widgets/actions/runs/100", "status": "completed",
				"conclusion": "success", "created_at": r.created.Format(time.RFC3339), "run_started_at": rerun.Format(time.RFC3339),
				"updated_at": at(30).Format(time.RFC3339)})
		default:
			http.NotFound(w, request)
		}
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)
	r.requireDeploy("after the pass", 100, 2, at(10), r.at(5), false)
	mu.Lock()
	recovered := append([]string(nil), reads...)
	reads = nil
	mu.Unlock()
	t.Logf("the pass read %d times for run 100: %s", len(recovered), strings.Join(recovered, ", "))
	listings, starts := 0, 0
	for _, path := range recovered {
		switch {
		case strings.HasPrefix(path, "/repos/acme/widgets/actions/runs/100/jobs?") && strings.Contains(path, "filter=all"):
			listings++
		case strings.HasPrefix(path, "/repos/acme/widgets/actions/runs/100/attempts/2?"):
			starts++
		default:
			t.Errorf("the pass read %s, which is no read of run 100's jobs of every attempt or of attempt 2's start", path)
		}
	}
	if listings != 1 || starts != 1 {
		t.Errorf("the pass read run 100's jobs of every attempt %d times and attempt 2's start %d times, want each once", listings, starts)
	}

	reconcile.runOnce(ctx)
	mu.Lock()
	again := append([]string(nil), reads...)
	mu.Unlock()
	if len(again) != 0 {
		t.Errorf("the pass after it read %s for run 100, want nothing", strings.Join(again, ", "))
	}
	r.requireDeploy("after the next pass", 100, 2, at(10), r.at(5), false)
}

// TestTheDeploysJobLeavingTheRuleMovesItToNoEarlierAttempt: the settings name production jobs A
// and B. Run 100's attempt 1 deploys from A, and its re-run of the failed jobs passes B in attempt
// 2, keeping A, so the deploy moves to B. A newer build deploys, and B then leaves the rule. The
// deploy stays on attempt 2 and B's completion and owes no deploy.recorded event: A's attempt 1
// already deployed the build.
func TestTheDeploysJobLeavingTheRuleMovesItToNoEarlierAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const a, b = "widgets-release / a", "widgets-release / b"
	r := newProvenanceRig(t, ctx, pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), a, b)

	r.answer(100, 1, "completed", r.at(1), r.done(10))
	r.listing(100, 1,
		githubJob{id: 1001, name: a, started: r.at(2), done: r.done(5), conclusion: "success"},
		githubJob{id: 1002, name: b, started: r.at(2), done: r.done(6), conclusion: "failure"})
	if written := r.record(); written != 1 {
		t.Fatalf("recorded %d deploys, want run 100's", written)
	}
	r.answer(100, 2, "completed", r.at(20), r.done(30))
	r.listing(100, 2,
		githubJob{id: 2001, name: a, started: r.at(2), done: r.done(5), conclusion: "success"},
		githubJob{id: 2002, name: b, started: r.at(21), done: r.done(25), conclusion: "success"})
	r.record()
	r.requireDeploy("after B passed in attempt 2", 100, 2, r.at(25), r.at(5), false)
	r.answer(200, 1, "completed", r.at(40), r.done(50))
	r.listing(200, 1, githubJob{id: 3001, name: a, started: r.at(41), done: r.done(45), conclusion: "success"})
	if written := r.record(); written != 1 {
		t.Fatalf("recorded %d deploys, want run 200's", written)
	}
	r.announced()

	r.settings.ProductionJobNames = []string{a}
	settings, err := PutSettings(ctx, pool, r.settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	r.settings = settings
	if written := r.record(); written != 0 {
		t.Fatalf("the pass after B left the rule wrote %d deploys, want none", written)
	}
	r.requireDeploy("after B left the rule", 100, 2, r.at(25), r.at(5), false)
}

// TestTwoJobsOfOneNameAndStartAreTwoObservations: two jobs of run 100 share the production job's
// name and start, and GitHub tells them apart by id. A short listing shows the first failed; the
// whole listing then shows the second passed, and the run deploys from it. A newer build deploys,
// and the re-run of the failed jobs lists the passed job attempt 2 kept from attempt 1, under a new
// id, beside the failed one's run again, which failed again: no deploy moves.
func TestTwoJobsOfOneNameAndStartAreTwoObservations(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	r := newProvenanceRig(t, ctx, pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), "widgets-release / widgets-release")
	production := r.settings.ProductionJobNames[0]

	r.answer(100, 1, "completed", r.at(1), r.done(10))
	failed := githubJob{id: 1001, name: production, started: r.at(2), done: r.done(4), conclusion: "failure"}
	passed := githubJob{id: 1002, name: production, started: r.at(2), done: r.done(5), conclusion: "success"}
	r.listing(100, 1, failed)
	if written := r.record(); written != 0 {
		t.Fatalf("the short listing recorded %d deploys, want none", written)
	}
	r.listing(100, 1, failed, passed)
	if written := r.record(); written != 1 {
		t.Fatalf("the whole listing recorded %d deploys, want run 100's", written)
	}
	r.requireDeploy("after the whole listing", 100, 1, r.at(5), r.at(5), false)
	r.answer(200, 1, "completed", r.at(40), r.done(50))
	r.listing(200, 1, githubJob{id: 3001, name: production, started: r.at(41), done: r.done(45), conclusion: "success"})
	if written := r.record(); written != 1 {
		t.Fatalf("recorded %d deploys, want run 200's", written)
	}
	r.announced()

	r.answer(100, 2, "completed", r.at(20), r.done(30))
	r.listing(100, 2,
		githubJob{id: 2001, name: production, started: r.at(2), done: r.done(5), conclusion: "success"},
		githubJob{id: 2002, name: production, started: r.at(21), done: r.done(24), conclusion: "failure"})
	if written := r.record(); written != 0 {
		t.Fatalf("the re-run's listing recorded %d deploys, want none", written)
	}
	r.requireDeploy("after the re-run's listing", 100, 1, r.at(5), r.at(5), false)
}
