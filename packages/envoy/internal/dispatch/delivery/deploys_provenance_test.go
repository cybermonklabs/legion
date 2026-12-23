package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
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
// GitHub names on it, the listing's where it is zero, and commit the head_sha, the run's where it is
// zero.
type githubJob struct {
	id         int64
	attempt    int
	commit     int64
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
		item := map[string]any{"id": job.id, "name": job.name, "run_attempt": cmp.Or(job.attempt, attempt), "head_sha": fmt.Sprintf("%040d", cmp.Or(job.commit, id)),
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
	current, err := StoredRunAttempt(r.ctx, r.pool, "acme/widgets", id)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := UpsertRunJobs(r.ctx, r.pool, "acme/widgets", id, current, rows, JobsComplete(rows)); err != nil {
		r.t.Fatalf("store attempt %d's listing of run %d: %v", attempt, id, err)
	}
}

// record runs RecordProductionDeploys and answers how many deploys it wrote.
func (r provenanceRig) record() int {
	r.t.Helper()
	written, err := RecordProductionDeploys(r.ctx, r.pool, events.NewBroker(), r.settings)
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

// attemptAnswer is GitHub's answer for attempt of run 100, created at created, completed, started
// at start.
func attemptAnswer(created time.Time, attempt int, start time.Time) map[string]any {
	return map[string]any{"id": 100, "run_attempt": attempt, "head_sha": fmt.Sprintf("%040d", 100), "head_branch": "main",
		"event": "push", "html_url": "https://github.com/acme/widgets/actions/runs/100", "status": "completed",
		"conclusion": "success", "created_at": created.Format(time.RFC3339), "run_started_at": start.Format(time.RFC3339),
		"updated_at": start.Add(30 * time.Minute).Format(time.RFC3339)}
}

// requireRepairRequests runs the provenance repair (RepairDeployProvenance) against a GitHub
// stand-in that answers the read of each attempt of run 100 that starts names with that start, and
// every other request but the App's installation and token reads with 404, and fails r.t where the
// repair failed or made other requests than want, each written "METHOD path?query".
func (r provenanceRig) requireRepairRequests(when string, starts map[int]time.Time, want ...string) {
	r.t.Helper()
	fake := newFakeGitHub(r.t)
	var mu sync.Mutex
	var requests []string
	fake.handle("/", func(w http.ResponseWriter, request *http.Request) {
		mu.Lock()
		requests = append(requests, request.Method+" "+request.URL.Path+"?"+request.URL.RawQuery)
		mu.Unlock()
		if attempt, ok := attemptReadOf(request.URL.Path); ok && request.Method == http.MethodGet {
			if start, ok := starts[attempt]; ok {
				mustEncode(r.t, w, attemptAnswer(r.created, attempt, start))
				return
			}
		}
		http.NotFound(w, request)
	})
	if err := NewReconcile(r.pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).RepairDeployProvenance(r.ctx); err != nil {
		r.t.Fatalf("%s: repair the deploy provenance: %v", when, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(requests, want) {
		r.t.Fatalf("%s: the repair asked GitHub %v, want %v", when, requests, want)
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

// recoveryRig is run 100 of acme/widgets, created a month ago, with every runs backfill finished,
// so the reconcile pass's run listing reaches it no more, and its attempt 1 recorded by this
// release; and a GitHub stand-in that answers the pass with no runs, and the run's listing of every
// attempt's jobs and its attempts read alone with what the test set, recording each read of run 100.
type recoveryRig struct {
	provenanceRig
	production string
	attempt1   githubJob
	// rerun is attempt 2's start, an hour ago.
	rerun     time.Time
	reconcile *Reconcile
	mu        sync.Mutex
	reads     []string
	// listed is what GitHub's listing of every attempt's jobs names besides attempt1, and starts
	// the start GitHub answers for each attempt read alone; it answers 404 for any other attempt.
	listed []githubJob
	starts map[int]time.Time
}

func newRecoveryRig(t *testing.T) *recoveryRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	finished := time.Now().UTC()
	rig := &recoveryRig{
		provenanceRig: newProvenanceRig(t, ctx, pool, finished.Add(-30*24*time.Hour).Truncate(time.Minute), "widgets-release / widgets-release"),
		rerun:         finished.Truncate(time.Minute).Add(-time.Hour),
		starts:        map[int]time.Time{},
	}
	for _, backfill := range []struct{ step, path string }{
		{backfillStep(DeliveryRunKindDeploy), ".github/workflows/deploy.yml"},
		{backfillStep(DeliveryRunKindPRChecks), ".github/workflows/pr-checks.yml"},
		{createdAtBackfillStep, ".github/workflows/deploy.yml"},
	} {
		if err := StartBackfillProgress(ctx, pool, backfill.step, runsProgressScope("acme/widgets", backfill.path), finished, finished); err != nil {
			t.Fatalf("finish the %s backfill: %v", backfill.step, err)
		}
	}
	rig.production = rig.settings.ProductionJobNames[0]
	rig.answer(100, 1, "completed", rig.at(1), rig.done(10))
	rig.attempt1 = githubJob{id: 1001, name: rig.production, started: rig.at(2), done: rig.done(5), conclusion: "success"}
	rig.listing(100, 1, rig.attempt1)
	if written := rig.record(); written != 1 {
		t.Fatalf("this release recorded %d deploys, want run 100's", written)
	}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	noRuns(t, fake)
	fake.handle("GET /repos/acme/widgets/actions/runs/100/", func(w http.ResponseWriter, request *http.Request) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.reads = append(rig.reads, request.URL.Path+"?"+request.URL.RawQuery)
		if request.URL.Path == "/repos/acme/widgets/actions/runs/100/jobs" {
			_, _ = w.Write(listingBody(t, 100, 1, append([]githubJob{rig.attempt1}, rig.listed...)...))
			return
		}
		if attempt, ok := attemptReadOf(request.URL.Path); ok {
			if start, ok := rig.starts[attempt]; ok {
				mustEncode(t, w, attemptAnswer(rig.created, attempt, start))
				return
			}
		}
		http.NotFound(w, request)
	})
	rig.reconcile = NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	return rig
}

// attemptReadOf is the attempt path reads alone (GET …/actions/runs/100/attempts/{n}), and whether
// it is such a read.
func attemptReadOf(path string) (int, bool) {
	rest, ok := strings.CutPrefix(path, "/repos/acme/widgets/actions/runs/100/attempts/")
	if !ok {
		return 0, false
	}
	attempt, err := strconv.Atoi(rest)
	return attempt, err == nil
}

// rerunAt is minutes after attempt 2's start.
func (rig *recoveryRig) rerunAt(minutes int) time.Time {
	return rig.rerun.Add(time.Duration(minutes) * time.Minute)
}

// set has GitHub's listing of every attempt's jobs name listed besides attempt 1's job, and answer
// each attempt of starts read alone with its start.
func (rig *recoveryRig) set(listed []githubJob, starts map[int]time.Time) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.listed = listed
	maps.Copy(rig.starts, starts)
}

// requirePassReads runs a reconcile pass and fails the test where it read run 100 other than
// listings times for its jobs of every attempt and, for each attempt of starts, that many times for
// that attempt alone.
func (rig *recoveryRig) requirePassReads(when string, listings int, starts map[int]int) {
	rig.t.Helper()
	rig.reconcile.runOnce(rig.ctx)
	rig.mu.Lock()
	reads := rig.reads
	rig.reads = nil
	rig.mu.Unlock()
	rig.t.Logf("%s read run 100 %d times: %s", when, len(reads), strings.Join(reads, ", "))
	gotListings, gotStarts := 0, map[int]int{}
	for _, read := range reads {
		path, query, _ := strings.Cut(read, "?")
		attempt, start := attemptReadOf(path)
		switch {
		case path == "/repos/acme/widgets/actions/runs/100/jobs" && strings.Contains(query, "filter=all"):
			gotListings++
		case start:
			gotStarts[attempt]++
		default:
			rig.t.Errorf("%s read %s, which is no read of run 100's jobs of every attempt or of an attempt's start", when, read)
		}
	}
	if gotListings != listings || !maps.Equal(gotStarts, starts) {
		rig.t.Errorf("%s read run 100's jobs of every attempt %d times and its attempts' starts %v, want %d times and %v",
			when, gotListings, gotStarts, listings, starts)
	}
}

// TestAPassingJobThePreviousReleaseStoredIsRecoveredByItsOwnReads: run 100 (recoveryRig) was
// recorded at attempt 1 by this release. While the release rolls, the release before stores the
// re-run's attempt 2 and its passing production job, and loses its deploy pass and every later
// delivery. This release's next reconcile pass reads, for run 100 alone, the listing of its jobs of
// every attempt, and attempt 2's start where a job of attempt 2 needs it. Where GitHub answers both,
// the deploy moves to attempt 2. Where the listing names no job of attempt 2, or GitHub has no
// attempt 2 alone to answer, the deploy stays on attempt 1. In each, the pass after it reads
// nothing more: a read GitHub answered is not made again, whatever it answered. Where the deploy
// moved, the release before then stores attempt 3's passing production job of the same name, and
// loses that deploy pass too: the next pass reads the listing again, for the row as it now stands,
// and attempt 3's start, and moves the deploy to attempt 3.
func TestAPassingJobThePreviousReleaseStoredIsRecoveredByItsOwnReads(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		// listsRerun is whether GitHub's listing of every attempt names attempt 2's job, and
		// answersAttempt whether it answers the read of attempt 2 alone rather than 404.
		listsRerun, answersAttempt bool
		// moved is whether the pass moves the deploy to attempt 2, and starts how many times it
		// reads attempt 2's start.
		moved  bool
		starts int
	}{
		{"GitHub answers both reads", true, true, true, 1},
		{"the listing of every attempt names no job of attempt 2", false, true, false, 0},
		{"GitHub has no attempt 2 alone to answer", true, false, false, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newRecoveryRig(t)
			at := rig.rerunAt
			previous := previousRelease{t: t, ctx: rig.ctx, pool: rig.pool}
			previous.run(previousRun(100, 2, rig.created, rig.rerun, new(at(30))))
			previous.jobs("acme/widgets", 100, []DeliveryRunJob{previousJob(100, rig.production, at(1), new(at(10)), DeliveryJobConclusionSuccess)})
			attempt2 := githubJob{id: 2001, attempt: 2, name: rig.production, started: at(1), done: new(at(10)), conclusion: "success"}
			var listed []githubJob
			if test.listsRerun {
				listed = append(listed, attempt2)
			}
			starts := map[int]time.Time{}
			if test.answersAttempt {
				starts[2] = rig.rerun
			}
			rig.set(listed, starts)
			wantStarts := map[int]int{}
			if test.starts > 0 {
				wantStarts[2] = test.starts
			}
			rig.requirePassReads("the pass", 1, wantStarts)
			requireDeploy := func(when string) {
				t.Helper()
				if test.moved {
					rig.requireDeploy(when, 100, 2, at(10), rig.at(5), false)
				} else {
					rig.requireDeploy(when, 100, 1, rig.at(5), rig.at(5), false)
				}
			}
			requireDeploy("after the pass")
			rig.requirePassReads("the pass after it", 0, nil)
			requireDeploy("after the next pass")
			if !test.moved {
				return
			}

			previous.run(previousRun(100, 3, rig.created, at(40), new(at(50))))
			previous.jobs("acme/widgets", 100, []DeliveryRunJob{previousJob(100, rig.production, at(41), new(at(45)), DeliveryJobConclusionSuccess)})
			rig.set(append(listed, githubJob{id: 3001, attempt: 3, name: rig.production, started: at(41), done: new(at(45)), conclusion: "success"}),
				map[int]time.Time{3: at(40)})
			rig.requirePassReads("the pass after attempt 3's row", 1, map[int]int{3: 1})
			rig.requireDeploy("after attempt 3's row", 100, 3, at(45), rig.at(5), false)
			rig.requirePassReads("the pass after that", 0, nil)
		})
	}
}

// TestAJobListedWithoutItsAttemptOrStartIsReadAgainWithEveryAttempt: run 100 (recoveryRig) was
// recorded at attempt 1 by this release, and this release stores the listing of its re-run's
// attempt 2, which names no run_attempt, or no started_at, on the production job that passed, and
// loses every later delivery. The job's attempt is not proved, so the next reconcile pass reads the
// run's jobs of every attempt, which names both, and moves the deploy to attempt 2; the pass after
// it reads nothing.
func TestAJobListedWithoutItsAttemptOrStartIsReadAgainWithEveryAttempt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, attempt, started string }{
		{"no run_attempt", ``, `"started_at":%q,`},
		{"no started_at", `"run_attempt":2,`, ``},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newRecoveryRig(t)
			at := rig.rerunAt
			rig.answer(100, 2, "completed", rig.rerun, new(at(30)))
			started := test.started
			if started != "" {
				started = fmt.Sprintf(started, at(1).Format(time.RFC3339))
			}
			fetched, _, err := DecodeJobsPage(fmt.Appendf(nil, `{"total_count":1,"jobs":[{"id":2001,%s"name":%q,"head_sha":"%040d","status":"completed",
				"conclusion":"success",%s"completed_at":%q,"steps":[]}]}`, test.attempt, rig.production, 100, started, at(10).Format(time.RFC3339)))
			if err != nil {
				t.Fatal(err)
			}
			rows := RunJobs("acme/widgets", 100, fetched, rig.settings.Production())
			if err := UpsertRunJobs(rig.ctx, rig.pool, "acme/widgets", 100, new(2), rows, JobsComplete(rows)); err != nil {
				t.Fatal(err)
			}
			if written := rig.record(); written != 0 {
				t.Fatalf("the pass after the listing with %s wrote %d deploys, want none", test.name, written)
			}
			rig.set([]githubJob{{id: 2001, attempt: 2, name: rig.production, started: at(1), done: new(at(10)), conclusion: "success"}}, nil)
			rig.requirePassReads("the pass", 1, nil)
			rig.requireDeploy("after the pass", 100, 2, at(10), rig.at(5), false)
			rig.requirePassReads("the pass after it", 0, nil)
		})
	}
}

