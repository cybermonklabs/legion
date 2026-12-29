package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The tests of this file replay a job event (a take-over's replay of the stream, or a redelivery)
// with a new job intake after GitHub's answer changed the way a lost job event leaves it, and hold
// the replay to what main does: it lists the run's jobs once and stores what the listing holds. A
// job event of a tracked run whose stored jobs are not final reads the run's jobs on every replay,
// at one listing per run per burst. The file uses only what main holds, so each test passes at
// main.

const (
	jobReplayRerun    = 985
	jobReplayOthers   = 986
	jobReplaySameName = 987
	jobReplayNoStart  = 988
	jobReplayBurst    = 989
)

const jobReplayProduction = "widgets-release / widgets-release"

// jobReplayAt is minute of the hour the tests' runs start in.
func jobReplayAt(minute int) time.Time {
	return time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
}

// jobReplayRunning is attempt of deploy run id running since started, as the attempt's
// in-progress delivery stores it.
func jobReplayRunning(id int64, attempt int, started time.Time) DeliveryRun {
	created := jobReplayAt(0)
	return DeliveryRun{
		Repo: deliveryRepo, RunID: id, RunAttempt: new(attempt), Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", id),
		HeadCommitAt: created.Add(-time.Minute), StartedAt: started, CreatedAt: &created,
		URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id), HeadBranch: new("main"), Event: new("push"),
	}
}

func jobReplayTrack(t *testing.T, ctx context.Context, pool *store.Pool, run DeliveryRun) {
	t.Helper()
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("store attempt %d of run %d running: %v", *run.RunAttempt, run.RunID, err)
	}
}

// jobReplayListed is a job as GitHub lists it: running while completed is nil, else completed with
// conclusion.
func jobReplayListed(name string, started time.Time, completed *time.Time, conclusion DeliveryJobConclusion) map[string]any {
	job := map[string]any{"name": name, "status": "in_progress", "started_at": started.Format(time.RFC3339)}
	if completed != nil {
		job["status"], job["completed_at"], job["conclusion"] = "completed", completed.Format(time.RFC3339), string(conclusion)
	}
	return job
}

// jobReplayEvent is one job event: its delivery id and its payload.
type jobReplayEvent struct{ delivery, payload string }

// jobReplayCompleted is the job event Envoy publishes for a completed check run of run id: the
// job's name, its start (none when started is nil), its end and its conclusion.
func jobReplayCompleted(t *testing.T, delivery string, id int64, name string, started *time.Time, completed time.Time, conclusion DeliveryJobConclusion) jobReplayEvent {
	t.Helper()
	fields := map[string]string{
		"kind": "job", "repo": deliveryRepo, "run_id": fmt.Sprint(id), "job_id": "9001", "name": name,
		"status": "completed", "conclusion": string(conclusion), "completed_at": completed.Format(time.RFC3339),
	}
	if started != nil {
		fields["started_at"] = started.Format(time.RFC3339)
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the job event %s: %v", delivery, err)
	}
	return jobReplayEvent{delivery: delivery, payload: string(payload)}
}

// jobReplayFake is a fake GitHub of the jobs of one run: it answers the whole listing set last
// (list), or 404 while the listing is nil, and counts its listings of the run's jobs.
type jobReplayFake struct {
	*fakeGitHub
	client   *githubapp.Client
	listing  atomic.Pointer[map[string]any]
	listings atomic.Int32
}

func newJobReplayFake(t *testing.T, id int64, jobs ...map[string]any) *jobReplayFake {
	t.Helper()
	f := &jobReplayFake{fakeGitHub: newFakeGitHub(t)}
	f.list(jobs...)
	f.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", id), func(w http.ResponseWriter, _ *http.Request) {
		f.listings.Add(1)
		listing := f.listing.Load()
		if listing == nil {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		mustEncode(t, w, *listing)
	})
	f.client = f.newTestClient()
	return f
}

// list sets GitHub's listing of the run's jobs from now on: jobs, with a total_count of as many.
func (f *jobReplayFake) list(jobs ...map[string]any) {
	listing := map[string]any{"total_count": len(jobs), "jobs": append([]map[string]any{}, jobs...)}
	f.listing.Store(&listing)
}

// receive hands each event to a new job intake (a new holder, as after a take-over), under the
// event's delivery id, and runs the read they schedule. It answers how many reads the events armed
// and how many listings of the run's jobs the read made.
func (f *jobReplayFake) receive(t *testing.T, ctx context.Context, pool *store.Pool, events ...jobReplayEvent) (armed int, listings int32) {
	t.Helper()
	before := f.listings.Load()
	clock := fakeIntakeClock()
	holder := newJobIntake(tuningFor(t), nil, pool, nil, f.client, clock, loadedSettingsCache(t, ctx, pool))
	for _, event := range events {
		holder.receive(withDeliveryID(ctx, event.delivery), event.payload)
	}
	armed = len(clock.Armed())
	clock.Advance(jobMaxWait)
	return armed, f.listings.Load() - before
}

