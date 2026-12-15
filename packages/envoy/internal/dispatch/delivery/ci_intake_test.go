package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciLane is one test's CI lane on its own JetStream account and database: the stream and the pull
// durable the hub's provisioning makes, the client that stores deliveries as the webhook listener
// stores them, and the CI intake under test, on a client of its own, pulling from the durable.
type ciLane struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	client *bus.Client
}

// ciLaneDuplicateWindow is the test stream's duplicate window: nats-server's least, so a delivery
// stored again (deliverAgain) waits the least for the stream to take it.
const ciLaneDuplicateWindow = 100 * time.Millisecond

// newCILane makes the stream and the durable as the README's "The CI intake" states them. The
// durable's ack wait is an hour, far above the handling of any message here, so no message is
// delivered again before its acknowledgement lands and a count of GitHub calls is the intake's.
func newCILane(t *testing.T) *ciLane {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	lane := &ciLane{t: t, ctx: ctx, pool: pool, client: intakeTestClient(t)}
	if _, err := lane.client.JS().AddStream(&natsgo.StreamConfig{
		Name: ciEventsStream, Subjects: []string{ciSubjectPrefix + ">"}, Storage: natsgo.MemoryStorage,
		Duplicates: ciLaneDuplicateWindow,
	}); err != nil {
		t.Fatalf("make the stream %s: %v", ciEventsStream, err)
	}
	if _, err := lane.client.JS().AddConsumer(ciEventsStream, &natsgo.ConsumerConfig{
		Durable:        ciEventsDurable,
		FilterSubjects: []string{ciSubjectPrefix + "*.*." + ciWorkflowRun, ciSubjectPrefix + "*.*." + ciWorkflowJob},
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        time.Hour,
		MaxDeliver:     -1,
		MaxAckPending:  1,
		DeliverPolicy:  natsgo.DeliverNewPolicy,
	}); err != nil {
		t.Fatalf("make the durable %s: %v", ciEventsDurable, err)
	}
	return lane
}

// start runs a CI intake on the lane until the test ends, routing by the delivery settings the
// database holds now and calling github.
func (l *ciLane) start(github *ciGitHub) {
	l.t.Helper()
	intake := newCIIntake(tuningFor(l.t), intakeTestClient(l.t), l.pool, github.newTestClient(), events.NewBroker(), loadedSettingsCache(l.t, l.ctx, l.pool))
	runCtx, cancel := context.WithCancel(l.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(runCtx)
	}()
	l.t.Cleanup(func() {
		cancel()
		testwait.Receive(l.t, "the CI intake's Run to return once its context ended", done)
	})
}

// ciDelivery is GitHub delivery guid of body on subject as the webhook listener stores it on the CI
// lane: the body whole in an envelope of source github keyed github.<guid>, on subject, under that
// key as its message id.
func ciDelivery(t *testing.T, subject, guid string, body map[string]any) *natsgo.Msg {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body of %s: %v", guid, err)
	}
	data, err := json.Marshal(contracts.Envelope{
		EventID: "event-" + guid, Source: "github", SourceEventID: guid, Topic: subject, DedupeKey: "github." + guid,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: subject, Payload: string(raw), TraceID: "trace-" + guid,
	})
	if err != nil {
		t.Fatalf("encode the envelope of %s: %v", guid, err)
	}
	msg := natsgo.NewMsg(subject)
	msg.Data = data
	msg.Header.Set(natsgo.MsgIdHdr, "github."+guid)
	msg.Header.Set(natsgo.ExpectedStreamHdr, ciEventsStream)
	return msg
}

// publish stores msg on the lane's stream and answers whether the stream took it as a duplicate
// of a message its duplicate window holds.
func (l *ciLane) publish(msg *natsgo.Msg) bool {
	l.t.Helper()
	ack, err := l.client.JS().PublishMsg(msg)
	if err != nil {
		l.t.Fatalf("store %s on %s: %v", msg.Header.Get(natsgo.MsgIdHdr), msg.Subject, err)
	}
	return ack.Duplicate
}

// deliver stores acme/widgets's delivery guid of event, carrying body.
func (l *ciLane) deliver(guid, event string, body map[string]any) bool {
	l.t.Helper()
	return l.publish(ciDelivery(l.t, ciSubjectPrefix+"acme.widgets."+event, guid, body))
}