// TestARepairReadsNoStartForAJobThatCannotBeTheDeploys: run 100's attempt 3 passes its production
// job and deploys. A listing of attempt 2, whose start no answer named, lands late with a passing
// production job: it ran in attempt 2 or before, so it cannot be the job the deploy names, and the
// repair reads no start for it.
func TestARepairReadsNoStartForAJobThatCannotBeTheDeploys(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	r := newProvenanceRig(t, ctx, pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), provenanceJob)
	r.answer(100, 3, "completed", r.at(40), r.done(50))
	r.listing(100, 3, githubJob{id: 3001, name: provenanceJob, started: r.at(41), done: r.done(45), conclusion: "success"})
	if written := r.record(); written != 1 {
		t.Fatalf("recorded %d deploys, want run 100's", written)
	}
	r.listing(100, 2, githubJob{id: 2001, name: provenanceJob, started: r.at(21), done: r.done(25), conclusion: "success"})
	r.requireRepairRequests("the repair", nil)
	r.requireDeploy("after the late listing", 100, 3, r.at(45), r.at(45), false)
}

// TestTheRepairReadsTheStartACorrectionToItsAttemptNeeds: before the upgrade, the release before
// stored run 100's attempt 2, whose production job A passed and B still ran, under a rule that named
// B. After the upgrade, B passes; the listing of attempt 3, a re-run that kept both, is the first to
// show it, and the starts of attempts 2 and 3 prove B ran in attempt 2, so the deploy names B. A
// second answer then names another start for attempt 3, and the rule names A alone. A's pass, which
// completed before the upgrade, is the deploy's correction once B's attempt is proved again: the
// repair reads attempt 3's start, once, and the deploy is corrected to A, owing nothing.
func TestTheRepairReadsTheStartACorrectionToItsAttemptNeeds(t *testing.T) {
	t.Parallel()
	database := storetest.OpenBeforeDeliveryProvenance(t)
	ctx := t.Context()
	const a, b = "widgets-release / a", "widgets-release / b"
	r := newProvenanceRig(t, ctx, database.Pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), b)
	previous := previousRelease{t: t, ctx: ctx, pool: database.Pool}
	previous.run(previousRun(100, 2, r.created, r.at(20), nil))
	previous.jobs("acme/widgets", 100, []DeliveryRunJob{
		previousJob(100, a, r.at(21), r.done(25), DeliveryJobConclusionSuccess),
		previousJob(100, b, r.at(21), nil, ""),
	})
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	r.answer(100, 2, "completed", r.at(20), r.done(30))
	r.listing(100, 2, githubJob{id: 2001, name: a, started: r.at(21), done: r.done(25), conclusion: "success"})
	r.answer(100, 3, "completed", r.at(40), r.done(50))
	r.listing(100, 3,
		githubJob{id: 3001, name: a, started: r.at(21), done: r.done(25), conclusion: "success"},
		githubJob{id: 3002, name: b, started: r.at(21), done: r.done(27), conclusion: "success"})
	if written := r.record(); written != 1 {
		t.Fatalf("recorded %d deploys, want run 100's from B", written)
	}
	r.requireDeploy("from B", 100, 2, r.at(27), r.at(27), false)

	r.answer(100, 3, "completed", r.at(42), r.done(50))
	r.settings.ProductionJobNames = []string{a}
	settings, err := PutSettings(ctx, database.Pool, r.settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	r.settings = settings
	if written := r.record(); written != 0 {
		t.Fatalf("the pass while B's attempt is not proved wrote %d deploys, want none", written)
	}
	r.requireRepairRequests("the repair", map[int]time.Time{3: r.at(40)}, "GET /repos/acme/widgets/actions/runs/100/attempts/3?")
	if written := r.record(); written != 1 {
		t.Fatalf("the pass after the repair wrote %d deploys, want run 100's correction", written)
	}
	r.requireDeploy("corrected to A", 100, 2, r.at(25), r.at(25), false)
	r.requireRepairRequests("the next repair", nil)
}

