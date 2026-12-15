package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestADeployIsRecordedOnceForEachProductionRunAndMovedByItsReRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 880)
	var artifact string
	if err := pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, $2, 'deploy-check', 'deploy.md', 'doc', '{"kind":"system","id":"test"}') returning id`, issue, deliveryProject).Scan(&artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
		values ($1, $1, $2, 'live', 1, 'digest', 'tester', $3, 'pass', '{"kind":"system","id":"test"}', 'production', 'delivery')`, issue, artifact, fmt.Sprintf("%040d", 100)); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for _, id := range []int64{100, 200} {
		seedDeployRun(t, ctx, pool, id, base, base.Add(time.Duration(id/100)*time.Hour), DeliveryJobConclusionSuccess)
	}
	broker := events.NewBroker()
	// Each pass is a record and then the fan-out worker's pass, which appends the events the
	// record left owed.
	pass := func(want int) {
		t.Helper()
		got, err := RecordProductionDeploys(ctx, pool, settings)
		if err != nil || got != want {
			t.Fatalf("record production deploys = %d, %v, want %d", got, err, want)
		}
		if _, err := FanOutDeploys(ctx, pool, broker); err != nil {
			t.Fatalf("fan the deploys out: %v", err)
		}
	}
	current := func(commit string, at time.Time) {
		t.Helper()
		deploys, err := CurrentDeploys(ctx, pool, "acme/widgets")
		if err != nil || len(deploys) != 1 {
			t.Fatalf("current deploys = %+v, %v", deploys, err)
		}
		got := deploys[0]
		if got.Program != "delivery" || got.Commit != commit || !got.DeployedAt.Equal(at) || got.Source != "delivery_run" || got.RecordedBy != DeployedEventActor {
			t.Fatalf("current deploy = %+v, want %s since %s and the delivery writer", got, commit, at)
		}
	}
	countEvents := func(want int) {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from events where type = 'deploy.recorded' and issue_key = $1`, issue).Scan(&count); err != nil || count != want {
			t.Fatalf("deploy events = %d, %v, want %d", count, err, want)
		}
	}
	pass(2)
	current(fmt.Sprintf("%040d", 200), base.Add(2*time.Hour))
	countEvents(0)
	pass(0)
	seedDeployRun(t, ctx, pool, 300, base, base.Add(3*time.Hour), DeliveryJobConclusionSuccess)
	pass(1)
	current(fmt.Sprintf("%040d", 300), base.Add(3*time.Hour))
	countEvents(1)
	rerun := base.Add(4 * time.Hour)
	storeDeployRunAttempt(t, ctx, pool, 100, 2, base, rerun.Add(-time.Minute), &rerun, "success")
	storeProductionJobListing(t, ctx, pool, settings, 100, 2, rerun.Add(-time.Minute), &rerun, "success")
	pass(1)
	current(fmt.Sprintf("%040d", 100), base.Add(4*time.Hour))
	countEvents(2)
	var attempt *int
	if err := pool.QueryRow(ctx, `select run_attempt from deploys where source = 'delivery_run' and run_id = 100`).Scan(&attempt); err != nil || attempt == nil || *attempt != 2 {
		t.Fatalf("rerun attempt = %v, %v, want 2", attempt, err)
	}
	third := base.Add(5 * time.Hour)
	storeDeployRunAttempt(t, ctx, pool, 100, 3, base, third.Add(-time.Minute), &third, "success")
	storeProductionJobListing(t, ctx, pool, settings, 100, 3, third.Add(-time.Minute), &third, "success")
	pass(1)
	current(fmt.Sprintf("%040d", 100), base.Add(4*time.Hour))
	countEvents(2)
	seedDeployRun(t, ctx, pool, 400, base, base.Add(6*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := pool.Exec(ctx, `update delivery_runs set head_sha = $1 where repo = 'acme/widgets' and run_id = 400`, fmt.Sprintf("%040d", 100)); err != nil {
		t.Fatal(err)
	}
	pass(1)
	current(fmt.Sprintf("%040d", 100), base.Add(4*time.Hour))
	countEvents(2)
	pass(0)
	// A later different build must not make either already-observed same-build rerun new again.
	seedDeployRun(t, ctx, pool, 500, base, base.Add(7*time.Hour), DeliveryJobConclusionSuccess)
	pass(1)
	current(fmt.Sprintf("%040d", 500), base.Add(7*time.Hour))
	countEvents(3)
	pass(0)
	countEvents(3)
}

// TestAWorkflowRunKeepsItsKnownOrUnknownAttempt: the run stores the attempt GitHub names for it, and
// its deploy the attempt that ran the production job that passed, each unknown where GitHub names
// none. A re-run of a run's failed jobs alone runs its passed production job no more: GitHub lists
// that job under the re-run's attempt with the times of the attempt that ran it, which started
// before the re-run did. Where GitHub gives a re-run no run_started_at, its start is unknown, so a
// job listed under it may be one it kept, and the deploy's attempt is unknown.
func TestAWorkflowRunKeepsItsKnownOrUnknownAttempt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, runAttempt, jobAttempt string
		wantRun, wantDeploy          *int
	}{
		{"absent", "", "", nil, nil},
		{"second attempt", `,"run_attempt":2,"run_started_at":"2026-11-20T00:20:00Z"`, `,"run_attempt":2`, new(2), new(2)},
		{"a second attempt that did not run the production job again", `,"run_attempt":2,"run_started_at":"2026-11-20T02:00:00Z"`,
			`,"run_attempt":2`, new(2), new(1)},
		{"a second attempt with no start", `,"run_attempt":2`, `,"run_attempt":2`, new(2), nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			var item workflowRunItem
			body := fmt.Sprintf(`{"id":700,"head_sha":%q,"head_branch":"main","created_at":"2026-11-20T00:00:00Z"%s}`, fmt.Sprintf("%040d", 700), test.runAttempt)
			if err := json.Unmarshal([]byte(body), &item); err != nil {
				t.Fatal(err)
			}
			run := StoredRun("acme/widgets", DeliveryRunKindDeploy, fetchedRunFromItem(item))
			if err := UpsertRun(ctx, pool, run); err != nil {
				t.Fatal(err)
			}
			stored, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = 'acme/widgets' and run_id = 700`))
			if err != nil {
				t.Fatal(err)
			}
			if !sameAttempt(stored.RunAttempt, test.wantRun) {
				t.Fatalf("stored attempt = %s, want %s", deployAttemptText(stored.RunAttempt), deployAttemptText(test.wantRun))
			}
			fetched, _, err := DecodeJobsPage(fmt.Appendf(nil, `{"total_count":1,"jobs":[{"name":%q%s,"status":"completed","conclusion":"success","started_at":"2026-11-20T00:30:00Z","completed_at":"2026-11-20T01:00:00Z"}]}`,
				settings.Production().JobNames[0], test.jobAttempt))
			if err != nil {
				t.Fatal(err)
			}
			if err := UpsertRunJobs(ctx, pool, "acme/widgets", 700, RunJobs("acme/widgets", 700, fetched, settings.Production()), true); err != nil {
				t.Fatal(err)
			}
			if _, err := RecordProductionDeploys(ctx, pool, settings); err != nil {
				t.Fatal(err)
			}
			deploys, err := CurrentDeploys(ctx, pool, "acme/widgets")
			if err != nil || len(deploys) != 1 {
				t.Fatalf("deploy record = %+v, %v", deploys, err)
			}
			if got := deploys[0].RunAttempt; !sameAttempt(got, test.wantDeploy) {
				t.Fatalf("deploy attempt = %s, want %s", deployAttemptText(got), deployAttemptText(test.wantDeploy))
			}
			wire, err := json.Marshal(deploys[0])
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(wire, &decoded); err != nil {
				t.Fatal(err)
			}
			value, present := decoded["run_attempt"]
			if !present || test.wantDeploy == nil && value != nil || test.wantDeploy != nil && value != float64(*test.wantDeploy) {
				t.Fatalf("daemon's run_attempt field = %s, want explicit null or attempt %v", wire, test.wantDeploy)
			}
		})
	}
}