// deliverAgain stores delivery guid again, as GitHub's redelivery of it does once the stream's
// duplicate window has passed: the stream drops a publish of it within the window, so it publishes
// until the stream stores the delivery anew.
func (l *ciLane) deliverAgain(guid, event string, body map[string]any) {
	l.t.Helper()
	testwait.Until(l.t, "the stream to store a delivery again past its duplicate window", func() (bool, bool) {
		duplicate := l.deliver(guid, event, body)
		return duplicate, !duplicate
	})
}

// drained waits for the intake to have answered every message the stream holds: the durable's ack
// floor at the stream's last sequence, with nothing outstanding or pending. The intake answers a
// message only once what it asks for is stored, so its effects are in place by then.
func (l *ciLane) drained() {
	l.t.Helper()
	state := "not read"
	waitFor(l.t, func() bool {
		stream, err := l.client.JS().StreamInfo(ciEventsStream)
		if err != nil {
			state = err.Error()
			return false
		}
		info, err := l.client.JS().ConsumerInfo(ciEventsStream, ciEventsDurable)
		if err != nil {
			state = err.Error()
			return false
		}
		state = fmt.Sprintf("stream last %d, ack floor %d, outstanding %d, pending %d", stream.State.LastSeq, info.AckFloor.Stream, info.NumAckPending, info.NumPending)
		return info.AckFloor.Stream >= stream.State.LastSeq && info.NumAckPending == 0 && info.NumPending == 0
	}, func() string { return "the CI intake has not answered every delivery: " + state })
}

// run is acme/widgets's run runID as delivery_runs holds it; the test fails where it holds none.
func (l *ciLane) run(runID int64) DeliveryRun {
	l.t.Helper()
	run, found, err := storedRun(l.ctx, l.pool, "acme/widgets", runID)
	if err != nil || !found {
		l.t.Fatalf("run %d: stored %t, %v; want it stored", runID, found, err)
	}
	return run
}

// job is the job of run runID named name as delivery_run_jobs holds it; the test fails where it
// holds none.
func (l *ciLane) job(runID int64, name string) DeliveryRunJob {
	l.t.Helper()
	jobs, err := ListRunJobs(l.ctx, l.pool, "acme/widgets", runID)
	if err != nil {
		l.t.Fatalf("list the jobs of run %d: %v", runID, err)
	}
	for _, job := range jobs {
		if job.Name == name {
			return job
		}
	}
	l.t.Fatalf("run %d holds no job %q: %+v", runID, name, jobs)
	return DeliveryRunJob{}
}

// deployedAttempt is the attempt of run runID its recorded deploy names, nil where no deploy was
// recorded of the run.
func (l *ciLane) deployedAttempt(runID int64) *int {
	l.t.Helper()
	var attempt *int
	err := l.pool.QueryRow(l.ctx, `select run_attempt from deploys where source = 'delivery_run' and run_id = $1`, runID).Scan(&attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		l.t.Fatalf("read the deploy of run %d: %v", runID, err)
	}
	return attempt
}

// finalAttempt is the attempt whose final listing of run runID's jobs the row records, nil for none.
func (l *ciLane) finalAttempt(runID int64) *int {
	l.t.Helper()
	var attempt *int
	if err := l.pool.QueryRow(l.ctx, `select jobs_final_attempt from delivery_runs where repo = 'acme/widgets' and run_id = $1`, runID).Scan(&attempt); err != nil {
		l.t.Fatalf("read the final listing of run %d: %v", runID, err)
	}
	return attempt
}

// ciGitHub answers the jobs listing of each run the test sets (answerJobs) and the read of each run
// it sets (answerRun), and 404 for any other, counting each listing and each read of a run. While
// listingsFail is set, every listing answers 502.
type ciGitHub struct {
	*fakeGitHub
	listings     atomic.Int64
	runReads     atomic.Int64
	listingsFail atomic.Bool
	mu           sync.Mutex
	jobs         map[string][]map[string]any
	runs         map[string]map[string]any
}

func newCIGitHub(t *testing.T) *ciGitHub {
	t.Helper()
	f := &ciGitHub{fakeGitHub: newFakeGitHub(t), jobs: map[string][]map[string]any{}, runs: map[string]map[string]any{}}
	f.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		f.listings.Add(1)
		if f.listingsFail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		f.mu.Lock()
		jobs, ok := f.jobs[r.PathValue("id")]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		mustEncode(t, w, map[string]any{"total_count": len(jobs), "jobs": jobs})
	})
	f.handle("GET /repos/acme/widgets/actions/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.runReads.Add(1)
		f.mu.Lock()
		run, ok := f.runs[r.PathValue("id")]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		mustEncode(t, w, run)
	})
	return f
}