// TestARepairReadsNoStartForASourceThatCannotMove: run 100's deploy names B, which the starts of
// attempts 3 and 4 prove ran in attempt 3. A second answer then names another start for attempt 4,
// and the rule names A alone, which passed in attempt 2. B ran in attempt 3 or later, whatever
// attempt 4's start is, so the deploy cannot move to A: the repair reads no start, and the deploy
// stays on B.
func TestARepairReadsNoStartForASourceThatCannotMove(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const a, b = "widgets-release / a", "widgets-release / b"
	r := newProvenanceRig(t, ctx, pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), b)
	r.answer(100, 2, "completed", r.at(20), r.done(30))
	r.answer(100, 3, "completed", r.at(40), r.done(50))
	r.answer(100, 4, "completed", r.at(60), r.done(70))
	r.listing(100, 4, githubJob{id: 4002, name: b, started: r.at(41), done: r.done(47), conclusion: "success"})
	if written := r.record(); written != 1 {
		t.Fatalf("recorded %d deploys, want run 100's from B", written)
	}
	r.requireDeploy("from B", 100, 3, r.at(47), r.at(47), false)
	r.listing(100, 2, githubJob{id: 2001, name: a, started: r.at(21), done: r.done(25), conclusion: "success"})
	r.answer(100, 4, "completed", r.at(62), r.done(70))
	r.settings.ProductionJobNames = []string{a}
	settings, err := PutSettings(ctx, pool, r.settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	r.settings = settings
	r.requireRepairRequests("the repair", nil)
	if written := r.record(); written != 0 {
		t.Fatalf("the pass after the rule named A wrote %d deploys, want none", written)
	}
	r.requireDeploy("after the rule named A", 100, 3, r.at(47), r.at(47), false)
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

// TestTheRepairReadsTheStartTheDeploysJobNeedsAfterItLeavesTheRule: the settings name production
// jobs A and B, and run 100's re-run of its failed jobs passes B in attempt 2, which the deploy
// names. A second answer then names another start for attempt 2, so B's attempt is no longer
// proved, and B leaves the rule. Attempt 3 re-runs A, which passes. While B's attempt is not proved
// the deploy pass moves nothing; the provenance repair reads attempt 2's start, once, whatever the
// rule names now, and the pass after it moves the deploy to attempt 3.
func TestTheRepairReadsTheStartTheDeploysJobNeedsAfterItLeavesTheRule(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const a, b = "widgets-release / a", "widgets-release / b"
	r := newProvenanceRig(t, ctx, pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), a, b)
	r.answer(100, 1, "completed", r.at(1), r.done(10))
	r.listing(100, 1,
		githubJob{id: 1001, name: a, started: r.at(2), done: r.done(5), conclusion: "failure"},
		githubJob{id: 1002, name: b, started: r.at(2), done: r.done(6), conclusion: "failure"})
	r.answer(100, 2, "completed", r.at(20), r.done(30))
	r.listing(100, 2,
		githubJob{id: 2001, name: a, started: r.at(21), done: r.done(24), conclusion: "failure"},
		githubJob{id: 2002, name: b, started: r.at(21), done: r.done(25), conclusion: "success"})
	if written := r.record(); written != 1 {
		t.Fatalf("recorded %d deploys, want run 100's", written)
	}
	r.requireDeploy("from B", 100, 2, r.at(25), r.at(25), false)

	r.answer(100, 2, "completed", r.at(22), r.done(30))
	r.settings.ProductionJobNames = []string{a}
	settings, err := PutSettings(ctx, pool, r.settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	r.settings = settings
	r.answer(100, 3, "completed", r.at(40), r.done(50))
	r.listing(100, 3,
		githubJob{id: 3001, name: a, started: r.at(41), done: r.done(45), conclusion: "success"},
		githubJob{id: 3002, name: b, started: r.at(21), done: r.done(25), conclusion: "success"})
	if written := r.record(); written != 0 {
		t.Fatalf("the pass while B's attempt is not proved wrote %d deploys, want none", written)
	}
	r.requireDeploy("while B's attempt is not proved", 100, 2, r.at(25), r.at(25), false)

	r.requireRepairRequests("the repair", map[int]time.Time{2: r.at(20)}, "GET /repos/acme/widgets/actions/runs/100/attempts/2?")
	if written := r.record(); written != 1 {
		t.Fatalf("the pass after the repair wrote %d deploys, want run 100's move", written)
	}
	r.requireDeploy("after the repair", 100, 3, r.at(45), r.at(25), false)
	r.requireRepairRequests("the next repair", nil)
}

// TestARepairReadsNoStartForAPassBeforeTheUpgradeThatDecidesNothing: before the upgrade, the release
// before recorded run 100's attempt 1, and stored its re-run's attempt 2, whose kept us and re-run
// eu passed, with no deploy pass after it. After the upgrade this release lists attempt 2, whose
// start it never read, and then attempt 3, a re-run of us alone that keeps eu, whose us passes.
// Attempt 3 started after the deploy's completion, so the deploy moves to it whatever attempt ran
// the jobs before the upgrade, the copy of eu attempt 3 kept among them: the repair reads no start
// for them, before the move or after it.
func TestARepairReadsNoStartForAPassBeforeTheUpgradeThatDecidesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.OpenBeforeDeliveryProvenance(t)
	ctx := t.Context()
	const us, eu = "widgets-release / us", "widgets-release / eu"
	r := newProvenanceRig(t, ctx, database.Pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), us, eu)
	previous := previousRelease{t: t, ctx: ctx, pool: database.Pool}
	previous.run(previousRun(100, 1, r.created, r.at(1), r.done(10)))
	previous.jobs("acme/widgets", 100, []DeliveryRunJob{
		previousJob(100, us, r.at(2), r.done(5), DeliveryJobConclusionSuccess),
		previousJob(100, eu, r.at(2), r.done(6), DeliveryJobConclusionFailure),
	})
	if written := previous.deploys(r.settings); written != 1 {
		t.Fatalf("the release before recorded %d deploys, want run 100's", written)
	}
	previous.run(previousRun(100, 2, r.created, r.at(20), r.done(30)))
	previous.jobs("acme/widgets", 100, []DeliveryRunJob{
		previousJob(100, us, r.at(2), r.done(5), DeliveryJobConclusionSuccess),
		previousJob(100, eu, r.at(21), r.done(25), DeliveryJobConclusionSuccess),
	})
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	r.listing(100, 2,
		githubJob{id: 2001, name: us, started: r.at(2), done: r.done(5), conclusion: "success"},
		githubJob{id: 2002, name: eu, started: r.at(21), done: r.done(25), conclusion: "success"})
	r.answer(100, 3, "completed", r.at(40), r.done(50))
	r.listing(100, 3,
		githubJob{id: 3001, name: us, started: r.at(41), done: r.done(45), conclusion: "success"},
		githubJob{id: 3003, name: eu, started: r.at(21), done: r.done(25), conclusion: "success"})
	r.requireRepairRequests("the repair before the move", nil)
	if written := r.record(); written != 1 {
		t.Fatalf("the pass after attempt 3 passed wrote %d deploys, want run 100's move", written)
	}
	r.requireDeploy("after attempt 3 passed", 100, 3, r.at(45), r.at(5), false)
	r.requireRepairRequests("the repair after the move", nil)
}

