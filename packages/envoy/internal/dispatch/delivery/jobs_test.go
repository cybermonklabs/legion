package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type jobsFake struct {
	*fakeGitHub
	calls      atomic.Int32
	mu         sync.Mutex
	production map[string]any
	answer     func(w http.ResponseWriter, r *http.Request) bool
}

func newJobsFake(t *testing.T) *jobsFake {
	t.Helper()
	fake := &jobsFake{fakeGitHub: newFakeGitHub(t)}
	fake.production = map[string]any{
		"name": "widgets-release / widgets-release", "started_at": "2026-09-03T12:05:00Z",
		"completed_at": "2026-09-03T12:09:00Z", "conclusion": "success",
	}
	fake.handle("GET /repos/acme/widgets/actions/runs/500/jobs", func(w http.ResponseWriter, r *http.Request) {
		fake.calls.Add(1)
		fake.mu.Lock()
		answer, production := fake.answer, fake.production
		fake.mu.Unlock()
		if answer != nil && answer(w, r) {
			return
		}
		mustEncode(t, w, map[string]any{"total_count": 2, "jobs": []map[string]any{
			{"name": "build", "started_at": "2026-09-03T12:00:00Z", "completed_at": "2026-09-03T12:04:00Z", "conclusion": "success"},
			production,
		}})
	})
	return fake
}

func seedRunningDeployRun(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(500, DeliveryRunKindDeploy, started.Add(-time.Minute), started)); err != nil {
		t.Fatalf("seed run 500: %v", err)
	}
}

func jobPayload(repo string, runID int64) string {
	payload, _ := json.Marshal(map[string]string{
		"kind": "job", "repo": repo, "run_id": fmt.Sprint(runID), "job_id": "9001",
		"name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success",
	})
	return string(payload)
}

func readJobsComplete(t *testing.T, ctx context.Context, pool *store.Pool, runID int64) bool {
	t.Helper()
	var complete bool
	if err := pool.QueryRow(ctx, `select jobs_complete from delivery_runs where repo = 'acme/widgets' and run_id = $1`, runID).Scan(&complete); err != nil {
		t.Fatalf("read jobs_complete of run %d: %v", runID, err)
	}
	return complete
}

func TestAJobOfATrackedDeployRunRecordsItsJobsWhileItRuns(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	before := latestChange(t, ctx, pool)
	fake := newJobsFake(t)
	fake.mu.Lock()
	fake.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		mustEncode(t, w, map[string]any{"total_count": 3, "jobs": []map[string]any{
			{"name": "build", "started_at": "2026-09-03T12:00:00Z", "completed_at": "2026-09-03T12:04:00Z", "conclusion": "success"},
			{"name": "widgets-release / widgets-release", "started_at": "2026-09-03T12:05:00Z", "completed_at": "2026-09-03T12:09:00Z", "conclusion": "success"},
			{"name": "post-release", "started_at": "2026-09-03T12:10:00Z", "completed_at": nil, "conclusion": nil},
		}})
		return true
	}
	fake.mu.Unlock()
	clock := fakeIntakeClock()
	natsClient := intakeTestClient(t)
	jobs := newJobIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); jobs.Run(runCtx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the job intake's Run to return once its context ended", done)
	})
	waitFor(t, func() bool {
		info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchJobDurable)
		return err == nil && info.PushBound
	}, func() string { return "the job intake never bound its durable" })

	publishGitHubEnvelope(t, natsClient, "notifications.github.acme.widgets.job.500.completed", jobPayload("acme/widgets", 500))
	waitFor(t, func() bool { return len(clock.Armed()) == 1 }, func() string { return "the job event scheduled no read" })
	if calls := fake.calls.Load(); calls != 0 {
		t.Fatalf("read the jobs %d times before the burst went quiet", calls)
	}
	clock.Advance(jobQuiet)

	if calls := fake.calls.Load(); calls != 1 {
		t.Fatalf("jobs reads = %d, want 1", calls)
	}
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 500)
	if err != nil {
		t.Fatalf("ListRunJobs: %v", err)
	}
	var production *DeliveryRunJob
	for i := range stored {
		if stored[i].Name == "widgets-release / widgets-release" {
			production = &stored[i]
		}
	}
	if production == nil || production.CompletedAt == nil || production.Conclusion == nil || *production.Conclusion != DeliveryJobConclusionSuccess {
		t.Fatalf("the production job = %+v, want it stored finished with success", production)
	}
	if readJobsComplete(t, ctx, pool, 500) {
		t.Fatal("jobs_complete = true for a run that has not ended")
	}
	changes := changesAfter(t, ctx, pool, before)
	if !slices.ContainsFunc(changes, func(c Change) bool { return c.Kind == "run_job" && c.Ref == "500" }) {
		t.Fatalf("changes = %+v, want a run_job change of run 500", changes)
	}
}