func (f *ciGitHub) answerJobs(runID int64, jobs []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs[fmt.Sprint(runID)] = jobs
}

func (f *ciGitHub) answerRun(runID int64, run map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[fmt.Sprint(runID)] = run
}

// calls is the listings, the reads of runs and the installation tokens minted so far.
func (f *ciGitHub) calls() string {
	return fmt.Sprintf("%d listings, %d run reads, %d tokens", f.listings.Load(), f.runReads.Load(), f.tokenMints.Load())
}

const (
	// ciHeadSHA is the commit every run and job here runs at.
	ciHeadSHA = "0123456789abcdef0123456789abcdef01234567"
	// ciProductionJob is the production job seedDeliverySettings names.
	ciProductionJob = "widgets-release / widgets-release"
	// ciApplyStep is the apply step a test configures the production rule with.
	ciApplyStep = "Run ./.github/actions/apply"
)

// ciJobIDs numbers the jobs the tests make, so each has an id of its own as GitHub's do.
var ciJobIDs atomic.Int64

func ciRepository() map[string]any {
	return map[string]any{"full_name": "acme/widgets", "name": "widgets", "owner": map[string]any{"login": "acme"}}
}

// ciStarted is when attempt of a run starts: the first at noon, each later one an hour after the one
// before; each of its jobs starts 5 minutes in and finishes 4 minutes after, and the run ends 30
// minutes in.
func ciStarted(attempt int) time.Time {
	return time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC).Add(time.Duration(attempt-1) * time.Hour)
}

// ciRun is attempt of acme/widgets's deploy run id on main as GitHub's runs API and a workflow_run
// delivery give it, with status and conclusion (nil while it runs).
func ciRun(id int64, attempt int, status string, conclusion any) map[string]any {
	started := ciStarted(attempt)
	return map[string]any{
		"id": id, "run_attempt": attempt, "head_sha": ciHeadSHA, "head_branch": "main", "event": "push",
		"path": ".github/workflows/deploy.yml", "status": status, "conclusion": conclusion,
		"html_url": fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id), "pull_requests": []any{},
		"created_at": ciStarted(1).Format(time.RFC3339), "run_started_at": started.Format(time.RFC3339),
		"updated_at": started.Add(30 * time.Minute).Format(time.RFC3339), "repository": ciRepository(),
		"head_commit": map[string]any{"timestamp": ciStarted(1).Add(-time.Minute).Format(time.RFC3339)}, "run_number": id,
	}
}

func ciRunDelivery(action string, run map[string]any) map[string]any {
	return map[string]any{"action": action, "repository": ciRepository(), "workflow_run": run}
}

// ciChecksRun is attempt of acme/widgets's PR-checks run id of pull request 30, as ciRun gives it.
func ciChecksRun(id int64, attempt int, status string, conclusion any) map[string]any {
	run := ciRun(id, attempt, status, conclusion)
	run["path"], run["event"], run["head_branch"] = ".github/workflows/pr-checks.yml", "pull_request", "feature"
	run["pull_requests"] = []any{map[string]any{"number": 30}}
	return run
}

// ciJob is job name of attempt of run runID as GitHub's jobs listing and a workflow_job delivery
// give it: running where conclusion is "", and finished with it otherwise, with steps.
func ciJob(runID int64, attempt int, name, conclusion string, steps []map[string]any) map[string]any {
	started := ciStarted(attempt).Add(5 * time.Minute)
	id := ciJobIDs.Add(1)
	job := map[string]any{
		"id": id, "run_id": runID, "run_attempt": attempt, "name": name, "head_sha": ciHeadSHA,
		"status": "in_progress", "conclusion": nil, "started_at": started.Format(time.RFC3339), "completed_at": nil,
		"steps": steps, "check_run_url": fmt.Sprintf("https://api.github.com/repos/acme/widgets/check-runs/%d", id),
	}
	if conclusion != "" {
		job["status"], job["conclusion"], job["completed_at"] = "completed", conclusion, started.Add(4*time.Minute).Format(time.RFC3339)
	}
	return job
}

// ciJobDelivery is the body of the workflow_job delivery job's status makes.
func ciJobDelivery(job map[string]any) map[string]any {
	return map[string]any{"action": job["status"], "repository": ciRepository(), "workflow_job": job}
}