// TestTheRepairReadsTheStartAPreviousReleasesDeployNeeds: before the upgrade, the release before
// recorded run 100's deploy at attempt 2's us, while eu still ran, under a rule that named us. After
// the upgrade, eu passes in attempt 2, attempt 3 re-runs eu alone, keeping us, and eu fails there,
// and the rule names eu alone. Whether the deploy's own job ran in attempt 2 waits on attempt 3's
// start, which no answer named: the repair reads it, once, and the deploy is corrected to attempt
// 2's eu, owing nothing.
func TestTheRepairReadsTheStartAPreviousReleasesDeployNeeds(t *testing.T) {
	t.Parallel()
	database := storetest.OpenBeforeDeliveryProvenance(t)
	ctx := t.Context()
	const us, eu = "widgets-release / us", "widgets-release / eu"
	r := newProvenanceRig(t, ctx, database.Pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), us)
	previous := previousRelease{t: t, ctx: ctx, pool: database.Pool}
	previous.run(previousRun(100, 2, r.created, r.at(20), nil))
	previous.jobs("acme/widgets", 100, []DeliveryRunJob{
		previousJob(100, us, r.at(21), r.done(25), DeliveryJobConclusionSuccess),
		previousJob(100, eu, r.at(21), nil, ""),
	})
	if written := previous.deploys(r.settings); written != 1 {
		t.Fatalf("the release before recorded %d deploys, want run 100's", written)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	r.settings.ProductionJobNames = []string{eu}
	settings, err := PutSettings(ctx, database.Pool, r.settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	r.settings = settings
	r.answer(100, 2, "completed", r.at(20), r.done(30))
	r.listing(100, 2,
		githubJob{id: 2001, name: us, started: r.at(21), done: r.done(25), conclusion: "success"},
		githubJob{id: 2002, name: eu, started: r.at(21), done: r.done(27), conclusion: "success"})
	r.listing(100, 3,
		githubJob{id: 3001, name: us, started: r.at(21), done: r.done(25), conclusion: "success"},
		githubJob{id: 3002, name: eu, started: r.at(41), done: r.done(44), conclusion: "failure"})
	if written := r.record(); written != 0 {
		t.Fatalf("the pass while the deploy's own job's attempt is not proved wrote %d deploys, want none", written)
	}
	r.requireRepairRequests("the repair", map[int]time.Time{3: r.at(40)}, "GET /repos/acme/widgets/actions/runs/100/attempts/3?")
	if written := r.record(); written != 1 {
		t.Fatalf("the pass after the repair wrote %d deploys, want run 100's correction", written)
	}
	r.requireDeploy("corrected to eu", 100, 2, r.at(27), r.at(27), false)
	r.requireRepairRequests("the next repair", nil)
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

// TestTheStartsAroundAJobProveTheAttemptThatRanIt: a production job listed under attempt n ran in
// attempt k only where attempt k started at or before it and attempt k+1 after it. Each row writes
// the run's answers and a listing, and requires the deploy pass to record nothing while the starts
// it knows do not prove the job's attempt, and then the attempt the row's last answers prove.
func TestTheStartsAroundAJobProveTheAttemptThatRanIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		// unproved writes answers and a listing that prove no attempt; proved writes the answer that
		// proves attempt want.
		unproved, proved func(r provenanceRig)
		want             int
	}{
		{"a start missing between the known ones", func(r provenanceRig) {
			r.answer(100, 1, "completed", r.at(1), r.done(10))
			r.answer(100, 4, "in_progress", r.at(40), nil)
			r.answer(100, 3, "completed", r.at(30), r.done(35))
			r.listing(100, 4, githubJob{id: 4001, name: provenanceJob, started: r.at(25), done: r.done(26), conclusion: "success"})
		}, func(r provenanceRig) {
			r.answer(100, 2, "completed", r.at(20), r.done(27))
		}, 2},
		{"a job first listed under attempt 4, whose start is not known", func(r provenanceRig) {
			r.answer(100, 1, "completed", r.at(1), r.done(10))
			r.answer(100, 2, "completed", r.at(20), r.done(27))
			r.answer(100, 3, "completed", r.at(30), r.done(35))
			r.listing(100, 4, githubJob{id: 4001, name: provenanceJob, started: r.at(31), done: r.done(33), conclusion: "success"})
		}, func(r provenanceRig) {
			r.answer(100, 4, "in_progress", r.at(40), nil)
		}, 3},
		{"a job that started at its attempt's start", func(r provenanceRig) {
			r.listing(100, 2, githubJob{id: 2001, name: provenanceJob, started: r.at(20), done: r.done(24), conclusion: "success"})
		}, func(r provenanceRig) {
			r.answer(100, 2, "completed", r.at(20), r.done(30))
		}, 2},
		{"a job that started a second before its listing's attempt did", func(r provenanceRig) {
			r.listing(100, 2, githubJob{id: 2001, name: provenanceJob, started: r.at(20).Add(-time.Second), done: r.done(24), conclusion: "success"})
		}, func(r provenanceRig) {
			r.answer(100, 2, "completed", r.at(20), r.done(30))
		}, 1},
		{"starts that do not rise with their attempts", func(r provenanceRig) {
			r.answer(100, 2, "completed", r.at(30), r.done(32))
			r.answer(100, 3, "completed", r.at(20), r.done(40))
			r.listing(100, 3, githubJob{id: 3001, name: provenanceJob, started: r.at(25), done: r.done(26), conclusion: "success"})
		}, func(r provenanceRig) {
			if err := RecordAttemptRead(r.ctx, r.pool, "acme/widgets", 100, 2, new(r.at(15))); err != nil {
				r.t.Fatal(err)
			}
		}, 3},
		{"a second answer that names another start", func(r provenanceRig) {
			r.answer(100, 2, "in_progress", r.at(20), nil)
			r.answer(100, 2, "completed", r.at(22), r.done(30))
			r.listing(100, 2, githubJob{id: 2001, name: provenanceJob, started: r.at(21), done: r.done(24), conclusion: "success"})
		}, func(r provenanceRig) {
			if err := RecordAttemptRead(r.ctx, r.pool, "acme/widgets", 100, 2, new(r.at(20))); err != nil {
				r.t.Fatal(err)
			}
		}, 2},
		{"a later attempt's start before the job, which its listing's attempt bounds out", func(r provenanceRig) {
			r.listing(100, 2, githubJob{id: 2001, name: provenanceJob, started: r.at(25), done: r.done(27), conclusion: "success"})
		}, func(r provenanceRig) {
			r.answer(100, 3, "in_progress", r.at(22), nil)
			r.answer(100, 2, "completed", r.at(20), r.done(30))
		}, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			r := newProvenanceRig(t, ctx, pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), provenanceJob)
			// The run as GitHub answers it while its first attempt is queued, which names no start.
			r.answer(100, 1, "queued", r.at(0), nil)
			test.unproved(r)
			if written := r.record(); written != 0 {
				t.Fatalf("the pass while the job's attempt is not proved wrote %d deploys, want none", written)
			}
			test.proved(r)
			if written := r.record(); written != 1 {
				t.Fatalf("the pass once the job's attempt is proved wrote %d deploys, want run 100's", written)
			}
			var attempt *int
			if err := pool.QueryRow(ctx, `select run_attempt from deploys where run_id = 100`).Scan(&attempt); err != nil || attempt == nil || *attempt != test.want {
				t.Fatalf("run 100's deploy names attempt %s, %v, want %d", deployAttemptText(attempt), err, test.want)
			}
		})
	}
}

