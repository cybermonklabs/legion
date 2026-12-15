package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsserver "github.com/nats-io/nats-server/v2/server"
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
		DeliverPolicy:  natsgo.DeliverAllPolicy,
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
// key as its message id, issued now.
func ciDelivery(t *testing.T, subject, guid string, body map[string]any) *natsgo.Msg {
	t.Helper()
	return ciDeliveryIssued(t, subject, guid, body, time.Now())
}

// ciDeliveryIssued is ciDelivery with the envelope issued at issued, when the listener stored it.
func ciDeliveryIssued(t *testing.T, subject, guid string, body map[string]any, issued time.Time) *natsgo.Msg {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body of %s: %v", guid, err)
	}
	data, err := json.Marshal(contracts.Envelope{
		EventID: "event-" + guid, Source: "github", SourceEventID: guid, Topic: subject, DedupeKey: "github." + guid,
		IssuedAt: issued.UnixMilli(), PayloadSummary: subject, Payload: string(raw), TraceID: "trace-" + guid,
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
// listingsFail is set, every listing answers 502; while listingsShort is set, every listing gives a
// count one above the jobs it holds.
type ciGitHub struct {
	*fakeGitHub
	listings      atomic.Int64
	runReads      atomic.Int64
	listingsFail  atomic.Bool
	listingsShort atomic.Bool
	mu            sync.Mutex
	jobs          map[string][]map[string]any
	runs          map[string]map[string]any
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
		total := len(jobs)
		if f.listingsShort.Load() {
			total++
		}
		if page := r.URL.Query().Get("page"); page != "" && page != "1" {
			jobs = nil
		}
		mustEncode(t, w, map[string]any{"total_count": total, "jobs": jobs})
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

// A burst of ten jobs of attempt 2, the production job among them, reaches the lane before that
// attempt's workflow_run, while GitHub still answers the run at attempt 1: the burst asks GitHub
// nothing, writes no job over attempt 1's row, and owes one read of the run at attempt 2, due
// ciLaneReadGrace later. Where the run's delivery comes late, it writes every held job at attempt 2
// and deploys the production job, and the repair settles the owe unread. Where it is lost, the
// repair once the owe is due reads the run once, finds attempt 1 and owes it again; once GitHub
// answers attempt 2, its next read stores the run and every held job, with no listing of a run
// still running.
// Negative control: an intake that reads the run for each job of the later attempt reads it ten
// times before any repair.
func TestABurstOfJobsAheadOfTheirAttemptsRunDeliveryWaitsForOneReadOfTheRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// late is whether the lane brings attempt 2's workflow_run after the burst.
		late bool
	}{
		{name: "the run's delivery comes late", late: true},
		{name: "the run's delivery is lost"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lane := newCILane(t)
			settings := seedDeliverySettings(t, lane.ctx, lane.pool)
			github := newCIGitHub(t)
			github.answerRun(950, ciRun(950, 1, "in_progress", nil))
			lane.start(github)
			lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(950, 1, "in_progress", nil)))
			lane.drained()

			for i := range 9 {
				lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(950, 2, fmt.Sprintf("build (%d)", i), "success", nil)))
			}
			lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(950, 2, ciProductionJob, "success", nil)))
			lane.drained()
			const heldJobs = `select count(*) from delivery_run_jobs where repo = 'acme/widgets' and run_id = 950 and run_attempt = 2`
			if reads := github.runReads.Load(); reads != 0 {
				t.Fatalf("the burst of attempt 2's jobs read run 950 %d times, want none before its owed read is due (%s)", reads, github.calls())
			}
			if run, written := lane.run(950), count(t, lane.ctx, lane.pool, heldJobs); run.RunAttempt == nil || *run.RunAttempt != 1 || written != 0 {
				t.Fatalf("run 950 = %+v with %d jobs of attempt 2 written, want it at attempt 1 with none", run, written)
			}
			const owedAttempt = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 950
				and run_attempt = 2 and not completed and next_read_at > now()`
			if owes := count(t, lane.ctx, lane.pool, owedAttempt); owes != 1 {
				t.Fatalf("the burst owes %d reads of run 950 at attempt 2 not yet due, want one", owes)
			}
			repair := NewReconcile(lane.pool, github.newTestClient(), events.NewBroker(), NewAttributor())
			repair.repairOwedReads(lane.ctx, settings, time.Now())
			if reads := github.runReads.Load(); reads != 0 {
				t.Fatalf("a repair before the owe was due read run 950 %d times, want none (%s)", reads, github.calls())
			}

			if row.late {
				lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("requested", ciRun(950, 2, "queued", nil)))
				lane.drained()
				if attempt := lane.deployedAttempt(950); attempt == nil || *attempt != 2 {
					t.Fatalf("the deploy of run 950 once attempt 2's delivery came names attempt %v, want attempt 2", attempt)
				}
				repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciLaneReadGrace))
			} else {
				repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciLaneReadGrace))
				if reads, written := github.runReads.Load(), count(t, lane.ctx, lane.pool, heldJobs); reads != 1 || written != 0 {
					t.Fatalf("the repair once the owe was due read run 950 %d times and wrote %d of its held jobs, want one read, answered attempt 1, and none (%s)",
						reads, written, github.calls())
				}
				github.answerRun(950, ciRun(950, 2, "in_progress", nil))
				repair.repairOwedReads(lane.ctx, settings, time.Now().Add(owedReadBackoffLimit))
				if _, err := RecordProductionDeploys(lane.ctx, lane.pool, settings); err != nil {
					t.Fatalf("record the production deploys as the pass does after its repair: %v", err)
				}
			}

			wantReads := int64(0)
			if !row.late {
				wantReads = 2
			}
			if listings, reads := github.listings.Load(), github.runReads.Load(); listings != 0 || reads != wantReads {
				t.Errorf("GitHub made %d listings and %d run reads in all, want none and %d (%s)", listings, reads, wantReads, github.calls())
			}
			if run := lane.run(950); run.RunAttempt == nil || *run.RunAttempt != 2 {
				t.Errorf("run 950 = %+v, want it at attempt 2", run)
			}
			if written := count(t, lane.ctx, lane.pool, heldJobs); written != 10 {
				t.Errorf("run 950 holds %d jobs of attempt 2, want the 10 its burst delivered", written)
			}
			if attempt := lane.deployedAttempt(950); attempt == nil || *attempt != 2 {
				t.Errorf("the deploy of run 950 names attempt %v, want attempt 2", attempt)
			}
			if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and number = 950`); owes != 0 {
				t.Errorf("run 950's read is owed %d times once attempt 2 was stored, want none", owes)
			}
		})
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