// TestADeployNamesTheAttemptWhoseProductionJobPassed: a run's deploy names the attempt whose
// production job passed, with that job's commit and completion. A re-run's request, its running
// production job, its failed one and a listing of an earlier attempt that lands late each record
// nothing; the re-run's own passing production job alone moves the deploy to its attempt, and a
// re-run of the failed jobs alone, which runs the production job no more, or a re-run that skips
// it, moves nothing. A deploy recorded before its job named an attempt takes the attempt a later
// listing names, keeps its deployed_at, and owes no deploy.recorded event for it.
func TestADeployNamesTheAttemptWhoseProductionJobPassed(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	firstDone, rerun, rerunDone := created.Add(10*time.Minute), created.Add(time.Hour), created.Add(70*time.Minute)
	for _, test := range []struct {
		name  string
		steps func(r deployAttemptRig)
	}{
		{"a re-run whose production job fails", func(r deployAttemptRig) {
			r.run(100, 1, created, &firstDone, "success")
			r.job(100, 1, created, &firstDone, "success")
			r.record(1)
			r.deploy(100, 1, firstDone, firstDone)
			// Once another build is current, a write of run 100's deploy would owe its
			// deploy.recorded events again (deploy checks it owes none).
			otherDone := firstDone.Add(10 * time.Minute)
			r.run(200, 1, created, &otherDone, "success")
			r.job(200, 1, created, &otherDone, "success")
			r.record(1)
			r.run(100, 2, rerun, nil, "")
			r.record(0)
			r.deploy(100, 1, firstDone, firstDone)
			r.job(100, 2, rerun, nil, "")
			r.record(0)
			r.deploy(100, 1, firstDone, firstDone)
			r.job(100, 2, rerun, &rerunDone, "failure")
			r.run(100, 2, rerun, &rerunDone, "failure")
			r.record(0)
			r.deploy(100, 1, firstDone, firstDone)
			r.job(100, 1, created, &firstDone, "success")
			r.record(0)
			r.deploy(100, 1, firstDone, firstDone)
		}},
		{"a re-run whose production job passes", func(r deployAttemptRig) {
			r.run(300, 1, created, &firstDone, "success")
			r.job(300, 1, created, &firstDone, "success")
			r.record(1)
			r.run(300, 2, rerun, nil, "")
			r.record(0)
			r.deploy(300, 1, firstDone, firstDone)
			r.job(300, 2, rerun, &rerunDone, "success")
			r.run(300, 2, rerun, &rerunDone, "success")
			r.record(1)
			r.deploy(300, 2, rerunDone, firstDone)
			r.job(300, 1, created, &firstDone, "success")
			r.record(0)
			r.deploy(300, 2, rerunDone, firstDone)
		}},
		{"attempt 1's production job lands after attempt 2 was requested", func(r deployAttemptRig) {
			r.run(400, 2, rerun, nil, "")
			r.job(400, 1, created, &firstDone, "success")
			r.record(1)
			r.deploy(400, 1, firstDone, firstDone)
			r.job(400, 2, rerun, nil, "")
			r.record(0)
			r.deploy(400, 1, firstDone, firstDone)
			r.job(400, 2, rerun, &rerunDone, "failure")
			r.record(0)
			r.deploy(400, 1, firstDone, firstDone)
		}},
		{"attempt 1's finished production job lands after attempt 2's running one", func(r deployAttemptRig) {
			r.run(500, 2, rerun, nil, "")
			r.job(500, 2, rerun, nil, "")
			r.job(500, 1, created, &firstDone, "success")
			r.record(1)
			r.deploy(500, 1, firstDone, firstDone)
		}},
		{"a deploy recorded before its production job named its attempt", func(r deployAttemptRig) {
			seedDeployRun(r.t, r.ctx, r.pool, 600, created, firstDone, DeliveryJobConclusionSuccess)
			otherDone := firstDone.Add(10 * time.Minute)
			r.run(700, 1, created, &otherDone, "success")
			r.job(700, 1, created, &otherDone, "success")
			r.record(2)
			r.job(600, 1, created, &firstDone, "success")
			r.record(1)
			r.deploy(600, 1, firstDone, firstDone)
		}},
		// GitHub lists a job a re-run of the failed jobs alone kept under the re-run's attempt,
		// with the times of the attempt that ran it.
		{"a re-run of the failed jobs alone keeps attempt 1's production job", func(r deployAttemptRig) {
			r.run(800, 1, created, &firstDone, "failure")
			r.job(800, 1, created, &firstDone, "success")
			r.record(1)
			r.job(800, 2, created, &firstDone, "success")
			r.record(0)
			r.deploy(800, 1, firstDone, firstDone)
			r.run(800, 2, rerun, &rerunDone, "success")
			r.job(800, 2, created, &firstDone, "success")
			r.record(0)
			r.deploy(800, 1, firstDone, firstDone)
		}},
		{"the production job a re-run kept is the first listing of it stored", func(r deployAttemptRig) {
			r.run(900, 2, rerun, nil, "")
			r.job(900, 2, created, &firstDone, "success")
			r.record(1)
			r.deploy(900, 1, firstDone, firstDone)
		}},
		// A re-run that skips the production job lists it with a conclusion and no times.
		{"a re-run that skips the production job", func(r deployAttemptRig) {
			r.run(1000, 1, created, &firstDone, "success")
			r.job(1000, 1, created, &firstDone, "success")
			r.record(1)
			r.run(1000, 2, rerun, &rerunDone, "success")
			r.skipped(1000, 2)
			r.record(0)
			r.deploy(1000, 1, firstDone, firstDone)
		}},
		{"attempt 1's production job lands after a re-run that skipped it", func(r deployAttemptRig) {
			r.run(1100, 2, rerun, &rerunDone, "success")
			r.skipped(1100, 2)
			r.job(1100, 1, created, &firstDone, "success")
			r.record(1)
			r.deploy(1100, 1, firstDone, firstDone)
		}},
		{"a production job a re-run kept, first seen while the run still names attempt 1", func(r deployAttemptRig) {
			r.run(1200, 1, created, &firstDone, "failure")
			r.job(1200, 2, created, &firstDone, "success")
			r.run(1200, 2, rerun, &rerunDone, "success")
			r.record(1)
			r.deploy(1200, 1, firstDone, firstDone)
		}},
		{"a later attempt's failed job replaces the pass before the deploy is recorded", func(r deployAttemptRig) {
			r.run(1300, 1, created, &firstDone, "success")
			r.job(1300, 1, created, &firstDone, "success")
			r.run(1300, 2, rerun, &rerunDone, "failure")
			r.job(1300, 2, rerun, &rerunDone, "failure")
			r.record(1)
			r.deploy(1300, 1, firstDone, firstDone)
		}},
		{"a listing of attempt 3 that lands after attempt 4 passed", func(r deployAttemptRig) {
			third, fourth := rerun.Add(time.Hour), rerun.Add(2*time.Hour)
			fourthDone := fourth.Add(10 * time.Minute)
			r.run(1400, 1, created, &firstDone, "failure")
			r.run(1400, 2, rerun, &rerunDone, "failure")
			r.run(1400, 3, third, &fourth, "failure")
			r.run(1400, 4, fourth, &fourthDone, "success")
			r.job(1400, 4, fourth, &fourthDone, "success")
			r.record(1)
			r.deploy(1400, 4, fourthDone, fourthDone)
			r.job(1400, 3, created, &firstDone, "success")
			r.record(0)
			r.deploy(1400, 4, fourthDone, fourthDone)
		}},
		{"a new URL keeps the attempt a deploy named when its job names none", func(r deployAttemptRig) {
			seedDeployRun(r.t, r.ctx, r.pool, 1500, created, firstDone, DeliveryJobConclusionSuccess)
			r.record(1)
			if _, err := r.pool.Exec(r.ctx, `update deploys set run_attempt = 1 where source = 'delivery_run' and run_id = 1500`); err != nil {
				r.t.Fatal(err)
			}
			if _, err := r.pool.Exec(r.ctx, `update delivery_runs set url = 'https://github.com/acme/gadgets/actions/runs/1500' where run_id = 1500`); err != nil {
				r.t.Fatal(err)
			}
			r.record(1)
			r.deploy(1500, 1, firstDone, firstDone)
		}},
		// A run at the current build's commit keeps that build's deployed_at, before its own
		// completion; once another build is current, a listing that names its unknown attempt
		// renames the deploy alone.
		{"a deploy renamed by its attempt alone keeps a deployed_at before its completion", func(r deployAttemptRig) {
			otherDone, laterDone := firstDone.Add(10*time.Minute), firstDone.Add(20*time.Minute)
			seedDeployRun(r.t, r.ctx, r.pool, 1600, created, firstDone, DeliveryJobConclusionSuccess)
			r.record(1)
			seedDeployRun(r.t, r.ctx, r.pool, 1700, created, otherDone, DeliveryJobConclusionSuccess)
			if _, err := r.pool.Exec(r.ctx, `update delivery_runs set head_sha = $1 where repo = 'acme/widgets' and run_id = 1700`, fmt.Sprintf("%040d", 1600)); err != nil {
				r.t.Fatal(err)
			}
			r.record(1)
			r.deployOf(1700, 1600, nil, otherDone, firstDone)
			r.run(1800, 1, created, &laterDone, "success")
			r.job(1800, 1, created, &laterDone, "success")
			if _, err := RecordProductionDeploys(r.ctx, r.pool, r.settings); err != nil {
				r.t.Fatal(err)
			}
			r.job(1700, 1, created, &otherDone, "success")
			r.record(1)
			r.deployOf(1700, 1600, new(1), otherDone, firstDone)
		}},
		// A re-run of the failed jobs alone lists the production job attempt 2 ran under attempt 3,
		// with attempt 2's times: every earlier attempt's start is known, so the job ran in the
		// latest attempt that started before it.
		{"a production job kept under attempt 3 names the attempt that ran it", func(r deployAttemptRig) {
			jobStart, third := rerun.Add(5*time.Minute), rerun.Add(time.Hour)
			r.run(1900, 1, created, &firstDone, "failure")
			r.run(1900, 2, rerun, &rerunDone, "failure")
			r.run(1900, 3, third, nil, "")
			r.job(1900, 3, jobStart, &rerunDone, "success")
			r.record(1)
			r.deploy(1900, 2, rerunDone, rerunDone)
		}},
		// GitHub names a re-run's attempt on its run once the re-run is requested, before the attempt
		// starts or lists a job, whichever run_started_at it then reports.
		{"a requested re-run moves nothing", func(r deployAttemptRig) {
			r.run(2000, 1, created, &firstDone, "success")
			r.job(2000, 1, created, &firstDone, "success")
			r.record(1)
			r.deploy(2000, 1, firstDone, firstDone)
			for _, started := range []time.Time{created, rerun} {
				r.run(2000, 2, started, nil, "queued")
				r.record(0)
				r.deploy(2000, 1, firstDone, firstDone)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			test.steps(deployAttemptRig{t: t, ctx: ctx, pool: pool, settings: seedDeliverySettings(t, ctx, pool), created: created})
		})
	}
}

// deployAttemptRig writes the attempts of deploy runs of acme/widgets as the intake writes GitHub's
// answers, and reads the deploys RecordProductionDeploys makes of them.
type deployAttemptRig struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	settings DeliverySettings
	created  time.Time
}