func TestAJobIntakeRecordsTheConfiguredProductionApplyStep(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const step = "Run ./.github/actions/apply"
	settings.ProductionApplyStepName = new(step)
	if _, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("set production apply step: %v", err)
	}
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	fake.mu.Lock()
	fake.production = map[string]any{
		"name": "widgets-release / widgets-release", "started_at": "2026-09-03T12:05:00Z",
		"completed_at": "2026-09-03T12:09:00Z", "conclusion": "success",
		"steps": []map[string]any{{"name": step, "conclusion": "success"}},
	}
	fake.mu.Unlock()
	clock := fakeIntakeClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	jobs.receive(ctx, jobPayload("acme/widgets", 500))
	clock.Advance(jobQuiet)
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 500)
	if err != nil || len(stored) != 2 {
		t.Fatalf("ListRunJobs = %+v, %v; want the two fetched jobs", stored, err)
	}
	for _, job := range stored {
		if job.Name != "widgets-release / widgets-release" {
			continue
		}
		if job.ApplyStep == nil || *job.ApplyStep != step || job.ApplyStepConclusion == nil || *job.ApplyStepConclusion != DeliveryJobConclusionSuccess {
			t.Fatalf("production job = %+v, want configured apply step success", job)
		}
		return
	}
	t.Fatal("the stored jobs have no production job")
}

func TestAJobOfAnUntrackedRunCostsNoGitHubCall(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newJobsFake(t)
	clock := fakeIntakeClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	jobs.receive(ctx, jobPayload("acme/widgets", 999))
	clock.Advance(jobMaxWait)
	if armed, calls, mints := len(clock.Armed()), fake.calls.Load(), fake.tokenMints.Load(); armed != 0 || calls != 0 || mints != 0 {
		t.Fatalf("an untracked run's job: %d timers, %d jobs reads, %d token mints, want none", armed, calls, mints)
	}
}

func TestAJobOfAnotherRepositoryIsIgnored(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	clock := fakeIntakeClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	jobs.receive(ctx, jobPayload("acme/other", 500))
	clock.Advance(jobMaxWait)
	if armed, calls, mints := len(clock.Armed()), fake.calls.Load(), fake.tokenMints.Load(); armed != 0 || calls != 0 || mints != 0 {
		t.Fatalf("another repository's job: %d timers, %d jobs reads, %d token mints, want none", armed, calls, mints)
	}
}

// TestAJobOfTheDeployRepositorySpelledInCapitalsRecordsItsJobs: GitHub spells a job's repository as
// the repository does, and the settings hold it in lower case, so a job of Acme/Widgets is a job of
// the deploy repository acme/widgets, and its run's jobs are stored under the setting.
func TestAJobOfTheDeployRepositorySpelledInCapitalsRecordsItsJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	clock := fakeIntakeClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	jobs.receive(ctx, jobPayload("Acme/Widgets", 500))
	clock.Advance(jobQuiet)
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 500)
	if err != nil || len(stored) != 2 {
		t.Fatalf("jobs of run 500 under acme/widgets = %+v, %v; want the two listed jobs", stored, err)
	}
}

// TestABurstOfJobsOfOneRunReadsItsJobsOnce: thirty job events of one run within a second are one
// read.
func TestABurstOfJobsOfOneRunReadsItsJobsOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	clock := fakeIntakeClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	for range 30 {
		jobs.receive(ctx, jobPayload("acme/widgets", 500))
		clock.Advance(time.Second / 30)
	}
	clock.Advance(jobQuiet)
	if calls := fake.calls.Load(); calls != 1 {
		t.Fatalf("thirty events within a second made %d reads, want 1", calls)
	}
}

func TestABurstThatKeepsComingStillReadsWithinTenSeconds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	clock := fakeIntakeClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	for second := range 15 {
		jobs.receive(ctx, jobPayload("acme/widgets", 500))
		clock.Advance(time.Second)
		if second == 9 {
			if calls := fake.calls.Load(); calls != 1 {
				t.Fatalf("reads at ten seconds = %d, want 1", calls)
			}
		}
	}
	clock.Advance(jobQuiet)
	if calls := fake.calls.Load(); calls != 2 {
		t.Fatalf("reads once the burst ended = %d, want 2", calls)
	}
}