// jobReplayRow describes the stored row of job name of run id (describeJobReplay), or "no row".
func jobReplayRow(t *testing.T, ctx context.Context, pool *store.Pool, id int64, name string) string {
	t.Helper()
	jobs, err := ListRunJobs(ctx, pool, deliveryRepo, id)
	if err != nil {
		t.Fatalf("list the stored jobs of run %d: %v", id, err)
	}
	for _, job := range jobs {
		if job.Name == name {
			return describeJobReplay(job.StartedAt, job.CompletedAt, job.Conclusion)
		}
	}
	return "no row"
}

func describeJobReplay(started, completed *time.Time, conclusion *DeliveryJobConclusion) string {
	at := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.UTC().Format(time.RFC3339)
	}
	concluded := "-"
	if conclusion != nil {
		concluded = string(*conclusion)
	}
	return fmt.Sprintf("%s..%s %s", at(started), at(completed), concluded)
}

// Attempt 1 of a tracked deploy run: its production job fails, and the job's completed event gets
// a whole listing that stores the failure. A re-run then stores attempt 2 running. Attempt 2's
// production job passes while the run still runs, and GitHub loses that job's event. A replay of
// attempt 1's event with a new holder lists the run's jobs once, as main does, and stores attempt
// 2's passing job: GitHub lists the latest attempt's jobs.
//
// A release whose job event receipt stands while the store holds the event's job (a row of its
// name, started no earlier, completed) fails it: attempt 1's failed row still matches attempt 1's
// event, so the replay lists nothing and the production job stays failed.
func TestAJobEventReplayedAfterATrackedRerunStoresTheNewAttemptsJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const id = jobReplayRerun
	jobReplayTrack(t, ctx, pool, jobReplayRunning(id, 1, jobReplayAt(0)))
	failedStart, failedEnd := jobReplayAt(1), jobReplayAt(9)
	fake := newJobReplayFake(t, id, jobReplayListed(jobReplayProduction, failedStart, &failedEnd, DeliveryJobConclusionFailure))
	event := jobReplayCompleted(t, "attempt-1-production-failed", id, jobReplayProduction, &failedStart, failedEnd, DeliveryJobConclusionFailure)

	if armed, listings := fake.receive(t, ctx, pool, event); armed != 1 || listings != 1 {
		t.Fatalf("control: attempt 1's job event armed %d reads and made %d listings; want one of each", armed, listings)
	}
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeJobReplay(&failedStart, &failedEnd, new(DeliveryJobConclusionFailure)); got != want {
		t.Fatalf("control: after attempt 1's job event the production job is [%s]; want attempt 1's failure [%s]", got, want)
	}

	jobReplayTrack(t, ctx, pool, jobReplayRunning(id, 2, jobReplayAt(60)))
	passedStart, passedEnd := jobReplayAt(61), jobReplayAt(69)
	fake.list(jobReplayListed(jobReplayProduction, passedStart, &passedEnd, DeliveryJobConclusionSuccess))
	armed, listings := fake.receive(t, ctx, pool, event)
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeJobReplay(&passedStart, &passedEnd, new(DeliveryJobConclusionSuccess)); armed != 1 || listings != 1 || got != want {
		t.Fatalf("the replay of attempt 1's job event, after attempt 2's production job passed, armed %d reads, made %d listings and left the production job [%s]; want one listing and attempt 2's passing job [%s]",
			armed, listings, got, want)
	}
}