func (r deployAttemptRig) run(id int64, attempt int, started time.Time, done *time.Time, conclusion string) {
	r.t.Helper()
	storeDeployRunAttempt(r.t, r.ctx, r.pool, id, attempt, r.created, started, done, conclusion)
}

func (r deployAttemptRig) job(id int64, attempt int, started time.Time, done *time.Time, conclusion string) {
	r.t.Helper()
	storeProductionJobListing(r.t, r.ctx, r.pool, r.settings, id, attempt, started, done, conclusion)
}

func (r deployAttemptRig) skipped(id int64, attempt int) {
	r.t.Helper()
	fetched, _, err := DecodeJobsPage(fmt.Appendf(nil, `{"total_count":1,"jobs":[{"name":%q,"run_attempt":%d,"head_sha":"%040d","status":"completed",
		"conclusion":"skipped","started_at":null,"completed_at":null,"steps":[]}]}`, r.settings.Production().JobNames[0], attempt, id))
	if err != nil {
		r.t.Fatal(err)
	}
	jobs := RunJobs("acme/widgets", id, fetched, r.settings.Production())
	if err := UpsertRunJobs(r.ctx, r.pool, "acme/widgets", id, jobs, JobsComplete(jobs)); err != nil {
		r.t.Fatalf("store attempt %d's skipped production job of run %d: %v", attempt, id, err)
	}
}