// ciApplied is a production job's steps with the apply step concluded conclusion.
func ciApplied(conclusion string) []map[string]any {
	return []map[string]any{
		{"name": "Set up job", "status": "completed", "conclusion": "success"},
		{"name": ciApplyStep, "status": "completed", "conclusion": conclusion},
	}
}

// seedApplyStep saves the delivery settings seedDeliverySettings writes, with the production rule's
// apply step ciApplyStep.
func seedApplyStep(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	settings := seedDeliverySettings(t, ctx, pool)
	settings.ProductionApplyStepName = new(ciApplyStep)
	if _, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"}); err != nil {
		t.Fatalf("set the production apply step: %v", err)
	}
}

// A run's delivery and a burst of thirty finished jobs of it store the run, every job with its
// times, its conclusion and the apply step's conclusion from its own steps, and the deploy its
// production job made, with no call to GitHub; and a pull request's checks run, which GitHub's
// notification lane never relays, is stored with its pull request, and its job from the job's own
// delivery. No job's delivery marks the run's jobs complete.
func TestTheCIIntakeStoresARunAndABurstOfItsJobsFromTheirDeliveriesAlone(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedApplyStep(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	lane.start(github)

	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(500, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciChecksRun(510, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(510, 1, "test / unit", "failure", nil)))
	for i := range 29 {
		lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(500, 1, fmt.Sprintf("build (%d)", i), "success", nil)))
	}
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(500, 1, ciProductionJob, "success", ciApplied("success"))))
	lane.drained()

	if github.listings.Load() != 0 || github.runReads.Load() != 0 || github.tokenMints.Load() != 0 {
		t.Fatalf("GitHub was asked %s, want nothing", github.calls())
	}
	jobs, err := ListRunJobs(lane.ctx, lane.pool, "acme/widgets", 500)
	if err != nil || len(jobs) != 30 {
		t.Fatalf("the jobs of run 500 = %d jobs, %v; want the 30 delivered", len(jobs), err)
	}
	production := lane.job(500, ciProductionJob)
	started, finished := ciStarted(1).Add(5*time.Minute), ciStarted(1).Add(9*time.Minute)
	if production.StartedAt == nil || !production.StartedAt.Equal(started) || production.CompletedAt == nil || !production.CompletedAt.Equal(finished) ||
		production.Conclusion == nil || *production.Conclusion != DeliveryJobConclusionSuccess ||
		production.ApplyStep == nil || *production.ApplyStep != ciApplyStep ||
		production.ApplyStepConclusion == nil || *production.ApplyStepConclusion != DeliveryJobConclusionSuccess {
		t.Fatalf("the production job = %+v, want started %v, finished %v with success, its apply step %q success", production, started, finished, ciApplyStep)
	}
	if readJobsComplete(t, lane.ctx, lane.pool, 500) {
		t.Fatal("jobs_complete = true from job deliveries alone, which say nothing of the jobs still to come")
	}
	if attempt := lane.deployedAttempt(500); attempt == nil || *attempt != 1 {
		t.Fatalf("the deploy of run 500 names attempt %v, want attempt 1", attempt)
	}
	if run := lane.run(510); run.Kind != DeliveryRunKindPRChecks || run.PRNumber == nil || *run.PRNumber != 30 {
		t.Fatalf("run 510 = %+v, want a PR-checks run of pull request 30", run)
	}
	if job := lane.job(510, "test / unit"); job.CompletedAt == nil || !job.CompletedAt.Equal(finished) ||
		job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionFailure {
		t.Fatalf("the checks run's job = %+v, want it finished %v with failure", job, finished)
	}
}