// One attempt of a tracked deploy run runs three jobs: lint, the production job and smoke. Lint
// finishes first, and its event gets a whole listing in which the production job and smoke still
// run. The production job then passes, and GitHub loses its event; smoke still runs. A replay of
// lint's event with a new holder lists the run's jobs once, as main does, and stores the production
// job passing.
//
// A release whose job event receipt stands while the store holds the event's own job fails it:
// lint's row still matches lint's event exactly, so the replay lists nothing and the production
// job stays running.
func TestAJobEventReplayedWhileItsRunRunsStoresTheOtherJobsThatFinishedSince(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const id = jobReplayOthers
	jobReplayTrack(t, ctx, pool, jobReplayRunning(id, 1, jobReplayAt(0)))
	lintStart, lintEnd := jobReplayAt(1), jobReplayAt(3)
	productionStart, productionEnd := jobReplayAt(4), jobReplayAt(9)
	lint := jobReplayListed("lint", lintStart, &lintEnd, DeliveryJobConclusionSuccess)
	smoke := jobReplayListed("smoke", jobReplayAt(4), nil, "")
	fake := newJobReplayFake(t, id, lint, jobReplayListed(jobReplayProduction, productionStart, nil, ""), smoke)
	event := jobReplayCompleted(t, "lint-passed", id, "lint", &lintStart, lintEnd, DeliveryJobConclusionSuccess)

	if armed, listings := fake.receive(t, ctx, pool, event); armed != 1 || listings != 1 {
		t.Fatalf("control: lint's job event armed %d reads and made %d listings; want one of each", armed, listings)
	}
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeJobReplay(&productionStart, nil, nil); got != want {
		t.Fatalf("control: after lint's job event the production job is [%s]; want it running [%s]", got, want)
	}

	fake.list(lint, jobReplayListed(jobReplayProduction, productionStart, &productionEnd, DeliveryJobConclusionSuccess), smoke)
	armed, listings := fake.receive(t, ctx, pool, event)
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeJobReplay(&productionStart, &productionEnd, new(DeliveryJobConclusionSuccess)); armed != 1 || listings != 1 || got != want {
		t.Fatalf("the replay of lint's job event, after the production job passed, armed %d reads, made %d listings and left the production job [%s]; want one listing and the passing job [%s]",
			armed, listings, got, want)
	}
}

// Two jobs of one tracked deploy run share the production job's display name, and the store keys
// a run's jobs by name (UpsertRunJobs folds a listing's jobs of one name into one row). The
// production job passes. Its event gets a whole listing that lists only the other job of that name,
// which started later and failed, so the store holds the failure. GitHub then lists both jobs, the
// passing production job last, and UpsertRunJobs folds them into the passing row. A replay of the
// event with a new holder lists the run's jobs once, as main does, and stores the passing row.
//
// A release whose job event receipt stands while the store holds a row of the event's name that
// started no earlier and completed fails it: the failed row matches the event, so the replay lists
// nothing and the production job stays failed.
func TestAJobEventReplayedAfterASameNameJobChangedStoresTheFoldedRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const id = jobReplaySameName
	jobReplayTrack(t, ctx, pool, jobReplayRunning(id, 1, jobReplayAt(0)))
	passedStart, passedEnd := jobReplayAt(1), jobReplayAt(9)
	otherStart, otherEnd := jobReplayAt(5), jobReplayAt(7)
	other := jobReplayListed(jobReplayProduction, otherStart, &otherEnd, DeliveryJobConclusionFailure)
	fake := newJobReplayFake(t, id, other)
	event := jobReplayCompleted(t, "production-passed", id, jobReplayProduction, &passedStart, passedEnd, DeliveryJobConclusionSuccess)

	if armed, listings := fake.receive(t, ctx, pool, event); armed != 1 || listings != 1 {
		t.Fatalf("control: the production job's event armed %d reads and made %d listings; want one of each", armed, listings)
	}
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeJobReplay(&otherStart, &otherEnd, new(DeliveryJobConclusionFailure)); got != want {
		t.Fatalf("control: after a listing of only the other job of the name, the production row is [%s]; want the other job's failure [%s]", got, want)
	}

	fake.list(other, jobReplayListed(jobReplayProduction, passedStart, &passedEnd, DeliveryJobConclusionSuccess))
	armed, listings := fake.receive(t, ctx, pool, event)
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeJobReplay(&passedStart, &passedEnd, new(DeliveryJobConclusionSuccess)); armed != 1 || listings != 1 || got != want {
		t.Fatalf("the replay of the production job's event, once GitHub lists both jobs of the name, armed %d reads, made %d listings and left the production row [%s]; want one listing and the passing row [%s]",
			armed, listings, got, want)
	}
}

