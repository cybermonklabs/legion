package delivery

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// JobIntake records the jobs of a deploy run Dispatch already tracks as each job finishes, from the
// job events Envoy publishes for a run with no pull request, so a deploy shows once its production
// job finishes rather than when its run ends (LEGION-690). It reads a run's jobs from GitHub, never
// from the event, once per burst: a run's events within jobQuiet of each other are one read, and a
// burst never waits longer than jobMaxWait. A run it does not track costs no GitHub call.
//
// It has a durable consumer of its own rather than a kind in Intake's route: Intake handles at most
// intakeMaxAckPending messages at once with their GitHub calls inline, and a deploy run's thirty
// jobs finishing together would queue every merge behind them. Intake's own durable filters every
// GitHub subject, so it is handed job messages too, and acks them by their subject with no decode
// (intakeKey).
type JobIntake struct {
	pool   *store.Pool
	github *githubapp.Client
	// settings is the delivery settings a job event is checked against, shared with the intake
	// (StartIntakes): a message reads them from memory, not from delivery_settings.
	settings *SettingsCache
	// heldDurable is this intake's delivery from bus.DispatchJobDurable under the durable's own
	// hold and consumer lease, one name each per durable, so that a take-over stuck on the other
	// intake's durable does not keep this one from delivering. Its clock is what the bursts and the
	// reads are scheduled and bounded by (schedule, fire).
	heldDurable

	// ctx is Run's context: every read a timer starts runs under it, so a stopped process stops them.
	ctx context.Context

	// reads holds a slot for each read in flight. When many runs' bursts end at once, as on the
	// first start after an outage drains its backlog, at most reconcilePartialConcurrency runs'
	// jobs are read from GitHub at a time, the bound the reconcile completes pull requests under;
	// one listing per run at once would pass GitHub's 100 concurrent requests and rate-limit the
	// App.
	reads chan struct{}

	mu      sync.Mutex
	pending map[runKey]*pendingRun
}

type runKey struct {
	repo  string
	runID int64
}

// pendingRun is one run's burst: when its first event arrived, the production rule the newest
// event read, and the timer that reads the run's jobs once the burst goes quiet or has waited
// jobMaxWait.
type pendingRun struct {
	first      time.Time
	production Production
	timer      clock.Timer
}

const (
	jobSubject       = "notifications.github.*.*.job.>"
	jobQuiet         = 2 * time.Second
	jobMaxWait       = 10 * time.Second
	jobMaxAckPending = 64
	// jobAckWait only bounds a message the handler never reached: every message is acked on
	// receipt, before its checks.
	jobAckWait = 30 * time.Second
	// jobCheckTimeout bounds one message's indexed read (RunTracked).
	jobCheckTimeout = 10 * time.Second
)

// newJobIntake builds a JobIntake on natsClient, a connected client StartIntakes opens for it alone,
// scheduling and bounding its reads, and stopping, by c (heldDurable.clock), checking each job event
// against settings, and holding its durable and taking it over under a hold and a lease it takes on
// leases, timed by tuning. startIntakes hands c tuning's clock; a test hands it a clocktest.Fake it
// moves itself.
func newJobIntake(tuning *intakeTuning, natsClient *bus.Client, pool *store.Pool, leases DurableLeases, github *githubapp.Client, c intakeClock, settings *SettingsCache) *JobIntake {
	j := &JobIntake{
		pool: pool, github: github, settings: settings,
		ctx: context.Background(), pending: map[runKey]*pendingRun{},
		reads: make(chan struct{}, reconcilePartialConcurrency),
	}
	j.heldDurable = newHeldDurable(tuning, natsClient, leases, jobConsumerConfig, jobKey, j.deliver)
	j.clock = c
	return j
}

// jobKey keys every message of the job durable alike, and wants every one of them: the job intake
// handles them one at a time, in the order the durable delivers them, as it did on the
// subscription's own delivery goroutine before the keyed runner (deliver acks on receipt and
// holds no GitHub call).
func jobKey(*natsgo.Msg) (string, *contracts.Envelope, bool) { return "job", nil, true }