// Run 940 is a same-repository pull request's checks run, created months before any window of the
// reconcile's listings, of which the webhook listener relays nothing on GitHub's lane. Its start's
// delivery on the CI lane owes the read of its end, due ciRunEndGrace later. Where the lane brings
// the end, the CI intake's one listing settles the owe, and a repair once it would be due asks GitHub
// nothing. Where the lane loses it, a repair before then asks nothing, and the repair once it is due
// reads the run once, lists its jobs once and stores it ended with its final listing; where the run
// still runs then, that read owes it again, and the read after it, once the run ended, stores it.
// Negative control: an intake that owes nothing at a run's start leaves the lost end unread.
func TestTheRepairReadsThePullRequestRunWhoseEndTheCILaneLost(t *testing.T) {
	t.Parallel()
	started := ciRunDelivery("in_progress", ciChecksRun(940, 1, "in_progress", nil))
	if envelopes := listenerEnvelopes(t, ciWorkflowRun, started); len(envelopes) != 0 {
		t.Fatalf("control: the listener relays %d envelopes of run 940's start on GitHub's lane, want none", len(envelopes))
	}
	for _, row := range []struct {
		name string
		// carried is whether the CI lane brings the run's end, and running whether GitHub still
		// answers the run running once ciRunEndGrace has passed.
		carried, running bool
		runReads         int64
	}{
		{name: "the CI lane brings its end", carried: true},
		{name: "the CI lane loses its end", runReads: 1},
		{name: "the CI lane loses its end, and the run still runs at the bound", running: true, runReads: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lane := newCILane(t)
			settings := seedDeliverySettings(t, lane.ctx, lane.pool)
			github := newCIGitHub(t)
			ended := ciChecksRun(940, 1, "completed", "failure")
			github.answerJobs(940, []map[string]any{ciJob(940, 1, "lint", "success", nil), ciJob(940, 1, "test / unit", "failure", nil)})
			lane.start(github)
			lane.deliver(testID(t), ciWorkflowRun, started)
			lane.drained()
			const owedEnd = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 940
				and run_kind = 'pr_checks' and run_attempt = 1 and completed and reason = 'lane' and next_read_at > $1`
			if owes := count(t, lane.ctx, lane.pool, owedEnd, time.Now().Add(ciRunEndGrace-time.Minute)); owes != 1 {
				t.Fatalf("run 940's start owes %d reads of its end due ciRunEndGrace later, want one", owes)
			}

			repair := NewReconcile(lane.pool, github.newTestClient(), events.NewBroker(), NewAttributor())
			if row.carried {
				lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("completed", ended))
				lane.drained()
			} else {
				repair.repairOwedReads(lane.ctx, settings, time.Now())
				if listings, reads := github.listings.Load(), github.runReads.Load(); listings != 0 || reads != 0 {
					t.Fatalf("a repair before ciRunEndGrace passed made %d listings and %d run reads, want none (%s)", listings, reads, github.calls())
				}
				if row.running {
					github.answerRun(940, ciChecksRun(940, 1, "in_progress", nil))
					repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciRunEndGrace))
					if listings, reads := github.listings.Load(), github.runReads.Load(); listings != 0 || reads != 1 {
						t.Fatalf("the repair once ciRunEndGrace passed made %d listings and %d run reads of the running run, want none and 1 (%s)", listings, reads, github.calls())
					}
					if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where number = 940 and completed and reason = 'behind'`); owes != 1 {
						t.Fatalf("the read of the running run owes %d reads of its end again, want one", owes)
					}
				}
				github.answerRun(940, ended)
				repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciRunEndGrace+owedReadBackoffLimit))
			}
			repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciRunEndGrace+2*owedReadBackoffLimit))

			if listings, reads := github.listings.Load(), github.runReads.Load(); listings != 1 || reads != row.runReads {
				t.Errorf("GitHub made %d listings and %d run reads in all, want the one listing of the run's end and %d (%s)", listings, reads, row.runReads, github.calls())
			}
			if run := lane.run(940); run.CompletedAt == nil || run.PRNumber == nil || *run.PRNumber != 30 {
				t.Errorf("run 940 = %+v, want pull request 30's checks run ended", run)
			}
			if attempt := lane.finalAttempt(940); attempt == nil || *attempt != 1 {
				t.Errorf("the final listing of run 940 is of attempt %v, want attempt 1", attempt)
			}
			if job := lane.job(940, "test / unit"); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionFailure {
				t.Errorf("the checks run's job = %+v, want its failure", job)
			}
			if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and number = 940`); owes != 0 {
				t.Errorf("run 940's read is owed %d times once its end was stored, want none", owes)
			}
		})
	}
}

// Run 945, a pull request's checks run, stands stored at attempt 1 ended. A job of its re-run's
// attempt 2 reaches the lane, and attempt 2's workflow_run never does: the job is held and the run's
// read owed. The repair once that owe is due reads attempt 2 running, stores it with the held job,
// and owes the read of its end, due ciRunEndGrace later, as the start's delivery would have. Once
// that is due, and GitHub answers the attempt ended, the repair reads the run and lists its jobs.
// Negative control: a read that owes no end of the run it stores running leaves attempt 2 running
// for good once its first owe is settled.
func TestTheRepairOwesTheEndOfAPullRequestRunItReadsRunning(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	settings := seedDeliverySettings(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	github.answerJobs(945, []map[string]any{ciJob(945, 1, "lint", "success", nil)})
	lane.start(github)
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("completed", ciChecksRun(945, 1, "completed", "success")))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(945, 2, "lint", "", nil)))
	lane.drained()

	github.answerRun(945, ciChecksRun(945, 2, "in_progress", nil))
	repair := NewReconcile(lane.pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciLaneReadGrace))
	if run := lane.run(945); run.RunAttempt == nil || *run.RunAttempt != 2 || run.CompletedAt != nil {
		t.Fatalf("run 945 after the repair read its held job's attempt = %+v, want attempt 2 running", run)
	}
	if job := lane.job(945, "lint"); job.CompletedAt != nil {
		t.Fatalf("lint after the repair stored attempt 2 = %+v, want attempt 2's held start in place of attempt 1's end", job)
	}
	const owedEnd = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 945
		and run_attempt = 2 and completed and reason = 'lane' and reads = 0 and next_read_at > $1`
	if owes := count(t, lane.ctx, lane.pool, owedEnd, time.Now().Add(ciRunEndGrace-time.Minute)); owes != 1 {
		t.Fatalf("the read that stored attempt 2 running owes %d reads of its end due ciRunEndGrace later, want one", owes)
	}

	github.answerRun(945, ciChecksRun(945, 2, "completed", "success"))
	github.answerJobs(945, []map[string]any{ciJob(945, 2, "lint", "success", nil)})
	listings, reads := github.listings.Load(), github.runReads.Load()
	repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciLaneReadGrace))
	if got, read := github.listings.Load()-listings, github.runReads.Load()-reads; got != 0 || read != 0 {
		t.Fatalf("a repair before the end's owe was due made %d listings and %d run reads, want none (%s)", got, read, github.calls())
	}
	repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciRunEndGrace+time.Minute))
	if got, read := github.listings.Load()-listings, github.runReads.Load()-reads; got != 1 || read != 1 {
		t.Errorf("the repair once the end's owe was due made %d listings and %d run reads, want 1 and 1 (%s)", got, read, github.calls())
	}
	if attempt := lane.finalAttempt(945); attempt == nil || *attempt != 2 {
		t.Errorf("the final listing of run 945 is of attempt %v, want attempt 2", attempt)
	}
	if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and number = 945`); owes != 0 {
		t.Errorf("run 945's read is owed %d times once its end was stored, want none", owes)
	}
}

// listenerEnvelopes is what the webhook listener publishes on GitHub's lane of a delivery of event
// carrying body (contracts.GithubEnvelopes), body read as GitHub's JSON decodes.
func listenerEnvelopes(t *testing.T, event string, body map[string]any) []contracts.Envelope {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s body: %v", event, err)
	}
	var sent map[string]any
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatalf("decode the %s body: %v", event, err)
	}
	return contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: testID(t), Body: sent}, "@legion")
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

// Each path on which the CI intake terminates a message logs one ERROR line whose message begins
// ciTerminated, which an alert on terminated deliveries matches, naming the message's stream
// sequence: a message that is not the listener's stored delivery, a body GitHub never sends, a job
// whose commit is not its run's, a run's write Postgres refuses for what it holds, the owe of a read
// Postgres refuses (here a job of a later attempt than its run's row), and, at the cap, a delivery
// whose writes failed at every delivery and whose owe Postgres refuses. The server's advisories of
// the messages it terminated name the same six. No other line carries the marker: not a hand-back,
// nor the ERROR line of a delivery acknowledged at the cap once its run's read is owed.
func TestEachCIEventTheIntakeTerminatesLogsTheTerminateMarker(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	lane := newCILane(t)
	seedDeliverySettings(t, lane.ctx, lane.pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	terminated := make(chan *natsgo.Msg, 64)
	if _, err := lane.client.Conn.ChanSubscribe(natsserver.JSAdvisoryConsumerMsgTerminatedPre+"."+ciEventsStream+"."+ciEventsDurable, terminated); err != nil {
		t.Fatalf("subscribe to the advisories of the durable's terminated messages: %v", err)
	}
	if err := lane.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the advisories' subscription: %v", err)
	}
	lane.start(newCIGitHub(t))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(961, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(963, 1, "in_progress", nil)))
	lane.drained()
	for _, statement := range []string{
		`create function delivery_test_refuse() returns trigger language plpgsql as $$
			begin raise exception 'the test refuses a row of %', tg_table_name using errcode = tg_argv[0]; end $$`,
		`create trigger delivery_test_refuse_value before insert or update on delivery_runs for each row
			when (new.run_id = 962) execute function delivery_test_refuse('23514')`,
		`create trigger delivery_test_refuse_write before insert or update on delivery_runs for each row
			when (new.run_id in (964, 965)) execute function delivery_test_refuse('55000')`,
		`create trigger delivery_test_refuse_owe before insert or update on delivery_reads_owed for each row
			when (new.number in (963, 964)) execute function delivery_test_refuse('23514')`,
	} {
		if _, err := lane.pool.Exec(lane.ctx, statement); err != nil {
			t.Fatalf("make the writes of runs 962 to 965 fail: %v", err)
		}
	}

	republished := ciDelivery(t, ciSubjectPrefix+"acme.widgets."+ciWorkflowRun, testID(t), ciRunDelivery("in_progress", ciRun(960, 1, "in_progress", nil)))
	republished.Header.Set(natsgo.JSStream, bus.Stream)
	lane.publish(republished)
	noAttempt := ciRun(966, 1, "in_progress", nil)
	delete(noAttempt, "run_attempt")
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", noAttempt))
	mismatched := ciJob(961, 1, "build", "success", nil)
	mismatched["head_sha"] = strings.Repeat("f", 40)
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(mismatched))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(962, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(963, 2, "build", "success", nil)))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(964, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(965, 1, "in_progress", nil)))
	lane.drained()

	var advised []uint64
	waitFor(t, func() bool {
		for {
			select {
			case msg := <-terminated:
				var advisory struct {
					StreamSeq uint64 `json:"stream_seq"`
				}
				if err := json.Unmarshal(msg.Data, &advisory); err == nil {
					advised = append(advised, advisory.StreamSeq)
				}
			default:
				return len(advised) >= 6
			}
		}
	}, func() string {
		return fmt.Sprintf("the server advised %d terminated messages, %v; want 6", len(advised), advised)
	})

	var marked []uint64
	acknowledgedAtTheCap := 0
	for _, record := range logs() {
		message, _ := record["msg"].(string)
		if strings.Contains(message, "acknowledging it") {
			acknowledgedAtTheCap++
		}
		if !strings.Contains(message, strings.TrimSpace(ciTerminated)) {
			continue
		}
		seq, named := record["stream_seq"].(float64)
		if record["level"] != "ERROR" || !strings.HasPrefix(message, ciTerminated) || !named {
			t.Errorf("a line carries the terminate marker other than as the start of an ERROR line naming its stream sequence: %v", record)
			continue
		}
		marked = append(marked, uint64(seq))
	}
	if acknowledgedAtTheCap != 1 {
		t.Errorf("control: %d lines acknowledge a delivery at the cap, want run 965's one", acknowledgedAtTheCap)
	}
	slices.Sort(advised)
	slices.Sort(marked)
	if !slices.Equal(marked, advised) {
		t.Errorf("the terminate marker names the stream sequences %v, want each the server advised terminated once, %v", marked, advised)
	}
}

// laneRelays holds to what the webhook listener publishes on GitHub's lane of a run's delivery
// (contracts.GithubEnvelopes): a run that names no pull request, and a CI-results run that names
// one, are relayed, and any other run that names one is not.
func TestTheCIIntakeKnowsWhichRunsGitHubsLaneRelays(t *testing.T) {
	t.Parallel()
	ciResults := ciChecksRun(970, 1, "in_progress", nil)
	ciResults["path"] = contracts.CIResultsPushPath
	for _, row := range []struct {
		name    string
		run     map[string]any
		relayed bool
	}{
		{name: "a deploy run that names no pull request", run: ciRun(970, 1, "in_progress", nil), relayed: true},
		{name: "a pull request's checks run", run: ciChecksRun(970, 1, "in_progress", nil)},
		{name: "a CI-results run that names a pull request", run: ciResults, relayed: true},
	} {
		body := ciRunDelivery("in_progress", row.run)
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("%s: encode its delivery: %v", row.name, err)
		}
		reported, err := decodeCIEvent(ciSubjectPrefix+"acme.widgets."+ciWorkflowRun, ciWorkflowRun, string(raw))
		if err != nil {
			t.Fatalf("%s: decode its delivery: %v", row.name, err)
		}
		envelopes := listenerEnvelopes(t, ciWorkflowRun, body)
		if relays := laneRelays(reported.run); relays != row.relayed || relays != (len(envelopes) != 0) {
			t.Errorf("%s: laneRelays = %t and the listener publishes %d envelopes of it, want %t", row.name, relays, len(envelopes), row.relayed)
		}
	}
}

// A run's delivery moves the Delivery page's event freshness to the time the listener stored it,
// where that is later than the freshness stored: a delivery the listener stored 70 hours ago, as a
// durable made again replays the lane's retained deliveries, moves it to that time and no later; a
// new delivery moves it to its own time; and a replayed one after that moves it not at all.
// Negative control: an intake that stamps the time it handled each delivery shows the replay as an
// event of just now.
func TestTheCIIntakeTimesEventFreshnessByWhenTheListenerStoredTheDelivery(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedDeliverySettings(t, lane.ctx, lane.pool)
	lane.start(newCIGitHub(t))
	subject := ciSubjectPrefix + "acme.widgets." + ciWorkflowRun
	freshness := func() time.Time {
		t.Helper()
		var at *time.Time
		if err := lane.pool.QueryRow(lane.ctx, `select last_event_at from delivery_settings where singleton`).Scan(&at); err != nil || at == nil {
			t.Fatalf("read the event freshness: %v, %v", at, err)
		}
		return *at
	}
	stored := time.Now().Add(-70 * time.Hour)
	lane.publish(ciDeliveryIssued(t, subject, testID(t), ciRunDelivery("in_progress", ciRun(980, 1, "in_progress", nil)), stored))
	lane.drained()
	lane.run(980)
	if at := freshness(); at.After(stored.Add(time.Second)) {
		t.Fatalf("a replayed delivery the listener stored 70 hours ago moved the event freshness to %v, want it no later than its own %v", at, stored)
	}
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(981, 1, "in_progress", nil)))
	lane.drained()
	fresh := freshness()
	if age := time.Since(fresh); age > time.Minute {
		t.Fatalf("a new delivery left the event freshness %v old, want it within the last minute", age)
	}
	lane.publish(ciDeliveryIssued(t, subject, testID(t), ciRunDelivery("in_progress", ciRun(982, 1, "in_progress", nil)), stored))
	lane.drained()
	lane.run(982)
	if at := freshness(); !at.Equal(fresh) {
		t.Fatalf("a replayed delivery after a new one moved the event freshness from %v to %v, want it left", fresh, at)
	}
}

// ciPRChecksRun is attempt of acme/widgets's PR-checks run id as a GitHub answer gives it, naming a
// pull request where prs, and ended where ended, stored as the reconcile and a read store it.
func ciPRChecksRun(id int64, attempt int, prs, ended bool) DeliveryRun {
	started := ciStarted(attempt)
	fetched := FetchedRun{
		RunID: id, RunAttempt: &attempt, HeadSHA: ciHeadSHA, HeadCommitAt: started, StartedAt: started, CreatedAt: ciStarted(1),
		URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id), Path: ".github/workflows/pr-checks.yml", NamesPullRequests: prs,
	}
	if ended {
		done := started.Add(30 * time.Minute)
		fetched.CompletedAt, fetched.Conclusion = &done, new("success")
	}
	return StoredRun("acme/widgets", DeliveryRunKindPRChecks, fetched)
}

// Every write that stores a run running of which GitHub's lane relays nothing owes the read of its
// end, due ciRunEndGrace later, in the write's own transaction: here a GitHub answer's write, as the
// reconcile's listings and the repair's reads make it (UpsertRun). An owe of the run's start, 27
// days old and read twice, that the stored run meets takes the end's due time, a count of no reads
// and the end's own age, which an alert on old owes reads, since the read it owes is a new fact's.
// The same write again leaves the owe as it stands, revision and all. A relayed run's write, a
// write of the run ended, and a delivery the stored row refuses owe nothing. A write whose owe the
// database refuses stores no run.
// Negative controls: a run write that owes no end leaves the 27-day start owe alone, which the
// stored running run meets unread; one that owes it outside the run's transaction stores the run
// with no owe.
func TestEveryWriteOfARunTheLaneDoesNotRelayRunningOwesItsEnd(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	old := time.Now().Add(-27 * 24 * time.Hour)
	if err := writeOwedRead(ctx, pool, owedRead{
		owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 1001},
		runKind:     DeliveryRunKindPRChecks, need: runObligation{attempt: new(int64(1))}, reason: OwedReadLane,
	}, old, old); err != nil {
		t.Fatalf("owe run 1001's start 27 days ago: %v", err)
	}
	if _, err := pool.Exec(ctx, `update delivery_reads_owed set reads = 2 where number = 1001`); err != nil {
		t.Fatalf("count two reads of run 1001's start owe: %v", err)
	}
	if err := UpsertRun(ctx, pool, ciPRChecksRun(1001, 1, true, false)); err != nil {
		t.Fatalf("store run 1001 running: %v", err)
	}
	const owedEnd = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and number = $1 and run_attempt = 1 and completed
		and reason = 'lane' and reads = 0 and next_read_at > $2 and owed_at > $3`
	if owes := count(t, ctx, pool, owedEnd, 1001, time.Now().Add(ciRunEndGrace-time.Minute), time.Now().Add(-time.Minute)); owes != 1 {
		t.Fatalf("the write of run 1001 running owes %d reads of its end due ciRunEndGrace later and owed now, want one in place of its 27-day start owe", owes)
	}
	var revision, again int64
	const revisionOf = `select revision from delivery_reads_owed where repo = 'acme/widgets' and number = 1001`
	if err := pool.QueryRow(ctx, revisionOf).Scan(&revision); err != nil {
		t.Fatalf("read run 1001's owe: %v", err)
	}
	if err := UpsertRun(ctx, pool, ciPRChecksRun(1001, 1, true, false)); err != nil {
		t.Fatalf("store run 1001 running again: %v", err)
	}
	if err := pool.QueryRow(ctx, revisionOf).Scan(&again); err != nil || again != revision {
		t.Errorf("the same write again moved run 1001's owe from revision %d to %d (%v), want it left as it stands", revision, again, err)
	}

	if err := UpsertRun(ctx, pool, ciPRChecksRun(1002, 1, false, false)); err != nil {
		t.Fatalf("store run 1002 running: %v", err)
	}
	if err := UpsertRun(ctx, pool, ciPRChecksRun(1003, 1, true, true)); err != nil {
		t.Fatalf("store run 1003 ended: %v", err)
	}
	if err := upsertRun(ctx, pool, ciPRChecksRun(1003, 1, true, false), true); err != nil {
		t.Fatalf("offer run 1003 running as a late delivery: %v", err)
	}
	if owes := count(t, ctx, pool, `select count(*) from delivery_reads_owed where number in (1002, 1003)`); owes != 0 {
		t.Errorf("a relayed run's write, an ended run's and a late delivery the row refused owe %d reads, want none", owes)
	}

	for _, statement := range []string{
		`create function delivery_test_refuse_owe() returns trigger language plpgsql as $$
			begin raise exception 'the test refuses the owe of run %', new.number using errcode = '55000'; end $$`,
		`create trigger delivery_test_refuse_owe before insert or update on delivery_reads_owed for each row
			when (new.number = 1004) execute function delivery_test_refuse_owe()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the owe of run 1004's end fail: %v", err)
		}
	}
	if err := UpsertRun(ctx, pool, ciPRChecksRun(1004, 1, true, false)); err == nil {
		t.Errorf("the write of run 1004 running whose owe the database refused succeeded, want it to fail")
	}
	if _, found, err := storedRun(ctx, pool, "acme/widgets", 1004); err != nil || found {
		t.Errorf("run 1004 is stored %t (%v) after its owe was refused, want it not stored", found, err)
	}
}

// A run's delivery whose write a handling before applied, coming again, still writes the jobs held
// for the attempt the row holds, since that handling can have stopped between its write and them.
// Negative control: a run write that checks the held jobs only within the write it makes skips them
// for a delivery applied before, and the job stays held.
func TestARunDeliveryAppliedBeforeStillWritesTheJobsHeldForItsAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if err := UpsertRun(ctx, pool, ciPRChecksRun(1010, 2, false, false)); err != nil {
		t.Fatalf("store run 1010 at attempt 2: %v", err)
	}
	started := ciStarted(2)
	if err := holdRunJob(ctx, pool, DeliveryRunJob{Repo: "acme/widgets", RunID: 1010, Name: "lint", RunAttempt: new(2), StartedAt: &started},
		ciHeadSHA, time.Now()); err != nil {
		t.Fatalf("hold run 1010's job: %v", err)
	}
	delivered := withDeliveryID(ctx, "github."+testID(t))
	if err := appliedInTx(delivered, pool, effectRun, func(dbWriter) error { return nil }); err != nil {
		t.Fatalf("record the delivery's run write as applied: %v", err)
	}
	if err := upsertRun(delivered, pool, ciPRChecksRun(1010, 2, false, false), true); err != nil {
		t.Fatalf("handle the delivery again: %v", err)
	}
	if written := count(t, ctx, pool, `select count(*) from delivery_run_jobs where run_id = 1010 and name = 'lint' and run_attempt = 2`); written != 1 {
		t.Errorf("run 1010 holds %d rows of its held job after its delivery came again, want 1", written)
	}
	if held := count(t, ctx, pool, `select count(*) from delivery_held_jobs where run_id = 1010`); held != 0 {
		t.Errorf("%d jobs of run 1010 are still held, want none", held)
	}
}

// A pull request run's start whose owe of its end the database does not take is not stored either,
// since the owe is written in the run's own transaction: at the last delivery the cap allows the
// read of the run is owed, and the repair's read, once the database takes the owe, stores the run
// running and owes its end.
// Negative control: a write that owes the end after the run's transaction stores the start, and
// the start-only owe made at the cap settles against the stored run unread, with no end owed.
func TestAPullRequestRunsStartIsStoredOnlyWithTheOweOfItsEnd(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	settings := seedDeliverySettings(t, lane.ctx, lane.pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	github := newCIGitHub(t)
	github.answerRun(1020, ciChecksRun(1020, 1, "in_progress", nil))
	lane.start(github)
	for _, statement := range []string{
		`create function delivery_test_refuse_end() returns trigger language plpgsql as $$
			begin raise exception 'the test refuses the owe of the end of run %', new.number using errcode = '55000'; end $$`,
		`create trigger delivery_test_refuse_end before insert or update on delivery_reads_owed for each row
			when (new.number = 1020 and new.reason = 'lane') execute function delivery_test_refuse_end()`,
	} {
		if _, err := lane.pool.Exec(lane.ctx, statement); err != nil {
			t.Fatalf("make the owe of run 1020's end fail: %v", err)
		}
	}
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciChecksRun(1020, 1, "in_progress", nil)))
	lane.drained()
	if run, found, err := storedRun(lane.ctx, lane.pool, "acme/widgets", 1020); err != nil || found {
		t.Fatalf("run 1020 whose end's owe failed = %+v (stored %t, %v), want it not stored", run, found, err)
	}
	if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where number = 1020 and reason = 'failure'`); owes != 1 {
		t.Fatalf("the delivery spent at the cap owes %d reads of run 1020, want one", owes)
	}

	if _, err := lane.pool.Exec(lane.ctx, `drop trigger delivery_test_refuse_end on delivery_reads_owed`); err != nil {
		t.Fatalf("let the owe of run 1020's end through: %v", err)
	}
	NewReconcile(lane.pool, github.newTestClient(), events.NewBroker(), NewAttributor()).repairOwedReads(lane.ctx, settings, time.Now())
	if run := lane.run(1020); run.CompletedAt != nil {
		t.Fatalf("run 1020 after the repair = %+v, want it running", run)
	}
	if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where number = 1020 and completed and reason = 'lane' and next_read_at > $1`,
		time.Now().Add(ciRunEndGrace-time.Minute)); owes != 1 {
		t.Errorf("run 1020 stored running by the repair owes %d reads of its end, want one", owes)
	}
}

// A completed run's listing that holds fewer jobs than the count GitHub gave, or a job GitHub has
// not finished, stores the jobs it holds and stays owed as behind, with no final listing. The same
// delivery read again, as a durable made again replays it, once GitHub lists every job finished,
// lists them again, records the final listing and ends the owe.
// Negative controls: a read that takes such a listing as finished ends the owe at once; one that
// stores it under the delivery's claim stores nothing of the later listing, and ends the owe with
// no final listing.
func TestAShortListingOfAnEndedRunsJobsStaysOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// short has the listing give one job more than it holds; else lint is listed unfinished.
		short bool
	}{
		{name: "the listing is short of its count", short: true},
		{name: "the listing holds an unfinished job"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lane := newCILane(t)
			seedDeliverySettings(t, lane.ctx, lane.pool)
			github := newCIGitHub(t)
			ended := ciChecksRun(1030, 1, "completed", "failure")
			github.answerRun(1030, ended)
			finished := []map[string]any{ciJob(1030, 1, "lint", "success", nil), ciJob(1030, 1, "test / unit", "failure", nil)}
			if row.short {
				github.answerJobs(1030, finished)
				github.listingsShort.Store(true)
			} else {
				github.answerJobs(1030, []map[string]any{ciJob(1030, 1, "lint", "", nil), finished[1]})
			}
			lane.start(github)
			guid, body := testID(t), ciRunDelivery("completed", ended)
			lane.deliver(guid, ciWorkflowRun, body)
			lane.drained()
			if owes, final := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where number = 1030 and completed and reason = 'behind'`),
				lane.finalAttempt(1030); owes != 1 || final != nil {
				t.Fatalf("the first listing of run 1030's jobs left %d owes as behind and a final listing of attempt %v, want one and none", owes, final)
			}
			lane.job(1030, "lint")

			github.listingsShort.Store(false)
			github.answerJobs(1030, finished)
			before := github.listings.Load()
			lane.deliverAgain(guid, ciWorkflowRun, body)
			lane.drained()
			if listings := github.listings.Load() - before; listings != 1 {
				t.Errorf("the replay listed run 1030's jobs in %d requests, want the one page of its whole listing (%s)", listings, github.calls())
			}
			if attempt := lane.finalAttempt(1030); attempt == nil || *attempt != 1 {
				t.Errorf("the final listing of run 1030 after the replay is of attempt %v, want attempt 1", attempt)
			}
			if job := lane.job(1030, "lint"); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionSuccess {
				t.Errorf("lint after the replay = %+v, want its success", job)
			}
			if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where number = 1030`); owes != 0 {
				t.Errorf("run 1030's read is owed %d times after a listing of every job finished, want none", owes)
			}
		})
	}
}

// Run 1050 is stored at attempt 2 by a write that stopped short of the job held for that attempt,
// with the read of attempt 2 owed: the repair, once the owe is due, finds the stored run meets it,
// writes the held job, and ends the owe, with no call to GitHub.
// Negative control: a repair that settles the owe from the stored run alone ends it and leaves the
// job held, which no later write of the run is due to bring.
func TestTheRepairWritesTheHeldJobsOfAnAttemptItSettlesUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newCIGitHub(t)
	if err := UpsertRun(ctx, pool, ciPRChecksRun(1050, 1, false, false)); err != nil {
		t.Fatalf("store run 1050 at attempt 1: %v", err)
	}
	started := ciStarted(2)
	if err := holdRunJob(ctx, pool, DeliveryRunJob{Repo: "acme/widgets", RunID: 1050, Name: "lint", RunAttempt: new(2), StartedAt: &started},
		ciHeadSHA, time.Now()); err != nil {
		t.Fatalf("hold run 1050's job of attempt 2: %v", err)
	}
	if err := writeOwedRead(ctx, pool, owedRead{
		owedReadKey: owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 1050},
		runKind:     DeliveryRunKindPRChecks, need: runObligation{attempt: new(int64(2))}, reason: OwedReadLane,
	}, time.Now(), time.Now()); err != nil {
		t.Fatalf("owe the read of run 1050's attempt 2: %v", err)
	}
	if _, err := pool.Exec(ctx, `update delivery_runs set run_attempt = 2 where repo = 'acme/widgets' and run_id = 1050`); err != nil {
		t.Fatalf("store run 1050 at attempt 2 with no write of its held job: %v", err)
	}

	NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor()).repairOwedReads(ctx, settings, time.Now())
	if listings, reads := github.listings.Load(), github.runReads.Load(); listings != 0 || reads != 0 {
		t.Errorf("the repair made %d listings and %d run reads, want none (%s)", listings, reads, github.calls())
	}
	if written := count(t, ctx, pool, `select count(*) from delivery_run_jobs where run_id = 1050 and name = 'lint' and run_attempt = 2`); written != 1 {
		t.Errorf("run 1050 holds %d rows of its held job after the repair, want 1", written)
	}
	if held, owes := count(t, ctx, pool, `select count(*) from delivery_held_jobs where run_id = 1050`),
		count(t, ctx, pool, `select count(*) from delivery_reads_owed where number = 1050`); held != 0 || owes != 0 {
		t.Errorf("run 1050 has %d jobs held and %d owes after the repair, want none and none", held, owes)
	}
}

// A completed delivery of run 1070's attempt 1, older than the GitHub read that stored the run
// ended, as a durable made again replays it, leaves the completed row as the read wrote it: its
// completion time and its pull request.
// Negative control: a delivery's write that may rewrite a completed row of its own attempt with
// another completion moves the row's end and pull request to the stale delivery's.
func TestAStaleCompletedDeliveryLeavesACompletedRunAsItStands(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if err := UpsertRun(ctx, pool, ciPRChecksRun(1070, 1, true, true)); err != nil {
		t.Fatalf("store run 1070 ended from a GitHub read: %v", err)
	}
	before, _, err := storedRun(ctx, pool, "acme/widgets", 1070)
	if err != nil {
		t.Fatalf("read run 1070: %v", err)
	}
	stale := ciPRChecksRun(1070, 1, true, true)
	earlier := stale.CompletedAt.Add(-10 * time.Minute)
	stale.CompletedAt, stale.PRNumber = &earlier, new(31)
	if err := upsertRun(withDeliveryID(ctx, "github."+testID(t)), pool, stale, true); err != nil {
		t.Fatalf("apply the stale completed delivery: %v", err)
	}
	after, _, err := storedRun(ctx, pool, "acme/widgets", 1070)
	if err != nil {
		t.Fatalf("read run 1070 again: %v", err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Errorf("run 1070 after the stale completed delivery = %+v, want it as the read stored it, %+v", after, before)
	}
}