// record runs RecordProductionDeploys and requires it to write want deploys.
func (r deployAttemptRig) record(want int) {
	r.t.Helper()
	if got, err := RecordProductionDeploys(r.ctx, r.pool, r.settings); err != nil || got != want {
		r.t.Fatalf("record production deploys = %d, %v, want %d", got, err, want)
	}
}

// deploy requires run id's deploy to name attempt, the run's commit, the production job's
// completion at done and deployed_at, and to owe no deploy.recorded event.
func (r deployAttemptRig) deploy(id int64, attempt int, done, deployed time.Time) {
	r.t.Helper()
	r.deployOf(id, id, &attempt, done, deployed)
}

// deployOf is deploy for a run at the commit of run commitOf, whose deploy names attempt, unknown
// where attempt is nil.
func (r deployAttemptRig) deployOf(id, commitOf int64, attempt *int, done, deployed time.Time) {
	r.t.Helper()
	var got *int
	var commit string
	var completed, at time.Time
	var owes bool
	if err := r.pool.QueryRow(r.ctx, `select run_attempt, commit_sha, run_completed_at, deployed_at, fanned_out_at is null from deploys
		where source = 'delivery_run' and run_id = $1`, id).Scan(&got, &commit, &completed, &at, &owes); err != nil {
		r.t.Fatalf("read the deploy of run %d: %v", id, err)
	}
	if !sameAttempt(got, attempt) || commit != fmt.Sprintf("%040d", commitOf) || !completed.Equal(done) || !at.Equal(deployed) || owes {
		r.t.Fatalf("deploy of run %d names attempt %s, commit %s, completion %s, deployed_at %s, owing events %v; want attempt %s, commit %040d, completion %s, deployed_at %s, owing none",
			id, deployAttemptText(got), commit, completed, at, owes, deployAttemptText(attempt), commitOf, done, deployed)
	}
}