func TestAStaleJobsReadStaysForTheBackfill(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	ended := started.Add(15 * time.Minute)
	success := DeliveryRunConclusionSuccess
	run := changeTestRun(500, DeliveryRunKindDeploy, started.Add(-time.Minute), started)
	run.CompletedAt, run.Conclusion = &ended, &success
	completed := make(chan error, 1)
	fake.mu.Lock()
	fake.production = map[string]any{
		"name": "widgets-release / widgets-release", "started_at": "2026-09-03T12:05:00Z",
		"completed_at": nil, "conclusion": nil,
	}
	fake.answer = func(_ http.ResponseWriter, _ *http.Request) bool {
		completed <- UpsertRun(ctx, pool, run)
		return false
	}
	fake.mu.Unlock()

	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), fakeIntakeClock(), nil)
	jobs.read(ctx, runKey{repo: "acme/widgets", runID: 500}, Production{})
	if err := testwait.Receive(t, "the run completion the job read's answer stores", completed); err != nil {
		t.Fatalf("store the run completion: %v", err)
	}
	skip, err := ListRunIDsSkippingJobs(ctx, pool, "acme/widgets", []FetchedRun{{RunID: 500, CompletedAt: &ended}})
	if err != nil {
		t.Fatalf("ListRunIDsSkippingJobs after stale read: %v", err)
	}
	if skip[500] {
		t.Fatal("a stale jobs read marked the run complete, so the backfill cannot finish its production job")
	}

	finished := started.Add(9 * time.Minute)
	jobSuccess := DeliveryJobConclusionSuccess
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 500, nil, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 500, Name: "build", StartedAt: &started, CompletedAt: &finished, Conclusion: &jobSuccess},
		{Repo: "acme/widgets", RunID: 500, Name: "widgets-release / widgets-release", StartedAt: &started, CompletedAt: &finished, Conclusion: &jobSuccess},
	}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("store the completion listing: %v", err)
	}
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 500)
	if err != nil {
		t.Fatalf("ListRunJobs after completion listing: %v", err)
	}
	for _, job := range stored {
		if job.CompletedAt == nil || !job.CompletedAt.Equal(finished) {
			t.Fatalf("job %q after the completion listing = %+v, want completed at %v", job.Name, job, finished)
		}
	}
}

func TestAReadThatLandsAfterTheRunEndedUndoesNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	fake.mu.Lock()
	fake.production = map[string]any{"name": "widgets-release / widgets-release", "started_at": "2026-09-03T12:05:00Z", "completed_at": nil, "conclusion": nil}
	fake.answer = func(w http.ResponseWriter, r *http.Request) bool {
		close(entered)
		<-released
		return false
	}
	fake.mu.Unlock()
	clock := fakeIntakeClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newHoldingClient(), clock, loadedSettingsCache(t, ctx, pool))
	jobs.receive(ctx, jobPayload("acme/widgets", 500))
	joinRead := clock.StartMove("the move that runs the job intake's read", clock.Now().Add(jobQuiet))
	t.Cleanup(func() { joinRead(t) })
	t.Cleanup(release)
	testwait.Receive(t, "the job intake's read, which the move fires, to reach GitHub", entered)

	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	ended, finished := started.Add(15*time.Minute), started.Add(9*time.Minute)
	success := DeliveryRunConclusionSuccess
	run := changeTestRun(500, DeliveryRunKindDeploy, started.Add(-time.Minute), started)
	run.CompletedAt, run.Conclusion = &ended, &success
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("end the run: %v", err)
	}
	jobSuccess := DeliveryJobConclusionSuccess
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 500, nil, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 500, Name: "build", StartedAt: &started, CompletedAt: &finished, Conclusion: &jobSuccess},
		{Repo: "acme/widgets", RunID: 500, Name: "widgets-release / widgets-release", StartedAt: &started, CompletedAt: &finished, Conclusion: &jobSuccess},
	}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("store the ended run's jobs: %v", err)
	}
	release()
	joinRead(t)

	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 500)
	if err != nil {
		t.Fatalf("ListRunJobs: %v", err)
	}
	for _, job := range stored {
		if job.CompletedAt == nil || job.Conclusion == nil || *job.Conclusion != jobSuccess {
			t.Fatalf("job %q after the late read = %+v, want it still finished", job.Name, job)
		}
	}
	if !readJobsComplete(t, ctx, pool, 500) {
		t.Fatal("jobs_complete went back to false after a late read")
	}
}

