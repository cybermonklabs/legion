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
	clock  jobClock
	// settings is the delivery settings a job event is checked against, shared with the intake
	// (StartIntakes): a message reads them from memory, not from delivery_settings.
	settings *SettingsCache
	// attributor holds the rename pairs the boot read, which a job event's repository is
	// canonicalised by (receive), as Intake's handlers canonicalise theirs.
	attributor *Attributor
	// heldDurable is this intake's delivery from bus.DispatchJobDurable under the durable's own
	// hold and consumer lease, one name each per durable, so that a take-over stuck on the other
	// intake's durable does not keep this one from delivering.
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

// runKey names one run of one repository.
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
	timer      jobTimer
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

// jobClock is the time JobIntake schedules by; a test hands it a clock it moves itself. Its timer
// calls f once the clock reaches at, at once when it already has, so a clock that moves between the
// read and the arm fires the timer all the same (api's hubClock has the same shape).
type jobClock interface {
	Now() time.Time
	At(at time.Time, f func()) jobTimer
}

type jobTimer interface{ Stop() bool }

type realJobClock struct{}

func (realJobClock) Now() time.Time { return time.Now() }

func (realJobClock) At(at time.Time, f func()) jobTimer { return time.AfterFunc(time.Until(at), f) }

// newJobIntake builds a JobIntake on natsClient, a connected client StartIntakes opens for it alone,
// scheduling its reads by clock, checking each job event against settings under the rename pairs
// attributor holds, and holding its durable and taking it over under a hold and a lease it takes
// on leases, timed by tuning.
func newJobIntake(tuning *intakeTuning, natsClient *bus.Client, pool *store.Pool, leases DurableLeases, github *githubapp.Client, clock jobClock, settings *SettingsCache, attributor *Attributor) *JobIntake {
	j := &JobIntake{
		pool: pool, github: github, clock: clock, settings: settings, attributor: attributor,
		ctx: context.Background(), pending: map[runKey]*pendingRun{},
		reads: make(chan struct{}, reconcilePartialConcurrency),
	}
	j.heldDurable = newHeldDurable(tuning, natsClient, leases, jobConsumerConfig, jobKey, j.deliver)
	return j
}

// jobKey keys every message of the job durable alike, and wants every one of them: the job intake
// handles them one at a time, in the order the durable delivers them, as it did on the
// subscription's own delivery goroutine before the keyed runner (deliver acks on receipt and
// holds no GitHub call).
func jobKey(*natsgo.Msg) (string, *contracts.Envelope, bool) { return "job", nil, true }

// Run delivers job events from the durable job consumer while this process holds the durable's
// hold, and stands by for the hold while another process holds it, until ctx is cancelled
// (heldDurable). A standby tries every durableBindInterval for the life of the process, so one
// that outlives the holder takes the durable over seconds after the holder releases its hold or
// its hold lapses. When ctx ends it stops delivering, under the stop deadline armed then
// (stopContext), and releases the hold, then stops every burst's timer. Every read it makes of
// GitHub is the intake's (intakeCaller).
func (j *JobIntake) Run(ctx context.Context) {
	j.ctx = githubrate.WithCaller(ctx, intakeCaller)
	defer j.stopPending()
	j.run(ctx)
}

// jobConsumerConfig is the durable's policy: deliveryConsumerConfig's shape with this consumer's
// name and filter, starting at new messages, since a job event older than the process says nothing
// the run's end event and the reconcile do not. A take-over creates it at the stream's next
// sequence when it does not exist, and otherwise right after its ack floor (takeOver,
// takeOverStart). Its FilterSubject, AckWait and MaxAckPending keep their values for the reason
// deliveryConsumerConfig gives, so it takes none of the intake's tuning.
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
	// The acknowledgement waits for NATS at most bus.ConnLockWait (callNATS): a stop waits for this
	// handler. One NATS has not taken by then goes on without it, and a failure is logged, as
	// before: the event's read below does not depend on it.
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
//
// The event's repository is compared, read and keyed under its canonical name
// (refs.Renames.Canonical), as Intake's routeWorkflowEnvelope keys a run: a job GitHub sent under a
// name the repository was renamed away from would otherwise be dropped here, since the boot's
// rename pass moved the settings' deploy repository and every stored run to the new name.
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
	if settings == nil {
		return
	}
	repoFull := j.attributor.canonical(job.Repo)
	if repoFull != settings.DeployRepo {
		return
	}
	runID, err := strconv.ParseInt(job.RunID, 10, 64)
	if err != nil {
		j.tuning.log.Warn("dispatch delivery: job event with a malformed run_id", "run_id", job.RunID)
		return
	}
	tracked, err := RunTracked(ctx, j.pool, repoFull, runID)
	if err != nil {
		j.tuning.log.Error("dispatch delivery: read whether a job's run is tracked", "repo", repoFull, "run_id", runID, "error", err)
		return
	}
	if !tracked {
		return
	}
	j.schedule(runKey{repo: repoFull, runID: runID}, settings.Production())
}

// schedule starts a run's burst or moves its read to jobQuiet after this event, but never past
// jobMaxWait after the burst's first event. A later event replaces production so a settings update
// observed before that event governs the deferred read.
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
	run.timer = j.clock.At(due, func() { j.fire(key, run) })
}

// fire ends a run's burst and reads its jobs once a read slot is free (reads). An event that
// arrives during the read starts the next burst; two reads of one run that overlap are safe, since
// a read never undoes a later one (UpsertRunJobs). The read's deadline starts once it has its slot.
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
	ctx, cancel := context.WithTimeout(j.ctx, j.tuning.messageTimeout)
	defer cancel()
	j.read(ctx, key, run.production)
}

// read lists the run's jobs from GitHub and stores that listing. It marks the run's jobs complete
// only when the same listing shows every job finished, so a listing taken before the run ended
// never marks the run complete because another consumer recorded its end meanwhile.
func (j *JobIntake) read(ctx context.Context, key runKey, production Production) {
	owner, repo, err := refs.SplitGitHubRepo(key.repo)
	if err != nil {
		j.tuning.log.Error("dispatch delivery: job run repository", "repo", key.repo, "error", err)
		return
	}
	fetched, err := ListWorkflowRunJobs(ctx, j.github, owner, repo, key.runID)
	if err != nil {
		j.tuning.log.Warn("dispatch delivery: read the jobs of a running deploy run; its end reads them again", "repo", key.repo, "run_id", key.runID, "error", err)
		return
	}
	jobs := RunJobs(key.repo, key.runID, fetched, production)
	if err := UpsertRunJobs(ctx, j.pool, key.repo, key.runID, jobs, JobsComplete(jobs)); err != nil {
		j.tuning.log.Error("dispatch delivery: store the jobs of a running deploy run", "repo", key.repo, "run_id", key.runID, "error", err)
	}
}

// stopPending stops every burst's timer once Run ends.
func (j *JobIntake) stopPending() {
	j.mu.Lock()
	defer j.mu.Unlock()
	for key, run := range j.pending {
		run.timer.Stop()
		delete(j.pending, key)
	}
}