// storeDeployRunAttempt stores attempt of deploy run id of acme/widgets on main as the intake stores
// GitHub's answer for the run (fetchedRunFromItem, StoredRun, UpsertRun): created at created, the
// attempt started at started, and completed with conclusion at done; where done is nil it has not
// ended, and conclusion is GitHub's status of it, in_progress where empty.
// A re-run runs at its run's commit, so every attempt of run id is at commit id.
func storeDeployRunAttempt(t *testing.T, ctx context.Context, pool *store.Pool, id int64, attempt int, created, started time.Time, done *time.Time, conclusion string) {
	t.Helper()
	status, updated, concluded := cmp.Or(conclusion, "in_progress"), started, "null"
	if done != nil {
		status, updated, concluded = "completed", *done, strconv.Quote(conclusion)
	}
	var item workflowRunItem
	if err := json.Unmarshal(fmt.Appendf(nil, `{"id":%d,"run_attempt":%d,"head_sha":"%040d","head_branch":"main","event":"push",
		"html_url":"https://github.com/acme/widgets/actions/runs/%d","status":%q,"conclusion":%s,"created_at":%q,"run_started_at":%q,"updated_at":%q}`,
		id, attempt, id, id, status, concluded, created.Format(time.RFC3339), started.Format(time.RFC3339), updated.Format(time.RFC3339)), &item); err != nil {
		t.Fatal(err)
	}
	if err := UpsertRun(ctx, pool, StoredRun("acme/widgets", DeliveryRunKindDeploy, fetchedRunFromItem(item))); err != nil {
		t.Fatalf("store attempt %d of run %d: %v", attempt, id, err)
	}
}

// storeProductionJobListing stores a listing of run id that holds its production job as GitHub
// lists it (DecodeJobsPage, RunJobs, UpsertRunJobs): run in attempt, started at started, and
// finished with conclusion at done, or running where done is nil.
func storeProductionJobListing(t *testing.T, ctx context.Context, pool *store.Pool, settings DeliverySettings, id int64, attempt int, started time.Time, done *time.Time, conclusion string) {
	t.Helper()
	status, completed, concluded := "in_progress", "null", "null"
	if done != nil {
		status, completed, concluded = "completed", strconv.Quote(done.Format(time.RFC3339)), strconv.Quote(conclusion)
	}
	fetched, _, err := DecodeJobsPage(fmt.Appendf(nil, `{"total_count":1,"jobs":[{"name":%q,"run_attempt":%d,"head_sha":"%040d","status":%q,
		"conclusion":%s,"started_at":%q,"completed_at":%s,"steps":[]}]}`,
		settings.Production().JobNames[0], attempt, id, status, concluded, started.Format(time.RFC3339), completed))
	if err != nil {
		t.Fatal(err)
	}
	jobs := RunJobs("acme/widgets", id, fetched, settings.Production())
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, jobs, JobsComplete(jobs)); err != nil {
		t.Fatalf("store attempt %d's production job of run %d: %v", attempt, id, err)
	}
}

func sameAttempt(got, want *int) bool {
	return (got == nil) == (want == nil) && (want == nil || *got == *want)
}

func deployAttemptText(attempt *int) string {
	if attempt == nil {
		return "unknown"
	}
	return strconv.Itoa(*attempt)
}