// provenanceJob is the production job's name in the settings newProvenanceRig saves for
// TestTheStartsAroundAJobProveTheAttemptThatRanIt and TestADeployNamesItsJobsCommit.
const provenanceJob = "widgets-release / widgets-release"

// TestADeployNamesItsJobsCommit: GitHub names the commit a job ran at on the job, and a run's row
// names the commit of its latest answer. Where they differ, the deploy names the job's commit.
func TestADeployNamesItsJobsCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	r := newProvenanceRig(t, ctx, pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), provenanceJob)
	r.answer(100, 1, "completed", r.at(1), r.done(10))
	r.listing(100, 1, githubJob{id: 1001, commit: 99, name: provenanceJob, started: r.at(2), done: r.done(5), conclusion: "success"})
	if written := r.record(); written != 1 {
		t.Fatalf("recorded %d deploys, want run 100's", written)
	}
	var commit string
	if err := pool.QueryRow(ctx, `select commit_sha from deploys where run_id = 100`).Scan(&commit); err != nil || commit != fmt.Sprintf("%040d", 99) {
		t.Fatalf("run 100's deploy names commit %s, %v, want the job's, %040d", commit, err, 99)
	}
}

// TestAListingThatNamesNoApplyStepRefusesTheJob: where the settings name an apply step, a listing
// that names every step of the production job and not that one shows the job applied nothing, so
// no deploy is recorded; a writer that read no step of the job, as the release before, leaves it to
// count by its own conclusion.
func TestAListingThatNamesNoApplyStepRefusesTheJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings, _ := applyStepRun(t, ctx, pool)
	started := time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)
	completed := started.Add(5 * time.Minute)
	storeRunListing(t, ctx, pool, settings.Production(), 100, 1,
		listedJob{name: settings.ProductionJobNames[0], started: started, done: &completed, conclusion: "success"})
	rig := deployAttemptRig{t: t, ctx: ctx, pool: pool, settings: settings}
	rig.record(0)
	storeDeployRunAttempt(t, ctx, pool, 200, 1, started.Add(-5*time.Minute), started.Add(-5*time.Minute), &completed, "success")
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 200, new(1), []DeliveryRunJob{{
		Repo: "acme/widgets", RunID: 200, Name: settings.ProductionJobNames[0], RunAttempt: new(1), StartedAt: &started,
		CompletedAt: &completed, Conclusion: new(DeliveryJobConclusionSuccess),
	}}, true); err != nil {
		t.Fatal(err)
	}
	rig.record(1)
	rig.deploy(200, 1, completed, completed)
}