// If this test fails because it is brittle, delete it.
func TestAJobsReadThatFailsIsLoggedAndTheRunIsReadAtItsEnd(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	before := latestChange(t, ctx, pool)
	fake := newJobsFake(t)
	fake.mu.Lock()
	fake.answer = func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"Internal Server Error"}`))
		return true
	}
	fake.mu.Unlock()
	clock := fakeIntakeClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	jobs.receive(ctx, jobPayload("acme/widgets", 500))
	clock.Advance(jobQuiet)

	if calls := fake.calls.Load(); calls != 1 {
		t.Fatalf("jobs reads = %d, want 1", calls)
	}
	warned := slices.ContainsFunc(logs(), func(record map[string]any) bool {
		return record["level"] == "WARN" && record["run_id"] == float64(500)
	})
	if !warned {
		t.Fatalf("no WARN naming run 500 among %v", logs())
	}
	if changes := changesAfter(t, ctx, pool, before); len(changes) != 0 {
		t.Fatalf("a failed read logged %+v, want nothing", changes)
	}
	if stored, err := ListRunJobs(ctx, pool, "acme/widgets", 500); err != nil || len(stored) != 0 {
		t.Fatalf("jobs after a failed read = %+v, %v, want none", stored, err)
	}
	ended := time.Date(2026, 9, 3, 12, 15, 0, 0, time.UTC)
	skip, err := ListRunIDsSkippingJobs(ctx, pool, "acme/widgets", []FetchedRun{{RunID: 500, CompletedAt: &ended}})
	if err != nil || skip[500] {
		t.Fatalf("the backfill skips run 500 after a failed read (%v), want it listed", err)
	}
}

type concurrentJobClock struct {
	*clocktest.Fake
	fired sync.WaitGroup
}

func newConcurrentJobClock() *concurrentJobClock {
	return &concurrentJobClock{Fake: fakeIntakeClock()}
}

func (c *concurrentJobClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	return c.Fake.AfterFunc(d, func() { c.fired.Go(f) })
}

func (c *concurrentJobClock) fireAll() *sync.WaitGroup {
	if armed := c.Armed(); len(armed) > 0 {
		c.Set(armed[len(armed)-1])
	}
	return &c.fired
}

type slotWaitContext struct {
	context.Context
	entered atomic.Int32
}

func newSlotWaitContext() *slotWaitContext {
	return &slotWaitContext{Context: context.Background()}
}

func (c *slotWaitContext) Done() <-chan struct{} {
	caller := make([]uintptr, 1)
	if runtime.Callers(2, caller) == 1 {
		if frame, _ := runtime.CallersFrames(caller).Next(); strings.HasSuffix(frame.Function, ".(*JobIntake).fire") {
			c.entered.Add(1)
		}
	}
	return nil
}

// If this test fails because it is brittle, delete it.
func TestTheJobIntakeReadsAtMostABoundedNumberOfRunsAtOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const runs = 3 * reconcilePartialConcurrency
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	for id := int64(600); id < 600+runs; id++ {
		if err := UpsertRun(ctx, pool, changeTestRun(id, DeliveryRunKindDeploy, started.Add(-time.Minute), started)); err != nil {
			t.Fatalf("seed run %d: %v", id, err)
		}
	}
	var inFlight, most, reads atomic.Int32
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}/jobs", func(w http.ResponseWriter, _ *http.Request) {
		now := inFlight.Add(1)
		for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
		}
		<-release
		inFlight.Add(-1)
		reads.Add(1)
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{
			{"name": "build", "started_at": "2026-09-03T12:00:00Z", "completed_at": "2026-09-03T12:04:00Z", "conclusion": "success"},
		}})
	})
	github := fake.newHoldingClient()
	t.Cleanup(releaseOnce)

	clock := newConcurrentJobClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, github, clock, nil)
	waits := newSlotWaitContext()
	jobs.ctx = waits
	for id := int64(600); id < 600+runs; id++ {
		jobs.schedule(runKey{repo: "acme/widgets", runID: id}, Production{}, jobEvent{})
	}
	fired := clock.fireAll()
	t.Cleanup(func() {
		releaseOnce()
		testwait.Returns(t, "every run's jobs read the fake clock fired to return once its listing was released", fired.Wait)
	})
	testwait.Until(t, "every run's burst to have ended, every run's read to be in its slot wait, every read slot to be taken and each slot holder's read to be at GitHub", func() (string, bool) {
		jobs.mu.Lock()
		pending := len(jobs.pending)
		jobs.mu.Unlock()
		entered, slots, flying, seen := int(waits.entered.Load()), len(jobs.reads), int(inFlight.Load()), int(most.Load())
		return fmt.Sprintf("%d runs' bursts pending, %d of %d runs' reads entered their slot wait, %d of %d read slots taken, %d reads in flight, at most %d seen at once", pending, entered, runs, slots, cap(jobs.reads), flying, seen),
			pending == 0 && entered == runs && slots == cap(jobs.reads) && flying >= slots && seen >= flying
	})
	testwait.Span(t, 500*time.Millisecond, "a run waiting for a slot is a goroutine parked on the slot channel, and one that went on from that wait with no slot is a goroutine on its way to GitHub: neither the intake's state (its pending runs are gone as each fires, and its slot channel counts the slots taken, not its waiters) nor the fake GitHub, which sees only reads that arrived, tells the two apart; only the process's goroutine dump does, which the package keeps to serial rows (deliveryTestParallelism), and the code does network I/O, so no synctest bubble reaches it")
	if got := most.Load(); got != reconcilePartialConcurrency {
		t.Fatalf("%d of %d runs' jobs read at once, want at most %d", got, runs, reconcilePartialConcurrency)
	}

	releaseOnce()
	testwait.Returns(t, "every run's jobs read to return once the listings were released", fired.Wait)
	if got := reads.Load(); got != runs {
		t.Fatalf("jobs reads = %d, want one for each of the %d runs", got, runs)
	}
	if got := most.Load(); got != reconcilePartialConcurrency {
		t.Fatalf("%d runs' jobs read at once by the end, want at most %d", got, reconcilePartialConcurrency)
	}
}

// If this test fails because it is brittle, delete it.
func TestAQueuedJobReadsDeadlineStartsOnceItHoldsItsSlot(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	const runs = reconcilePartialConcurrency + 1
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	for id := int64(700); id < 700+runs; id++ {
		if err := UpsertRun(ctx, pool, changeTestRun(id, DeliveryRunKindDeploy, started.Add(-time.Minute), started)); err != nil {
			t.Fatalf("seed run %d: %v", id, err)
		}
	}
	held, waited := make(chan struct{}), make(chan struct{})
	releaseHeld, releaseWaited := sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(waited) })
	var mu sync.Mutex
	reached := map[string]bool{}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gate := held
		if len(reached) == reconcilePartialConcurrency {
			gate = waited
		}
		reached[r.PathValue("run_id")] = true
		mu.Unlock()
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{
			{"name": "build", "started_at": "2026-09-03T12:00:00Z", "completed_at": "2026-09-03T12:04:00Z", "conclusion": "success"},
		}})
	})
	reachedGitHub := func() map[string]bool {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(reached)
	}

	clock := newConcurrentJobClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newHoldingClient(), clock, nil)
	waits := newSlotWaitContext()
	jobs.ctx = waits
	for id := int64(700); id < 700+runs; id++ {
		jobs.schedule(runKey{repo: "acme/widgets", runID: id}, Production{}, jobEvent{})
	}
	fired := clock.fireAll()
	t.Cleanup(func() {
		releaseHeld()
		releaseWaited()
		testwait.Returns(t, "every run's jobs read the fake clock fired to return once its listing was released", fired.Wait)
	})

	testwait.Eventually(t, "every slot holder's listing to reach GitHub", func() bool {
		return len(reachedGitHub()) == reconcilePartialConcurrency
	})
	testwait.Until(t, "every run's read, the waiting run's among them, to have entered its wait for a read slot", func() (string, bool) {
		entered := waits.entered.Load()
		return fmt.Sprintf("%d of %d runs' reads entered their slot wait", entered, runs), entered == runs
	})
	if armed := clock.Armed(); len(armed) != reconcilePartialConcurrency {
		t.Fatalf("with every read slot held and one run waiting for a slot, the clock holds the deadlines %v, want only the %d slot holders': the waiting run armed its read's deadline before it held a slot", armed, reconcilePartialConcurrency)
	}
	var waiter int64
	atGitHub := reachedGitHub()
	for id := int64(700); id < 700+runs; id++ {
		if !atGitHub[fmt.Sprint(id)] {
			waiter = id
		}
	}
	failedRead := func() map[string]any {
		for _, record := range logs() {
			switch record["msg"] {
			case "dispatch delivery: read the jobs of a running deploy run; its end reads them again", "dispatch delivery: store the jobs of a running deploy run":
				if record["run_id"] == float64(waiter) {
					return record
				}
			}
		}
		return nil
	}

	clock.Advance(intakeMessageTimeout)
	tookSlot := clock.Now()
	releaseHeld()

	var failure map[string]any
	testwait.Until(t, fmt.Sprintf("run %d's listing to reach GitHub, or its read to fail", waiter), func() (string, bool) {
		reached := reachedGitHub()
		if failure = failedRead(); failure != nil || reached[fmt.Sprint(waiter)] {
			return fmt.Sprintf("run %d's listing reached GitHub (%t) or its read failed (%v)", waiter, reached[fmt.Sprint(waiter)], failure), true
		}
		return fmt.Sprintf("run %d's read logged no failure; the listings that reached GitHub are runs %v", waiter, slices.Sorted(maps.Keys(reached))), false
	})
	if failure != nil {
		t.Fatalf("run %d's read failed once it held a slot, the clock having moved %s past the moment its burst ended while it waited for one: %v", waiter, intakeMessageTimeout, failure)
	}
	armed := clock.AwaitArmed(t, fmt.Sprintf("run %d's read deadline, armed as it took a slot", waiter), 1)
	if want := tookSlot.Add(intakeMessageTimeout); len(armed) != 1 || !armed[0].Equal(want) {
		t.Fatalf("with run %d reading, the clock holds the deadlines %v, want only %v: %s past %v, when it took its slot", waiter, armed, want, intakeMessageTimeout, tookSlot)
	}
	releaseWaited()
	testwait.Until(t, fmt.Sprintf("run %d's jobs to be stored, or its read to fail", waiter), func() (string, bool) {
		var stored bool
		if err := pool.QueryRow(ctx, `select exists (select from delivery_run_jobs where repo = 'acme/widgets' and run_id = $1)`, waiter).Scan(&stored); err != nil {
			t.Fatalf("read run %d's stored jobs: %v", waiter, err)
		}
		if failure = failedRead(); stored || failure != nil {
			return fmt.Sprintf("run %d's jobs stored (%t) or its read failed (%v)", waiter, stored, failure), true
		}
		return fmt.Sprintf("run %d's jobs stored: %t; its read logged no failure; the listings that reached GitHub are runs %v", waiter, stored, slices.Sorted(maps.Keys(reachedGitHub()))), false
	})
	if failure != nil {
		t.Fatalf("run %d's read failed once it was released: %v", waiter, failure)
	}
	if failure := failedRead(); failure != nil {
		t.Fatalf("run %d's read stored its jobs and logged a failure: %v", waiter, failure)
	}
}

type holdingJobClock struct {
	*clocktest.Fake
	armedFirst chan struct{}
	release    chan struct{}
	first      sync.Once
}

func newHoldingJobClock() *holdingJobClock {
	return &holdingJobClock{
		Fake:       fakeIntakeClock(),
		armedFirst: make(chan struct{}), release: make(chan struct{}),
	}
}

func (c *holdingJobClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	timer := c.Fake.AfterFunc(d, f)
	holding := false
	c.first.Do(func() { holding = true })
	if holding {
		close(c.armedFirst)
		<-c.release
	}
	return timer
}

func TestAJobEventHandledAfterTheIntakeStoppedIsHandedBackToTheNextHolderAtOnce(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(501, DeliveryRunKindDeploy, started.Add(-time.Minute), started)); err != nil {
		t.Fatalf("seed run 501: %v", err)
	}
	fake := newJobsFake(t)
	clock := newHoldingJobClock()
	natsClient := intakeTestClient(t)
	jobs := newJobIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	runCtx, endRun := context.WithCancel(ctx)
	jobs.ctx = runCtx

	wanted := jobConsumerConfig(tuningFor(t))
	wanted.AckWait = 24 * time.Hour
	if err := natsClient.JS().DeleteConsumer(bus.Stream, wanted.Durable); err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("delete the job durable: %v", err)
	}
	if _, err := natsClient.JS().AddConsumer(bus.Stream, &wanted); err != nil {
		t.Fatalf("create the job durable: %v", err)
	}
	sub, err := jobs.subscribe(wanted.DeliverSubject)
	if err != nil {
		t.Fatalf("subscribe to the job durable: %v", err)
	}
	t.Cleanup(func() { _, _ = natsClient.DrainSubscription(sub) })
	delivery := delivering(&jobs.heldDurable)
	consumer := func() *natsgo.ConsumerInfo {
		info, err := natsClient.JS().ConsumerInfo(bus.Stream, wanted.Durable)
		if err != nil {
			t.Errorf("read the job durable: %v", err)
			return &natsgo.ConsumerInfo{}
		}
		return info
	}

	publishGitHubEnvelope(t, natsClient, "notifications.github.acme.widgets.job.500.completed", jobPayload("acme/widgets", 500))
	testwait.Receive(t, "the first job event to reach the read it schedules", clock.armedFirst)

	event := jobPayload("acme/widgets", 501)
	publishGitHubEnvelope(t, natsClient, "notifications.github.acme.widgets.job.501.completed", event)
	waitFor(t, func() bool { return queuedBehindKeys(delivery) == 1 }, func() string {
		return fmt.Sprintf("%d job events wait behind the first handler, want 1: %+v", queuedBehindKeys(delivery), consumer())
	})

	nextHolder := intakeTestClient(t)
	handedOver := make(chan *natsgo.Msg, 1)
	next, err := subscribeDurable(nextHolder, wanted, wanted.DeliverSubject, func(msg *natsgo.Msg) {
		if err := msg.Ack(); err != nil {
			t.Errorf("acknowledge the job event handed to the next holder: %v", err)
		}
		select {
		case handedOver <- msg:
		default:
		}
	})
	if err != nil {
		t.Fatalf("subscribe the next holder to the job durable: %v", err)
	}
	t.Cleanup(func() { _, _ = nextHolder.DrainSubscription(next) })

	endRun()
	if delivery.stopping.Load() {
		t.Fatal("the delivery was already stopping, so the row would measure the stop's own guard rather than the moment before it")
	}
	close(clock.release)
	waitFor(t, func() bool { return keysIdle(delivery) }, func() string {
		return fmt.Sprintf("the job event under test was never handled: %+v", consumer())
	})

	jobs.StopDelivering(testwait.Context(t))
	msg := testwait.Receive(t, "the next holder to be handed the job event the stopped intake hands back", handedOver)
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatalf("decode the envelope the next holder was handed: %v", err)
	}
	if envelope.Payload != event {
		t.Fatalf("the next holder was handed payload %q, want the event the stopped intake handed back %q", envelope.Payload, event)
	}

	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: read whether a job's run is tracked" {
			t.Errorf("the stopped intake read the event's run under the cancelled context: %v", record)
		}
	}
	if armed, calls, mints := len(clock.Armed()), fake.calls.Load(), fake.tokenMints.Load(); armed != 1 || calls != 0 || mints != 0 {
		t.Fatalf("after the stop: %d timers armed, %d jobs reads, %d token mints; want the first event's one timer and nothing of the event handled after the stop",
			armed, calls, mints)
	}
}

// A job event claims its receipt only once the read it scheduled stored the run's jobs, its job
// among them: an event whose holder stopped before its read ran, and one whose read failed, claim
// none, and a repeat of each reads the run's jobs; once a read stored them, a repeat of the event
// schedules nothing.
func TestAJobEventClaimsItsReceiptOnlyOnceItsReadStoredTheJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	var failing atomic.Bool
	fake.mu.Lock()
	fake.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		if !failing.Load() {
			return false
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"Internal Server Error"}`))
		return true
	}
	fake.mu.Unlock()
	event := withDeliveryID(ctx, "job-event-read-once")
	receipt := func() bool {
		t.Helper()
		claimed, err := effectClaimed(event, pool, effectJobEvent)
		if err != nil {
			t.Fatalf("read the job event's receipt: %v", err)
		}
		return claimed
	}
	holder := func() (*JobIntake, *clocktest.Fake) {
		t.Helper()
		clock := fakeIntakeClock()
		return newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool)), clock
	}

	stopped, stoppedClock := holder()
	stopped.receive(event, jobPayload("acme/widgets", 500))
	if armed := len(stoppedClock.Armed()); armed != 1 {
		t.Fatalf("the job event armed %d reads, want 1", armed)
	}
	stopped.stopPending()
	stoppedClock.Advance(jobMaxWait)
	if calls, claimed := fake.calls.Load(), receipt(); calls != 0 || claimed {
		t.Fatalf("a holder stopped before its read ran: jobs reads = %d, receipt claimed = %t; want no read and no receipt", calls, claimed)
	}

	failing.Store(true)
	failed, failedClock := holder()
	failed.receive(event, jobPayload("acme/widgets", 500))
	failedClock.Advance(jobQuiet)
	if calls, claimed := fake.calls.Load(), receipt(); calls != 1 || claimed {
		t.Fatalf("a repeat after the stop, whose read failed: jobs reads = %d, receipt claimed = %t; want 1 read and no receipt", calls, claimed)
	}

	failing.Store(false)
	stored, storedClock := holder()
	stored.receive(event, jobPayload("acme/widgets", 500))
	storedClock.Advance(jobQuiet)
	if calls, claimed := fake.calls.Load(), receipt(); calls != 2 || !claimed {
		t.Fatalf("a repeat after the failed read: jobs reads = %d, receipt claimed = %t; want 2 reads and the receipt", calls, claimed)
	}

	repeat, repeatClock := holder()
	repeat.receive(event, jobPayload("acme/widgets", 500))
	if armed := len(repeatClock.Armed()); armed != 0 {
		t.Fatalf("a repeat of an event whose read stored the jobs armed %d reads, want none", armed)
	}
	repeatClock.Advance(jobMaxWait)
	if calls := fake.calls.Load(); calls != 2 {
		t.Fatalf("jobs reads after the repeat = %d, want 2", calls)
	}
}