// TestADeployOfTwoProductionJobsKeepsTheFirstToPass: where the settings name two production jobs
// and one run holds both, the run's deploy is the first of them to pass (Production.Job), and the
// second one's later pass names no new deploy. Run 100's first job passes, then a newer build, run
// 200, passes its first job and is the current deploy; run 100's second job then passes. Run 200
// stays the current deploy, and run 100's deploy keeps its first job's completion and owes no
// deploy.recorded event: the older build is not deployed again.
func TestADeployOfTwoProductionJobsKeepsTheFirstToPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	us, eu := "widgets-release / us", "widgets-release / eu"
	settings, err := PutSettings(ctx, pool, DeliverySettings{
		DeployRepo:           "acme/widgets",
		DeployWorkflowPath:   ".github/workflows/deploy.yml",
		ProductionJobNames:   []string{us, eu},
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors:    []string{"octocat"},
		ExcludedRepos:        []string{},
	}, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return created.Add(time.Duration(minutes) * time.Minute) }
	storeRun := func(id int64, start time.Time) {
		t.Helper()
		var item workflowRunItem
		if err := json.Unmarshal(fmt.Appendf(nil, `{"id":%d,"run_attempt":1,"head_sha":"%040d","head_branch":"main","event":"push",
			"html_url":"https://github.com/acme/widgets/actions/runs/%d","status":"in_progress","conclusion":null,
			"created_at":%q,"run_started_at":%q,"updated_at":%q}`, id, id, id, start.Format(time.RFC3339), start.Format(time.RFC3339), start.Format(time.RFC3339)), &item); err != nil {
			t.Fatal(err)
		}
		if err := UpsertRun(ctx, pool, StoredRun("acme/widgets", DeliveryRunKindDeploy, fetchedRunFromItem(item))); err != nil {
			t.Fatalf("store run %d: %v", id, err)
		}
	}
	type listed struct {
		name    string
		started time.Time
		done    *time.Time
	}
	storeListing := func(id int64, jobs ...listed) {
		t.Helper()
		var items []string
		for _, job := range jobs {
			status, conclusion, completed := "in_progress", "null", "null"
			if job.done != nil {
				status, conclusion, completed = "completed", `"success"`, fmt.Sprintf("%q", job.done.Format(time.RFC3339))
			}
			items = append(items, fmt.Sprintf(`{"name":%q,"run_attempt":1,"head_sha":"%040d","status":%q,"conclusion":%s,"started_at":%q,"completed_at":%s,"steps":[]}`,
				job.name, id, status, conclusion, job.started.Format(time.RFC3339), completed))
		}
		fetched, _, err := DecodeJobsPage(fmt.Appendf(nil, `{"total_count":%d,"jobs":[%s]}`, len(jobs), strings.Join(items, ",")))
		if err != nil {
			t.Fatal(err)
		}
		rows := RunJobs("acme/widgets", id, fetched, settings.Production())
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, rows, JobsComplete(rows)); err != nil {
			t.Fatalf("store the jobs of run %d: %v", id, err)
		}
	}
	record := func(want int) {
		t.Helper()
		if got, err := RecordProductionDeploys(ctx, pool, settings); err != nil || got != want {
			t.Fatalf("record production deploys = %d, %v, want %d", got, err, want)
		}
	}

	usDone100, usDone200, euDone100 := at(5), at(7), at(9)
	storeRun(100, created)
	storeListing(100, listed{us, at(1), &usDone100}, listed{eu, at(1), nil})
	record(1)
	storeRun(200, at(2))
	storeListing(200, listed{us, at(3), &usDone200}, listed{eu, at(3), nil})
	record(1)
	storeListing(100, listed{us, at(1), &usDone100}, listed{eu, at(1), &euDone100})
	if _, err := RecordProductionDeploys(ctx, pool, settings); err != nil {
		t.Fatal(err)
	}

	var completed, deployed time.Time
	var owes bool
	if err := pool.QueryRow(ctx, `select run_completed_at, deployed_at, fanned_out_at is null from deploys
		where source = 'delivery_run' and run_id = 100`).Scan(&completed, &deployed, &owes); err != nil {
		t.Fatal(err)
	}
	if !completed.Equal(usDone100) || !deployed.Equal(usDone100) || owes {
		t.Errorf("run 100's deploy = completion %s, deployed %s, owing deploy.recorded %v; want completion and deployed_at %s (its first production job to pass), owing none",
			completed, deployed, owes, usDone100)
	}
	current, err := currentDeploy(ctx, pool, "acme/widgets", "delivery")
	if err != nil {
		t.Fatal(err)
	}
	if current.RunID == nil || *current.RunID != 200 {
		t.Errorf("the current deploy is run %v at %s, want run 200: run 100's second production job does not deploy the older build again",
			current.RunID, current.DeployedAt)
	}
}