// TestAJobsFactsAndStepsStayAsAListingFirstFoundThem: a finished job's completion never changes, and
// once a listing named every step of a running job, later writes that read no step of it leave an
// absent apply step absent. The listing is read under a rule that named no apply step, and the
// deploy pass judges the job by the current rule, which names one.
func TestAJobsFactsAndStepsStayAsAListingFirstFoundThem(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings, _ := applyStepRun(t, ctx, pool)
	name := settings.ProductionJobNames[0]
	fetched, _, err := DecodeJobsPage(fmt.Appendf(nil, `{"total_count":1,"jobs":[{"id":1001,"run_attempt":1,"name":%q,"status":"in_progress",
		"started_at":"2026-12-15T12:05:00Z","steps":[{"name":"Set up job","status":"completed","conclusion":"success"}]}]}`, name))
	if err != nil {
		t.Fatal(err)
	}
	rows := RunJobs("acme/widgets", 100, fetched, Production{JobNames: settings.ProductionJobNames})
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 100, new(1), rows, JobsComplete(rows)); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)
	for _, minute := range []int{10, 11} {
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", 100, new(1), []DeliveryRunJob{{
			Repo: "acme/widgets", RunID: 100, Name: name, JobID: 1001, RunAttempt: new(1), StartedAt: &started,
			CompletedAt: new(time.Date(2026, 12, 15, 12, minute, 0, 0, time.UTC)), Conclusion: new(DeliveryJobConclusionSuccess),
		}}, true); err != nil {
			t.Fatal(err)
		}
	}
	deployAttemptRig{t: t, ctx: ctx, pool: pool, settings: settings}.record(0)
	var completed time.Time
	if err := pool.QueryRow(ctx, `select completed_at from delivery_job_observations where github_job_id = 1001`).Scan(&completed); err != nil ||
		!completed.Equal(time.Date(2026, 12, 15, 12, 10, 0, 0, time.UTC)) {
		t.Fatalf("job 1001's completion is %s, %v, want the 12:10 the first finished write named", completed, err)
	}
}