// A delivery the stream holds again, one that arrives after a later one, and one of an attempt the
// run's row has moved past write nothing over what the later deliveries reported: a job finished
// stays finished, a run's row stays at its latest attempt, and the attempt that passed is the one
// deployed. None of it asks GitHub anything.
func TestTheCIIntakeKeepsWhatLaterDeliveriesReportedAgainstDuplicateDelayedAndStaleOnes(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedDeliverySettings(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	lane.start(github)

	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(501, 1, "in_progress", nil)))
	failedGUID, failed := testID(t), ciJobDelivery(ciJob(501, 1, ciProductionJob, "failure", nil))
	lane.deliver(failedGUID, ciWorkflowJob, failed)
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(501, 1, ciProductionJob, "", nil)))
	lane.drained()
	if job := lane.job(501, ciProductionJob); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionFailure || job.CompletedAt == nil {
		t.Fatalf("the production job after its start arrived after its end = %+v, want it finished with failure", job)
	}

	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("requested", ciRun(501, 2, "queued", nil)))
	lane.deliverAgain(failedGUID, ciWorkflowJob, failed)
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(501, 2, ciProductionJob, "success", nil)))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(501, 1, "in_progress", nil)))
	lane.drained()

	if run := lane.run(501); run.RunAttempt == nil || *run.RunAttempt != 2 || run.CompletedAt != nil {
		t.Fatalf("run 501 = %+v, want it at attempt 2, running", run)
	}
	finished := ciStarted(2).Add(9 * time.Minute)
	if job := lane.job(501, ciProductionJob); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionSuccess || job.CompletedAt == nil || !job.CompletedAt.Equal(finished) {
		t.Fatalf("the production job = %+v, want attempt 2's, finished %v with success", job, finished)
	}
	if attempt := lane.deployedAttempt(501); attempt == nil || *attempt != 2 {
		t.Fatalf("the deploy of run 501 names attempt %v, want attempt 2", attempt)
	}
	if github.listings.Load() != 0 || github.runReads.Load() != 0 || github.tokenMints.Load() != 0 {
		t.Fatalf("GitHub was asked %s, want nothing", github.calls())
	}
}

// A first attempt that failed and a second that passed: each completed attempt's delivery makes one
// listing of its jobs, the final read that proves them, and the same delivery stored again lists
// nothing; the second attempt's production job is deployed from its own delivery, before its run
// ends, and the first attempt's is not.
func TestTheCIIntakeListsEachCompletedAttemptsJobsOnceAndDeploysTheAttemptThatPassed(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedDeliverySettings(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	first := []map[string]any{ciJob(502, 1, "build", "success", nil), ciJob(502, 1, ciProductionJob, "failure", nil)}
	github.answerJobs(502, first)
	lane.start(github)

	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("requested", ciRun(502, 1, "queued", nil)))
	for _, job := range first {
		lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(job))
	}
	endedGUID, ended := testID(t), ciRunDelivery("completed", ciRun(502, 1, "completed", "failure"))
	lane.deliver(endedGUID, ciWorkflowRun, ended)
	lane.drained()
	if listings := github.listings.Load(); listings != 1 {
		t.Fatalf("the first attempt's end made %d listings, want 1 (%s)", listings, github.calls())
	}
	if attempt := lane.finalAttempt(502); attempt == nil || *attempt != 1 {
		t.Fatalf("the final listing of run 502 is of attempt %v, want attempt 1", attempt)
	}
	if attempt := lane.deployedAttempt(502); attempt != nil {
		t.Fatalf("a failed production job's run was deployed at attempt %d", *attempt)
	}
	lane.deliverAgain(endedGUID, ciWorkflowRun, ended)
	lane.drained()
	if listings := github.listings.Load(); listings != 1 {
		t.Fatalf("the first attempt's end delivered again made %d listings in all, want the first one alone (%s)", listings, github.calls())
	}

	second := []map[string]any{ciJob(502, 2, "build", "success", nil), ciJob(502, 2, ciProductionJob, "success", nil)}
	github.answerJobs(502, second)
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("requested", ciRun(502, 2, "queued", nil)))
	for _, job := range second {
		lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(job))
	}
	lane.drained()
	if attempt := lane.deployedAttempt(502); attempt == nil || *attempt != 2 {
		t.Fatalf("the deploy of run 502 before its second attempt ended names attempt %v, want attempt 2", attempt)
	}
	if listings := github.listings.Load(); listings != 1 {
		t.Fatalf("the second attempt's jobs made %d listings in all, want the first attempt's alone (%s)", listings, github.calls())
	}

	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("completed", ciRun(502, 2, "completed", "success")))
	lane.drained()
	if listings, reads := github.listings.Load(), github.runReads.Load(); listings != 2 || reads != 0 {
		t.Fatalf("both attempts' ends made %d listings and %d run reads, want 2 and none (%s)", listings, reads, github.calls())
	}
	if attempt := lane.finalAttempt(502); attempt == nil || *attempt != 2 {
		t.Fatalf("the final listing of run 502 is of attempt %v, want attempt 2", attempt)
	}
	if run := lane.run(502); run.RunAttempt == nil || *run.RunAttempt != 2 || run.Conclusion == nil || *run.Conclusion != DeliveryRunConclusionSuccess {
		t.Fatalf("run 502 = %+v, want attempt 2 concluded success", run)
	}
}