// Job events the release before this one handled carry no receipt (effectJobEvent), so their
// first replay after the deploy (a take-over's, from a held floor) cannot tell them from new
// events: while their run is tracked and running, the replay of every such event of the run costs
// one read of the run's jobs, however many events there are, which may be more than their first
// delivery cost (nothing, where the run was not tracked then). That read claims each event's
// receipt, so the next replay of them costs nothing.
func TestJobEventsTheReleaseBeforeHandledCostOneJobsReadPerRunOnTheirFirstReplay(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	events := []string{"job-event-old-release-1", "job-event-old-release-2", "job-event-old-release-3"}
	replay := func() (armed int) {
		t.Helper()
		clock := fakeIntakeClock()
		holder := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
		for _, id := range events {
			holder.receive(withDeliveryID(ctx, id), jobPayload("acme/widgets", 500))
		}
		armed = len(clock.Armed())
		clock.Advance(jobMaxWait)
		return armed
	}

	if armed := replay(); armed != 1 {
		t.Fatalf("the first replay of %d events of one run armed %d reads, want 1", len(events), armed)
	}
	if calls := fake.calls.Load(); calls != 1 {
		t.Fatalf("the first replay of %d events the release before handled made %d jobs reads, want 1 for their run", len(events), calls)
	}
	for _, id := range events {
		if claimed, err := effectClaimed(withDeliveryID(ctx, id), pool, effectJobEvent); err != nil || !claimed {
			t.Fatalf("event %s's receipt after the read stored the jobs: claimed = %t, %v; want claimed", id, claimed, err)
		}
	}
	if armed := replay(); armed != 0 {
		t.Fatalf("the next replay armed %d reads, want none", armed)
	}
	if calls := fake.calls.Load(); calls != 1 {
		t.Fatalf("jobs reads after the next replay = %d, want still 1", calls)
	}
}