// TestADeploySourceIsReadWhateverTheRuleNamesNow: the settings name production jobs A and B, and run
// 100's one attempt passes B, then A, so its deploy names B. Once the settings name A alone, the
// deploy is corrected to A, of the same attempt, at A's completion, owing nothing.
func TestADeploySourceIsReadWhateverTheRuleNamesNow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const a, b = "widgets-release / a", "widgets-release / b"
	r := newProvenanceRig(t, ctx, pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), a, b)
	r.answer(100, 1, "completed", r.at(1), r.done(10))
	r.listing(100, 1,
		githubJob{id: 1001, name: a, started: r.at(2), done: r.done(7), conclusion: "success"},
		githubJob{id: 1002, name: b, started: r.at(2), done: r.done(5), conclusion: "success"})
	if written := r.record(); written != 1 {
		t.Fatalf("recorded %d deploys, want run 100's", written)
	}
	r.requireDeploy("from B", 100, 1, r.at(5), r.at(5), false)
	r.settings.ProductionJobNames = []string{a}
	settings, err := PutSettings(ctx, pool, r.settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	r.settings = settings
	if written := r.record(); written != 1 {
		t.Fatalf("the pass after B left the rule wrote %d deploys, want run 100's correction", written)
	}
	r.requireDeploy("corrected to A", 100, 1, r.at(7), r.at(7), false)
}