// TestAListingReadUnderAnOlderRuleDoesNotDeployWhatTheCurrentRuleRefuses: the job intake keeps
// the production rule of the moment it scheduled a read, so a read scheduled before the settings
// named the apply step writes the production job as passed with no apply step. The run's end is
// then read under the current rule, which finds the apply step skipped: the job applied nothing,
// and the deploy pass that follows records no deploy.
func TestAListingReadUnderAnOlderRuleDoesNotDeployWhatTheCurrentRuleRefuses(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	step := "Run ./.github/actions/apply"
	settings, err := PutSettings(ctx, pool, DeliverySettings{
		DeployRepo:              "acme/widgets",
		DeployWorkflowPath:      ".github/workflows/deploy.yml",
		ProductionJobNames:      []string{"widgets-release / widgets-release"},
		ProductionApplyStepName: &step,
		PRChecksWorkflowPath:    ".github/workflows/pr-checks.yml",
		PopulationAuthors:       []string{"octocat"},
		ExcludedRepos:           []string{},
	}, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	older := settings.Production()
	older.ApplyStep = nil
	var item workflowRunItem
	if err := json.Unmarshal([]byte(`{"id":100,"run_attempt":1,"head_sha":"0000000000000000000000000000000000000100","head_branch":"main",
		"event":"push","html_url":"https://github.com/acme/widgets/actions/runs/100","status":"completed","conclusion":"success",
		"created_at":"2026-12-15T12:00:00Z","run_started_at":"2026-12-15T12:00:00Z","updated_at":"2026-12-15T12:30:00Z"}`), &item); err != nil {
		t.Fatal(err)
	}
	if err := UpsertRun(ctx, pool, StoredRun("acme/widgets", DeliveryRunKindDeploy, fetchedRunFromItem(item))); err != nil {
		t.Fatal(err)
	}
	fetched, _, err := DecodeJobsPage([]byte(`{"total_count":1,"jobs":[{"name":"widgets-release / widgets-release","run_attempt":1,
		"head_sha":"0000000000000000000000000000000000000100","status":"completed","conclusion":"success",
		"started_at":"2026-12-15T12:05:00Z","completed_at":"2026-12-15T12:10:00Z",
		"steps":[{"name":"Run ./.github/actions/apply","status":"completed","conclusion":"skipped","number":2}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []Production{older, settings.Production()} {
		rows := RunJobs("acme/widgets", 100, fetched, rule)
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", 100, rows, JobsComplete(rows)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := RecordProductionDeploys(ctx, pool, settings); err != nil {
		t.Fatal(err)
	}
	var deploys int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where source = 'delivery_run' and run_id = 100`).Scan(&deploys); err != nil {
		t.Fatal(err)
	}
	if deploys != 0 {
		t.Errorf("run 100 has %d deploys, want none: under the current rule its production job's apply step was skipped", deploys)
	}
}

// TestADeployNamesTheLatestAttemptsFirstProductionJobToPass: where the settings name two production
// jobs, a run's deploy is the first of them to pass within the latest attempt that ran a passing
// one, whatever an earlier attempt's jobs completed first and whatever the later one completed last.
func TestADeployNamesTheLatestAttemptsFirstProductionJobToPass(t *testing.T) {
	t.Parallel()
	us, eu := "widgets-release / us", "widgets-release / eu"
	created := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return created.Add(time.Duration(minutes) * time.Minute) }
	done := func(minutes int) *time.Time { return new(at(minutes)) }
	for _, test := range []struct {
		name  string
		steps func(r deployAttemptRig)
	}{
		// The re-run kept us, which attempt 1 ran, and ran eu again.
		{"a re-run of the failed jobs alone whose production job passes", func(r deployAttemptRig) {
			r.run(100, 1, created, done(10), "failure")
			storeRunListing(r.t, r.ctx, r.pool, r.settings.Production(), 100, 1,
				listedJob{name: us, started: at(1), done: done(5), conclusion: "success"},
				listedJob{name: eu, started: at(1), done: done(6), conclusion: "failure"})
			r.record(1)
			r.deploy(100, 1, at(5), at(5))
			r.run(100, 2, at(20), done(30), "success")
			storeRunListing(r.t, r.ctx, r.pool, r.settings.Production(), 100, 2,
				listedJob{name: us, started: at(1), done: done(5), conclusion: "success"},
				listedJob{name: eu, started: at(21), done: done(25), conclusion: "success"})
			r.record(1)
			r.deploy(100, 2, at(25), at(5))
		}},
		{"a re-run of every job, whose second production job passes first", func(r deployAttemptRig) {
			r.run(200, 1, created, done(10), "success")
			storeRunListing(r.t, r.ctx, r.pool, r.settings.Production(), 200, 1,
				listedJob{name: us, started: at(1), done: done(5), conclusion: "success"},
				listedJob{name: eu, started: at(1), done: done(6), conclusion: "success"})
			r.record(1)
			r.deploy(200, 1, at(5), at(5))
			r.run(200, 2, at(20), done(30), "success")
			storeRunListing(r.t, r.ctx, r.pool, r.settings.Production(), 200, 2,
				listedJob{name: us, started: at(21), done: done(28), conclusion: "success"},
				listedJob{name: eu, started: at(21), done: done(24), conclusion: "success"})
			r.record(1)
			r.deploy(200, 2, at(24), at(5))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			settings.ProductionJobNames = []string{us, eu}
			settings, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"})
			if err != nil {
				t.Fatal(err)
			}
			test.steps(deployAttemptRig{t: t, ctx: ctx, pool: pool, settings: settings, created: created})
		})
	}
}

// TestAListingUnderAnOlderRuleThatLandsLateDeploysNothing: the current rule's read finds the
// production job's apply step skipped, then a listing read under a rule that named no apply step
// lands, as a reconcile pass or a run's end that read the settings before the save writes it, and
// the current rule's read lands again. No deploy pass records the run.
func TestAListingUnderAnOlderRuleThatLandsLateDeploysNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings, write := applyStepRun(t, ctx, pool)
	older := settings.Production()
	older.ApplyStep = nil
	rig := deployAttemptRig{t: t, ctx: ctx, pool: pool, settings: settings}
	for _, rule := range []Production{settings.Production(), older, settings.Production()} {
		write(rule, "skipped")
		rig.record(0)
	}
}

// TestADeployIsNotTakenBackWhenALaterListingFindsItsApplyStepDidNotPass: a deploy recorded from a
// listing read under a rule that named no apply step stays when a listing read under the current
// rule then finds the step skipped. The next deploy pass records nothing, and leaves the deploy's
// attempt, completion, deployed_at and fan-out as they were.
func TestADeployIsNotTakenBackWhenALaterListingFindsItsApplyStepDidNotPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings, write := applyStepRun(t, ctx, pool)
	older := settings.Production()
	older.ApplyStep = nil
	rig := deployAttemptRig{t: t, ctx: ctx, pool: pool, settings: settings}
	completed := time.Date(2026, 12, 15, 12, 10, 0, 0, time.UTC)
	write(older, "skipped")
	rig.record(1)
	rig.deploy(100, 1, completed, completed)
	write(settings.Production(), "skipped")
	rig.record(0)
	rig.deploy(100, 1, completed, completed)
}