// A tracked deploy run whose attempt 1 stored its production job failed. A re-run stores attempt
// 2 running. Attempt 2's production job passes, and its event carries no start. The event's read
// gets a whole listing that lists no job (total_count 0), so the store keeps attempt 1's failed row.
// GitHub then lists attempt 2's passing production job. A replay of the event with a new holder
// lists the run's jobs once, as main does, and stores the passing job.
//
// A release whose job event receipt stands while the store holds a completed row of the event's
// name, any row when the event gives no start, fails it: attempt 1's failed row matches the event,
// so the replay lists nothing and the production job stays failed.
func TestAJobEventWithNoStartReplayedAfterAnEmptyListingStoresItsJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const id = jobReplayNoStart
	jobReplayTrack(t, ctx, pool, jobReplayRunning(id, 1, jobReplayAt(0)))
	oldStart, oldEnd := jobReplayAt(1), jobReplayAt(9)
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, id, new(1), []DeliveryRunJob{{
		Repo: deliveryRepo, RunID: id, Name: jobReplayProduction,
		StartedAt: &oldStart, CompletedAt: &oldEnd, Conclusion: new(DeliveryJobConclusionFailure),
	}}, ListedWhileRunning()); err != nil {
		t.Fatalf("store attempt 1's failed production job of run %d: %v", id, err)
	}
	jobReplayTrack(t, ctx, pool, jobReplayRunning(id, 2, jobReplayAt(60)))
	fake := newJobReplayFake(t, id)
	passedStart, passedEnd := jobReplayAt(61), jobReplayAt(69)
	event := jobReplayCompleted(t, "production-passed-no-start", id, jobReplayProduction, nil, passedEnd, DeliveryJobConclusionSuccess)

	if armed, listings := fake.receive(t, ctx, pool, event); armed != 1 || listings != 1 {
		t.Fatalf("control: the job event with no start armed %d reads and made %d listings; want one of each", armed, listings)
	}
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeJobReplay(&oldStart, &oldEnd, new(DeliveryJobConclusionFailure)); got != want {
		t.Fatalf("control: after the empty listing the production job is [%s]; want attempt 1's failure kept [%s]", got, want)
	}

	fake.list(jobReplayListed(jobReplayProduction, passedStart, &passedEnd, DeliveryJobConclusionSuccess))
	armed, listings := fake.receive(t, ctx, pool, event)
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeJobReplay(&passedStart, &passedEnd, new(DeliveryJobConclusionSuccess)); armed != 1 || listings != 1 || got != want {
		t.Fatalf("the replay of the job event with no start, once GitHub lists attempt 2's production job, armed %d reads, made %d listings and left the production job [%s]; want one listing and the passing job [%s]",
			armed, listings, got, want)
	}
}

// Three job events of one tracked deploy run that still runs, handled within jobQuiet of each
// other, are one burst and cost one listing of the run's jobs. A replay of the same three events
// with a new holder costs one listing again, and so does a second replay: the run's stored jobs are
// not final while it runs, so main's cost, one listing per run per burst, is the cost of each
// replay. A burst waits at most jobMaxWait: events one second apart for longer than that cost two
// listings.
//
// A release whose job event receipts stand while the store holds each event's job fails it: the
// replays list nothing.
func TestJobEventsOfAnUnfinishedRunCostOneJobsListingPerRunPerBurstOnEachReplay(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const id = jobReplayBurst
	jobReplayTrack(t, ctx, pool, jobReplayRunning(id, 1, jobReplayAt(0)))
	type job struct {
		name       string
		start, end time.Time
	}
	jobs := []job{
		{"build", jobReplayAt(1), jobReplayAt(3)},
		{jobReplayProduction, jobReplayAt(4), jobReplayAt(9)},
		{"post-release", jobReplayAt(10), jobReplayAt(12)},
	}
	var listed []map[string]any
	var events []jobReplayEvent
	for _, j := range jobs {
		listed = append(listed, jobReplayListed(j.name, j.start, &j.end, DeliveryJobConclusionSuccess))
		events = append(events, jobReplayCompleted(t, "burst-"+j.name, id, j.name, &j.start, j.end, DeliveryJobConclusionSuccess))
	}
	fake := newJobReplayFake(t, id, listed...)

	if armed, listings := fake.receive(t, ctx, pool, events...); armed != 1 || listings != 1 {
		t.Fatalf("the burst of %d job events armed %d reads and made %d listings; want one of each", len(events), armed, listings)
	}
	for replay := 1; replay <= 2; replay++ {
		if armed, listings := fake.receive(t, ctx, pool, events...); armed != 1 || listings != 1 {
			t.Fatalf("replay %d of the burst's %d job events, while the run runs, armed %d reads and made %d listings; want one of each, as main",
				replay, len(events), armed, listings)
		}
	}

	before := fake.listings.Load()
	clock := fakeIntakeClock()
	holder := newJobIntake(tuningFor(t), nil, pool, nil, fake.client, clock, loadedSettingsCache(t, ctx, pool))
	for second := range 12 {
		holder.receive(withDeliveryID(ctx, fmt.Sprintf("steady-%d", second)), events[0].payload)
		clock.Advance(time.Second)
	}
	clock.Advance(jobMaxWait)
	if listings := fake.listings.Load() - before; listings != 2 {
		t.Fatalf("job events one second apart for 12 seconds made %d listings; want 2, as a burst waits at most %s", listings, jobMaxWait)
	}
}