func (j *JobIntake) Run(ctx context.Context) {
	j.ctx = githubrate.WithCaller(ctx, IntakeCaller)
	defer j.stopPending()
	j.run(ctx)
}

// jobConsumerConfig is the durable's policy: deliveryConsumerConfig's shape with this consumer's
// name and filter, starting at new messages, since a job event older than the process says nothing
// the run's end event and the reconcile do not. takeOver decides where a take-over starts it, and
// whether it keeps it. Its FilterSubject, AckWait and MaxAckPending keep their values for the
// reason deliveryConsumerConfig gives, so it takes none of the intake's tuning.
func jobConsumerConfig(*intakeTuning) natsgo.ConsumerConfig {
	return natsgo.ConsumerConfig{
		Durable:        bus.DispatchJobDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubject:  jobSubject,
		DeliverPolicy:  natsgo.DeliverNewPolicy,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        jobAckWait,
		MaxAckPending:  jobMaxAckPending,
		Metadata:       consumerGenerationMetadata(),
	}
}

// deliver acks a job message on receipt, then hands its payload to receive. Acking first is safe:
// the run's end event (Intake) and the reconcile both read every job of a run, so a process that
// dies with a read pending loses only the early signal, and a message never waits on GitHub.
//
// A message it is handed once this intake has stopped is handed back instead, unread and
// unacknowledged (intakeDelivery.giveBack): its read would run under the cancelled Run context
// and fail there ("read whether a job's run is tracked"), so acknowledging it would spend the
// event's early signal on nothing. The two readings are the two ends of the stop. The delivery's
// own flag covers a message the callback routes once the stop has begun; Run's context covers
// the moment between run returning on its ctx (heldDurable.run) and the stop setting that flag,
// in which the keyed runner can still start a job queued behind the one in hand. What the
// hand-back answers, and whether it is published at all, is the stop's and the hold's to decide
// (intakeDelivery.handBack): the message stays outstanding either way, and the next holder is
// handed it.
func (j *JobIntake) deliver(d *intakeDelivery, message intakeMessage) {
	msg := message.msg
	if j.ctx.Err() != nil || d.stopping.Load() {
		d.tuning.log.Warn("dispatch delivery: the job intake stopped before this event was handled; handing it back", "subject", msg.Subject)
		d.giveBack(msg)
		return
	}
	// The acknowledgement waits for NATS at most the intake's callWait (callNATS; bus.ConnLockWait
	// outside tests): a stop waits for this handler. One NATS has not taken by then goes on without
	// it, and a failure is logged, as before: the event's read below does not depend on it.
	callNATS(d.tuning, "acknowledge job message", func() (struct{}, error) { return struct{}{}, msg.Ack() }, "subject", msg.Subject)
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		d.tuning.log.Error("dispatch delivery: decode job envelope", "subject", msg.Subject, "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(j.ctx, jobCheckTimeout)
	defer cancel()
	j.receive(ctx, envelope.Payload)
}

// receive schedules a read of the run a job event names, when it is a run of the deploy repository
// Dispatch already tracks: the repository is checked against the cached settings, and any other
// event costs at most one indexed read (RunTracked).
func (j *JobIntake) receive(ctx context.Context, payload string) {
	var job struct {
		Kind  string `json:"kind"`
		Repo  string `json:"repo"`
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(payload), &job); err != nil || job.Kind != "job" {
		return
	}
	settings := j.settings.Load()
	if settings == nil || job.Repo != settings.DeployRepo {
		return
	}
	runID, err := strconv.ParseInt(job.RunID, 10, 64)
	if err != nil {
		j.tuning.log.Warn("dispatch delivery: job event with a malformed run_id", "run_id", job.RunID)
		return
	}
	tracked, err := RunTracked(ctx, j.pool, job.Repo, runID)
	if err != nil {
		j.tuning.log.Error("dispatch delivery: read whether a job's run is tracked", "repo", job.Repo, "run_id", runID, "error", err)
		return
	}
	if !tracked {
		return
	}
	j.schedule(runKey{repo: job.Repo, runID: runID}, settings.Production())
}

// schedule starts a run's burst or moves its read to jobQuiet after this event, but never past
// jobMaxWait after the burst's first event, on the intake's clock. A later event replaces
// production so a settings update observed before that event governs the deferred read. The read's
// timer is armed for its moment as the wait from the clock's present at the arm, so a clock that
// moved since the event's reading fires it at that moment all the same, or at once once it has
// passed.
func (j *JobIntake) schedule(key runKey, production Production) {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.clock.Now()
	run, ok := j.pending[key]
	if !ok {
		run = &pendingRun{first: now}
		j.pending[key] = run
	} else {
		run.timer.Stop()
	}
	run.production = production
	due := now.Add(jobQuiet)
	if limit := run.first.Add(jobMaxWait); limit.Before(due) {
		due = limit
	}
	run.timer = j.clock.AfterFunc(due.Sub(j.clock.Now()), func() { j.fire(key, run) })
}

// fire ends a run's burst and reads its jobs once a read slot is free (reads). An event that
// arrives during the read starts the next burst. Two reads of one run may overlap: the one that
// lands last writes each job it lists finished, whichever GitHub answered first, and no read
// replaces a finished job with an unfinished one (UpsertRunJobs). A read that changes the jobs
// after their final listing leaves them no longer matching that listing's digest, so the reconcile
// lists the run again (ListRunIDsSkippingJobs). The read's deadline, the intake's message timeout
// (intakeTuning.messageTimeout) on its clock, starts once it has its slot.
func (j *JobIntake) fire(key runKey, run *pendingRun) {
	j.mu.Lock()
	if j.pending[key] != run {
		j.mu.Unlock()
		return
	}
	delete(j.pending, key)
	j.mu.Unlock()
	select {
	case j.reads <- struct{}{}:
	case <-j.ctx.Done():
		return
	}
	defer func() { <-j.reads }()
	ctx, cancel := j.clock.WithTimeout(j.ctx, j.tuning.messageTimeout)
	defer cancel()
	j.read(ctx, key, run.production)
}

// read lists the run's jobs from GitHub and stores that listing as one made while the run ran
// (ListedWhileRunning), so it records no final-listing proof: a job event does not show the run
// ended, and GitHub creates a job's dependants a moment after that job ends, so a listing made in
// that gap shows every listed job finished while the run still has jobs to create. The run's
// end (Intake) and the reconcile read its final jobs. A job event names no attempt, so the listing
// is written as of the attempt the run's row names as it begins: a listing that lands after a
// write of another attempt stores nothing (UpsertRunJobs).
func (j *JobIntake) read(ctx context.Context, key runKey, production Production) {
	owner, repo, err := refs.SplitGitHubRepo(key.repo)
	if err != nil {
		j.tuning.log.Error("dispatch delivery: job run repository", "repo", key.repo, "error", err)
		return
	}
	attempt, err := StoredRunAttempt(ctx, j.pool, key.repo, key.runID)
	if err != nil {
		j.tuning.log.Error("dispatch delivery: read the attempt of a running deploy run", "repo", key.repo, "run_id", key.runID, "error", err)
		return
	}
	fetched, _, err := ListWorkflowRunJobs(ctx, j.clock, j.github, owner, repo, key.runID)
	if err != nil {
		j.tuning.log.Warn("dispatch delivery: read the jobs of a running deploy run; its end reads them again", "repo", key.repo, "run_id", key.runID, "error", err)
		return
	}
	jobs := RunJobs(key.repo, key.runID, fetched, production)
	if err := UpsertRunJobs(ctx, j.pool, key.repo, key.runID, attempt, jobs, ListedWhileRunning()); err != nil {
		j.tuning.log.Error("dispatch delivery: store the jobs of a running deploy run", "repo", key.repo, "run_id", key.runID, "error", err)
	}
}

func (j *JobIntake) stopPending() {
	j.mu.Lock()
	defer j.mu.Unlock()
	for key, run := range j.pending {
		run.timer.Stop()
		delete(j.pending, key)
	}
}