// TestALaterAttemptBeforeTheUpgradeMovesNoDeploy: the release before recorded run 100's attempt 1,
// and lost its deploy pass after attempt 2's production job passed, before the upgrade. After it,
// this release lists attempt 1, which binds the deploy to its job, and then attempt 2: the deploy
// stays on attempt 1, since attempt 2's pass is history the release before held.
func TestALaterAttemptBeforeTheUpgradeMovesNoDeploy(t *testing.T) {
	t.Parallel()
	database := storetest.OpenBeforeDeliveryProvenance(t)
	ctx := t.Context()
	r := newProvenanceRig(t, ctx, database.Pool, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), provenanceJob)
	previous := previousRelease{t: t, ctx: ctx, pool: database.Pool}
	previous.run(previousRun(100, 1, r.created, r.at(1), r.done(10)))
	previous.jobs("acme/widgets", 100, []DeliveryRunJob{previousJob(100, provenanceJob, r.at(2), r.done(5), DeliveryJobConclusionSuccess)})
	if written := previous.deploys(r.settings); written != 1 {
		t.Fatalf("the release before recorded %d deploys, want run 100's", written)
	}
	previous.run(previousRun(100, 2, r.created, r.at(20), r.done(30)))
	previous.jobs("acme/widgets", 100, []DeliveryRunJob{previousJob(100, provenanceJob, r.at(21), r.done(25), DeliveryJobConclusionSuccess)})
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	r.answer(100, 1, "completed", r.at(1), r.done(10))
	r.listing(100, 1, githubJob{id: 1001, name: provenanceJob, started: r.at(2), done: r.done(5), conclusion: "success"})
	if written := r.record(); written != 1 {
		t.Fatalf("the pass after attempt 1's listing wrote %d deploys, want the rename that binds its job", written)
	}
	r.answer(100, 2, "completed", r.at(20), r.done(30))
	r.listing(100, 2, githubJob{id: 2001, name: provenanceJob, started: r.at(21), done: r.done(25), conclusion: "success"})
	if written := r.record(); written != 0 {
		t.Fatalf("the pass after attempt 2's listing wrote %d deploys, want none", written)
	}
	r.requireDeploy("after attempt 2's listing", 100, 1, r.at(5), r.at(5), false)
}

// TestADeployThePreviousReleaseNamedMovesToNoEarlierAttempt: while the settings named no apply
// step, the release before recorded run 100's deploy at attempt 2's production job, which skipped the
// step. Once the settings name it, this release lists both attempts, and attempt 1's job passes the
// rule: the deploy stays on attempt 2.
func TestADeployThePreviousReleaseNamedMovesToNoEarlierAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings, _ := applyStepRun(t, ctx, pool)
	noStep := settings
	noStep.ProductionApplyStepName = nil
	step := *settings.ProductionApplyStepName
	created := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return created.Add(time.Duration(minutes) * time.Minute) }
	previous := previousRelease{t: t, ctx: ctx, pool: pool}
	previous.run(previousRun(200, 2, created, at(20), new(at(30))))
	previous.jobs("acme/widgets", 200, []DeliveryRunJob{previousJob(200, settings.ProductionJobNames[0], at(21), new(at(25)), DeliveryJobConclusionSuccess)})
	if written := previous.deploys(noStep); written != 1 {
		t.Fatalf("the release before recorded %d deploys, want run 200's", written)
	}
	r := deployAttemptRig{t: t, ctx: ctx, pool: pool, settings: settings, created: created}
	r.run(200, 1, at(1), new(at(10)), "success")
	storeRunListing(t, ctx, pool, settings.Production(), 200, 1,
		listedJob{name: settings.ProductionJobNames[0], started: at(2), done: new(at(5)), conclusion: "success", step: step, stepConclusion: "success"})
	r.run(200, 2, at(20), new(at(30)), "success")
	storeRunListing(t, ctx, pool, settings.Production(), 200, 2,
		listedJob{name: settings.ProductionJobNames[0], started: at(21), done: new(at(25)), conclusion: "success", step: step, stepConclusion: "skipped"})
	r.record(0)
	r.deploy(200, 2, at(25), at(25))
}