// A job event whose read stored a jobs listing short of GitHub's total (not whole) claims no
// receipt, though the listing holds the event's job, so a repeat of it reads the jobs again; a
// whole listing then claims it.
func TestAJobEventWhoseJobsListingWasShortClaimsNoReceipt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	fake := newJobsFake(t)
	var short atomic.Bool
	short.Store(true)
	fake.mu.Lock()
	fake.answer = func(w http.ResponseWriter, _ *http.Request) bool {
		if !short.Load() {
			return false
		}
		mustEncode(t, w, map[string]any{"total_count": 3, "jobs": []map[string]any{
			{"name": "build", "started_at": "2026-09-03T12:00:00Z", "completed_at": "2026-09-03T12:04:00Z", "conclusion": "success"},
			{"name": "widgets-release / widgets-release", "started_at": "2026-09-03T12:05:00Z", "completed_at": "2026-09-03T12:09:00Z", "conclusion": "success"},
		}})
		return true
	}
	fake.mu.Unlock()
	event := withDeliveryID(ctx, "job-event-short-listing")
	receive := func() {
		t.Helper()
		clock := fakeIntakeClock()
		holder := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
		holder.receive(event, jobPayload("acme/widgets", 500))
		clock.Advance(jobMaxWait)
	}
	receipt := func() bool {
		t.Helper()
		claimed, err := effectClaimed(event, pool, effectJobEvent)
		if err != nil {
			t.Fatalf("read the job event's receipt: %v", err)
		}
		return claimed
	}

	receive()
	if calls, claimed := fake.calls.Load(), receipt(); calls != 1 || claimed {
		t.Fatalf("a read whose listing was short: jobs reads = %d, receipt claimed = %t; want 1 read and no receipt", calls, claimed)
	}
	short.Store(false)
	receive()
	if calls, claimed := fake.calls.Load(), receipt(); calls != 2 || !claimed {
		t.Fatalf("a repeat whose listing was whole: jobs reads = %d, receipt claimed = %t; want 2 reads and the receipt", calls, claimed)
	}
}