// A production job that finished with success but whose steps hold no configured apply step, or
// hold it failed, stood down: it is stored skipped by the production rule, and no deploy is recorded
// of its run, while a production job whose apply step succeeded is deployed.
func TestTheCIIntakeRecordsNoDeployForAProductionJobWhoseApplyStepIsMissingOrFailed(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedApplyStep(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	lane.start(github)

	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(503, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(503, 1, ciProductionJob, "success", ciApplied("success")[:1])))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(507, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(507, 1, ciProductionJob, "success", ciApplied("failure"))))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(504, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(504, 1, ciProductionJob, "success", ciApplied("success"))))
	lane.drained()

	production := Production{JobNames: []string{ciProductionJob}, ApplyStep: new(ciApplyStep)}
	for _, row := range []struct {
		runID int64
		what  string
		step  *DeliveryJobConclusion
	}{
		{runID: 503, what: "without its apply step"},
		{runID: 507, what: "whose apply step failed", step: new(DeliveryJobConclusionFailure)},
	} {
		job := lane.job(row.runID, ciProductionJob)
		if job.ApplyStep == nil || *job.ApplyStep != ciApplyStep || (job.ApplyStepConclusion == nil) != (row.step == nil) ||
			(row.step != nil && *job.ApplyStepConclusion != *row.step) {
			t.Fatalf("the production job %s = %+v, want apply step %q concluded %v", row.what, job, ciApplyStep, row.step)
		}
		if conclusion := production.Conclusion(job); conclusion == nil || *conclusion != DeliveryJobConclusionSkipped {
			t.Fatalf("the production rule reads the production job %s %v, want skipped", row.what, conclusion)
		}
		if attempt := lane.deployedAttempt(row.runID); attempt != nil {
			t.Fatalf("a production job %s was deployed at attempt %d", row.what, *attempt)
		}
	}
	if attempt := lane.deployedAttempt(504); attempt == nil || *attempt != 1 {
		t.Fatalf("the deploy of run 504, whose apply step succeeded, names attempt %v, want attempt 1", attempt)
	}
}

// A job of an attempt whose run delivery never came has the run read from GitHub once, then is
// written and deployed; no listing is made of a run still running.
func TestTheCIIntakeReadsTheRunOfAJobWhoseAttemptsRunDeliveryIsMissing(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedDeliverySettings(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	github.answerRun(505, ciRun(505, 2, "in_progress", nil))
	lane.start(github)

	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(505, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(505, 2, ciProductionJob, "success", nil)))
	lane.drained()

	if listings, reads := github.listings.Load(), github.runReads.Load(); listings != 0 || reads != 1 {
		t.Fatalf("GitHub made %d listings and %d run reads, want none and 1 (%s)", listings, reads, github.calls())
	}
	if run := lane.run(505); run.RunAttempt == nil || *run.RunAttempt != 2 {
		t.Fatalf("run 505 = %+v, want it at attempt 2", run)
	}
	if job := lane.job(505, ciProductionJob); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionSuccess {
		t.Fatalf("the production job = %+v, want attempt 2's success", job)
	}
	if attempt := lane.deployedAttempt(505); attempt == nil || *attempt != 2 {
		t.Fatalf("the deploy of run 505 names attempt %v, want attempt 2", attempt)
	}
}