// TestADeployNeverMovesBackToAnEarlierAttempt: run 100's attempt 1 deploys with its apply step
// passed, its re-run's attempt 2 is read under a rule that named no apply step and moves the deploy
// to it, and a newer build deploys. A listing under the current rule then finds attempt 2's step
// skipped: attempt 1's execution passes the rule again, yet run 100's deploy stays on attempt 2 and
// owes nothing, since moving it back would deploy the older build a second time.
func TestADeployNeverMovesBackToAnEarlierAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const step = "Run ./.github/actions/apply"
	settings := seedDeliverySettings(t, ctx, pool)
	settings.ProductionApplyStepName = new(step)
	settings, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	older := settings.Production()
	older.ApplyStep = nil
	created := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return created.Add(time.Duration(minutes) * time.Minute) }
	done := func(minutes int) *time.Time { return new(at(minutes)) }
	job := func(started, finished int, stepConclusion string) listedJob {
		return listedJob{name: settings.ProductionJobNames[0], started: at(started), done: done(finished), conclusion: "success",
			step: step, stepConclusion: stepConclusion}
	}
	r := deployAttemptRig{t: t, ctx: ctx, pool: pool, settings: settings, created: created}
	r.run(100, 1, created, done(10), "success")
	storeRunListing(t, ctx, pool, settings.Production(), 100, 1, job(1, 5, "success"))
	r.record(1)
	r.deploy(100, 1, at(5), at(5))
	r.run(100, 2, at(20), done(30), "success")
	storeRunListing(t, ctx, pool, older, 100, 2, job(21, 25, "skipped"))
	r.record(1)
	r.deploy(100, 2, at(25), at(5))
	r.run(200, 1, at(40), done(50), "success")
	storeRunListing(t, ctx, pool, settings.Production(), 200, 1, job(41, 45, "success"))
	r.record(1)
	storeRunListing(t, ctx, pool, settings.Production(), 100, 2, job(21, 25, "skipped"))
	r.record(0)
	r.deploy(100, 2, at(25), at(5))
}

// TestARunningJobsUnconcludedApplyStepIsNoFactOnceTheJobFinished: a listing of the production job
// while it runs reads the apply step with no conclusion yet. Whether the listing that finishes the
// job lands first under a rule that named no step, or that running listing lands after it, the
// current rule's listing of the finished job, which finds the step passed, deploys the run.
func TestARunningJobsUnconcludedApplyStepIsNoFactOnceTheJobFinished(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		writes func(current, older Production, write func(Production, string))
	}{
		{"the listing that finishes the job is read under an older rule", func(current, older Production, write func(Production, string)) {
			write(current, "")
			write(older, "success")
			write(current, "success")
		}},
		{"a listing of the running job lands after the job finished", func(current, older Production, write func(Production, string)) {
			write(older, "success")
			write(current, "")
			write(current, "success")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings, write := applyStepRun(t, ctx, pool)
			older := settings.Production()
			older.ApplyStep = nil
			test.writes(settings.Production(), older, write)
			rig := deployAttemptRig{t: t, ctx: ctx, pool: pool, settings: settings}
			completed := time.Date(2026, 12, 15, 12, 10, 0, 0, time.UTC)
			rig.record(1)
			rig.deploy(100, 1, completed, completed)
		})
	}
}

// applyStepRun saves settings that name an apply step, and stores attempt 1 of run 100 of
// acme/widgets, ended. It returns the settings and a write of the run's listing under a rule: its
// production job started at 12:05 and, where stepConclusion is set, passed at 12:10 with that step
// concluded with stepConclusion, or else still runs, the step with it.
func applyStepRun(t *testing.T, ctx context.Context, pool *store.Pool) (DeliverySettings, func(Production, string)) {
	t.Helper()
	const step = "Run ./.github/actions/apply"
	settings := seedDeliverySettings(t, ctx, pool)
	settings.ProductionApplyStepName = new(step)
	settings, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)
	completed := started.Add(5 * time.Minute)
	storeDeployRunAttempt(t, ctx, pool, 100, 1, started.Add(-5*time.Minute), started.Add(-5*time.Minute), &completed, "success")
	return settings, func(rule Production, stepConclusion string) {
		t.Helper()
		job := listedJob{name: settings.ProductionJobNames[0], started: started, step: step}
		if stepConclusion != "" {
			job.done, job.conclusion, job.stepConclusion = &completed, "success", stepConclusion
		}
		storeRunListing(t, ctx, pool, rule, 100, 1, job)
	}
}

// listedJob is one job of a GitHub jobs listing: started at started, and finished with conclusion
// at done, or running where done is nil, with one step named step where step is set, concluded with
// stepConclusion or running where it is empty.
type listedJob struct {
	name                 string
	started              time.Time
	done                 *time.Time
	conclusion           string
	step, stepConclusion string
}

// storeRunListing stores a listing of attempt of run id of acme/widgets that holds jobs, as the
// intake stores GitHub's answer under rule (DecodeJobsPage, RunJobs, UpsertRunJobs).
func storeRunListing(t *testing.T, ctx context.Context, pool *store.Pool, rule Production, id int64, attempt int, jobs ...listedJob) {
	t.Helper()
	items := make([]map[string]any, len(jobs))
	for i, job := range jobs {
		item := map[string]any{"name": job.name, "run_attempt": attempt, "head_sha": fmt.Sprintf("%040d", id), "status": "in_progress",
			"conclusion": nil, "started_at": job.started.Format(time.RFC3339), "completed_at": nil, "steps": []map[string]any{}}
		if job.done != nil {
			item["status"], item["conclusion"], item["completed_at"] = "completed", job.conclusion, job.done.Format(time.RFC3339)
		}
		if job.step != "" {
			step := map[string]any{"name": job.step, "status": "in_progress", "conclusion": nil, "number": 1}
			if job.stepConclusion != "" {
				step["status"], step["conclusion"] = "completed", job.stepConclusion
			}
			item["steps"] = []map[string]any{step}
		}
		items[i] = item
	}
	body, err := json.Marshal(map[string]any{"total_count": len(jobs), "jobs": items})
	if err != nil {
		t.Fatal(err)
	}
	fetched, _, err := DecodeJobsPage(body)
	if err != nil {
		t.Fatal(err)
	}
	rows := RunJobs("acme/widgets", id, fetched, rule)
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, rows, JobsComplete(rows)); err != nil {
		t.Fatalf("store attempt %d's listing of run %d: %v", attempt, id, err)
	}
}