// A pull request's checks run whose first attempt failed is re-run for its failed job alone: the
// re-run's start of that job, from the job's own delivery, shows it running in place of the first
// attempt's failure, and its end shows the re-run's result. The job the re-run did not run again
// keeps the first attempt's result through the re-run's end and its listing, which holds that job
// as the first attempt ran it.
func TestTheCIIntakeShowsAReRunsStartedJobInPlaceOfTheEarlierAttemptsFinishedOne(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedDeliverySettings(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	const unit = "test / unit"
	lint, failed := ciJob(520, 1, "lint", "success", nil), ciJob(520, 1, unit, "failure", nil)
	github.answerJobs(520, []map[string]any{lint, failed})
	lane.start(github)

	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciChecksRun(520, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(lint))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(failed))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("completed", ciChecksRun(520, 1, "completed", "failure")))
	lane.drained()
	if job := lane.job(520, unit); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionFailure {
		t.Fatalf("control: %s once the first attempt ended = %+v, want its failure", unit, job)
	}

	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("requested", ciChecksRun(520, 2, "queued", nil)))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(520, 2, unit, "", nil)))
	lane.drained()
	restarted := ciStarted(2).Add(5 * time.Minute)
	if job := lane.job(520, unit); job.CompletedAt != nil || job.Conclusion != nil || job.StartedAt == nil || !job.StartedAt.Equal(restarted) {
		t.Fatalf("%s once the re-run started it = %+v, want it running since %v rather than the first attempt's failure", unit, job, restarted)
	}

	passed := ciJob(520, 2, unit, "success", nil)
	github.answerJobs(520, []map[string]any{lint, passed})
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(passed))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("completed", ciChecksRun(520, 2, "completed", "success")))
	lane.drained()
	if listings, reads := github.listings.Load(), github.runReads.Load(); listings != 2 || reads != 0 {
		t.Fatalf("both attempts' ends made %d listings and %d run reads, want 2 and none (%s)", listings, reads, github.calls())
	}
	rerunEnded := ciStarted(2).Add(9 * time.Minute)
	if job := lane.job(520, unit); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionSuccess || job.CompletedAt == nil || !job.CompletedAt.Equal(rerunEnded) {
		t.Fatalf("%s once the re-run ended = %+v, want the re-run's success at %v", unit, job, rerunEnded)
	}
	firstEnded := ciStarted(1).Add(9 * time.Minute)
	if job := lane.job(520, "lint"); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionSuccess || job.CompletedAt == nil || !job.CompletedAt.Equal(firstEnded) {
		t.Fatalf("lint, which the re-run did not run again, = %+v, want the first attempt's success at %v", job, firstEnded)
	}
	if run := lane.run(520); run.Kind != DeliveryRunKindPRChecks || run.PRNumber == nil || *run.PRNumber != 30 || run.RunAttempt == nil || *run.RunAttempt != 2 {
		t.Fatalf("run 520 = %+v, want pull request 30's checks run at attempt 2", run)
	}
}

// A completed attempt's listing of its jobs that GitHub fails is acknowledged and owed to the
// delivery reconcile's repair, with no final listing recorded. The run's row, stored completed at
// that attempt, does not meet the owe without that listing, so the repair, once GitHub answers,
// reads the run once, lists its jobs, stores them with the final listing of the attempt, and ends
// the owe.
func TestTheCIIntakeOwesTheRepairAFailedListingOfACompletedRunsJobs(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	settings := seedDeliverySettings(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	github.listingsFail.Store(true)
	lane.start(github)

	ended := ciChecksRun(521, 1, "completed", "failure")
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("completed", ended))
	lane.drained()
	const owed = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 521
		and run_kind = 'pr_checks' and run_attempt = 1 and completed and reason = 'failure'`
	if listings, owes := github.listings.Load(), count(t, lane.ctx, lane.pool, owed); listings == 0 || owes != 1 {
		t.Fatalf("control: the run's end made %d listings and owes %d reads of the run, want its listing failed and owed once (%s)", listings, owes, github.calls())
	}
	if attempt := lane.finalAttempt(521); attempt != nil {
		t.Fatalf("a listing GitHub failed recorded a final listing of attempt %d", *attempt)
	}

	github.listingsFail.Store(false)
	github.answerRun(521, ended)
	github.answerJobs(521, []map[string]any{ciJob(521, 1, "lint", "success", nil), ciJob(521, 1, "test / unit", "failure", nil)})
	NewReconcile(lane.pool, github.newTestClient(), events.NewBroker(), NewAttributor()).repairOwedReads(lane.ctx, settings, time.Now())
	if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and number = 521`); owes != 0 {
		t.Fatalf("the repair left %d reads of run 521 owed, want none", owes)
	}
	if reads := github.runReads.Load(); reads != 1 {
		t.Fatalf("the repair read run 521 %d times, want once (%s)", reads, github.calls())
	}
	if attempt := lane.finalAttempt(521); attempt == nil || *attempt != 1 {
		t.Fatalf("the final listing of run 521 after the repair is of attempt %v, want attempt 1", attempt)
	}
	if job := lane.job(521, "test / unit"); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionFailure {
		t.Fatalf("the checks run's job after the repair = %+v, want its failure", job)
	}
}

// A delivery whose write fails at every delivery with an error Postgres would not refuse again for
// what it holds (here a trigger raising SQLSTATE 55000 on the run's row, or on the job's) is handed
// back until the cap, two deliveries here, and then acknowledged with the read of its run owed to
// the repair: a run's delivery owes the attempt and the completion it reported, and a job's the
// end of its attempt, whose final listing holds the job. The lane then goes on to the delivery
// behind it, and GitHub is asked nothing.
// Negative control: an intake that hands such a write back under no cap never acknowledges it, and
// the run behind it is never stored.
func TestTheCIIntakeOwesTheRunOfADeliveryWhoseWriteFailsAtEveryDeliveryAllowed(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedDeliverySettings(t, lane.ctx, lane.pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	github := newCIGitHub(t)
	lane.start(github)
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(531, 1, "in_progress", nil)))
	lane.drained()
	for _, statement := range []string{
		`create function delivery_test_refuse() returns trigger language plpgsql as $$
			begin raise exception 'the test refuses run %', new.run_id using errcode = '55000'; end $$`,
		`create trigger delivery_test_refuse_run before insert or update on delivery_runs for each row
			when (new.run_id = 530) execute function delivery_test_refuse()`,
		`create trigger delivery_test_refuse_jobs before insert or update on delivery_run_jobs for each row
			when (new.run_id = 531) execute function delivery_test_refuse()`,
	} {
		if _, err := lane.pool.Exec(lane.ctx, statement); err != nil {
			t.Fatalf("make the writes of run 530 and of run 531's jobs fail: %v", err)
		}
	}

	runGUID, jobGUID := testID(t), testID(t)
	lane.deliver(runGUID, ciWorkflowRun, ciRunDelivery("completed", ciRun(530, 1, "completed", "failure")))
	lane.deliver(jobGUID, ciWorkflowJob, ciJobDelivery(ciJob(531, 1, ciProductionJob, "success", nil)))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(532, 1, "in_progress", nil)))
	lane.drained()

	if run := lane.run(532); run.RunAttempt == nil || *run.RunAttempt != 1 {
		t.Fatalf("run 532, delivered behind the writes that failed, = %+v, want it stored at attempt 1", run)
	}
	for _, owe := range []struct {
		what  string
		runID int64
		guid  string
	}{
		{what: "the run's delivery", runID: 530, guid: runGUID},
		{what: "the job's delivery", runID: 531, guid: jobGUID},
	} {
		if got := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run'
			and number = $1 and run_kind = 'deploy' and run_attempt = 1 and completed and reason = 'failure' and delivery_id = $2`,
			owe.runID, "github."+owe.guid); got != 1 {
			t.Errorf("%s, whose write failed at every delivery, owes %d reads of run %d's attempt 1 ended, want 1", owe.what, got, owe.runID)
		}
	}
	if github.listings.Load() != 0 || github.runReads.Load() != 0 {
		t.Errorf("GitHub was asked %s, want nothing: the repair makes the owed reads", github.calls())
	}
}

// A message that is not the webhook listener's stored delivery stores nothing: one republished
// from another stream, one stored under another message id than its key, one whose body names
// another repository than its subject, and bodies GitHub never sends, a run id written as a string
// and a run with no attempt. The same run's genuine delivery is stored.
func TestTheCIIntakeStoresNothingOfAMessageThatIsNotTheListenersVerifiedDelivery(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedDeliverySettings(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	lane.start(github)
	runSubject := ciSubjectPrefix + "acme.widgets." + ciWorkflowRun

	republished := ciDelivery(t, runSubject, testID(t), ciRunDelivery("in_progress", ciRun(600, 1, "in_progress", nil)))
	republished.Header.Set(natsgo.JSStream, bus.Stream)
	lane.publish(republished)
	misnamed := ciDelivery(t, runSubject, testID(t), ciRunDelivery("in_progress", ciRun(601, 1, "in_progress", nil)))
	misnamed.Header.Set(natsgo.MsgIdHdr, "github."+testID(t))
	lane.publish(misnamed)
	lane.publish(ciDelivery(t, ciSubjectPrefix+"acme.other."+ciWorkflowRun, testID(t), ciRunDelivery("in_progress", ciRun(602, 1, "in_progress", nil))))
	textID := ciRun(603, 1, "in_progress", nil)
	textID["id"] = "603"
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", textID))
	noAttempt := ciRun(604, 1, "in_progress", nil)
	delete(noAttempt, "run_attempt")
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", noAttempt))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(605, 1, "in_progress", nil)))
	lane.drained()

	for _, runID := range []int64{600, 601, 602, 603, 604} {
		if run, found, err := storedRun(lane.ctx, lane.pool, "acme/widgets", runID); err != nil || found {
			t.Errorf("run %d = %+v (stored %t, %v), want it not stored", runID, run, found, err)
		}
	}
	if run := lane.run(605); run.RunAttempt == nil || *run.RunAttempt != 1 {
		t.Fatalf("the genuine delivery's run 605 = %+v, want it stored at attempt 1", run)
	}
}
