//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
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
	pool     *store.Pool
	github   *githubapp.Client
	settings *SettingsCache
	heldDurable

	ctx context.Context

	reads chan struct{}

	mu      sync.Mutex
	pending map[runKey]*pendingRun
}

type runKey struct {
	repo  string
	runID int64
}

type pendingRun struct {
	first      time.Time
	production Production
	timer      clock.Timer
	// deliveries are the delivery ids of the job events this read serves: each claims its receipt
	// (effectJobEvent) once the read stored the run's jobs.
	deliveries []string
}

const (
	jobSubject       = "notifications.github.*.*.job.>"
	jobQuiet         = 2 * time.Second
	jobMaxWait       = 10 * time.Second
	jobMaxAckPending = 64
	jobAckWait       = 30 * time.Second
	jobCheckTimeout  = 10 * time.Second
)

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

func jobKey(*natsgo.Msg) (string, *contracts.Envelope, bool) { return "job", nil, true }

func (j *JobIntake) Run(ctx context.Context) {
	j.ctx = githubrate.WithCaller(ctx, IntakeCaller)
	defer j.stopPending()
	j.run(ctx)
}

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

func (j *JobIntake) deliver(d *intakeDelivery, message intakeMessage) {
	msg := message.msg
	if j.ctx.Err() != nil || d.stopping.Load() {
		d.tuning.log.Warn("dispatch delivery: the job intake stopped before this event was handled; handing it back", "subject", msg.Subject)
		d.giveBack(msg)
		return
	}
	callNATS(d.tuning, "acknowledge job message", func() (struct{}, error) { return struct{}{}, msg.Ack() }, "subject", msg.Subject)
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		d.tuning.log.Error("dispatch delivery: decode job envelope", "subject", msg.Subject, "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(j.ctx, jobCheckTimeout)
	defer cancel()
	j.receive(withDeliveryID(ctx, envelope.SourceEventID), envelope.Payload)
}

// receive schedules a read of the jobs of the run a job event names, once per event and only while
// a read can add something. A run Dispatch does not track costs no GitHub call, and neither does a
// job of a run whose stored jobs are final, unless the job started at or after the stored attempt
// completed, or its start is unknown (trackedRun.finalBefore). Neither case claims a receipt: each
// holds only while the store holds it, so a repeat of the event after its run became tracked, or
// after a later attempt or a change of the production job settings replaced the final jobs, reads
// the run's jobs. An event claims its receipt (effectJobEvent) once the read it scheduled stored
// the run's jobs (fire), so a repeat of it (a take-over's replay of the stream, or a redelivery)
// schedules nothing, whatever its run's state now. An event whose read never ran (its holder
// stopped first) or failed claims nothing, and its repeat reads the jobs. A receipt that cannot be
// read or written is logged, and the event is handled as new. An event with no delivery id claims
// nothing.
func (j *JobIntake) receive(ctx context.Context, payload string) {
	var job struct {
		Kind      string `json:"kind"`
		Repo      string `json:"repo"`
		RunID     string `json:"run_id"`
		StartedAt string `json:"started_at"`
	}
	if err := json.Unmarshal([]byte(payload), &job); err != nil || job.Kind != "job" {
		return
	}
	settings := j.settings.Load()
	if settings == nil || !strings.EqualFold(job.Repo, settings.DeployRepo) {
		return
	}
	runID, err := strconv.ParseInt(job.RunID, 10, 64)
	if err != nil {
		j.tuning.log.Warn("dispatch delivery: job event with a malformed run_id", "run_id", job.RunID)
		return
	}
	repo := settings.DeployRepo
	if done, err := effectClaimed(ctx, j.pool, effectJobEvent); err != nil {
		j.tuning.log.Warn("dispatch delivery: could not read whether a job event was handled before; it is handled as new",
			"delivery_guid", deliveryIDOf(ctx), "repo", repo, "run_id", runID, "error", err)
	} else if done {
		j.tuning.log.Debug("dispatch delivery: a job event was handled before; it schedules no read of its run's jobs",
			"delivery_guid", deliveryIDOf(ctx), "repo", repo, "run_id", runID)
		return
	}
	run, err := storedRunJobs(ctx, j.pool, repo, runID)
	if err != nil {
		j.tuning.log.Error("dispatch delivery: read whether a job's run is tracked", "repo", repo, "run_id", runID, "error", err)
		return
	}
	var started *time.Time
	if at, err := time.Parse(time.RFC3339, job.StartedAt); err == nil {
		started = &at
	}
	if !run.tracked || run.finalBefore(started) {
		return
	}
	j.schedule(runKey{repo: repo, runID: runID}, settings.Production(), deliveryIDOf(ctx))
}

// claimReceipts claims the receipt (effectJobEvent) of each job event in deliveries, those with no
// delivery id left out. A write that fails is logged: a repeat of those events reads the run's
// jobs again.
func (j *JobIntake) claimReceipts(ctx context.Context, repo string, runID int64, deliveries ...string) {
	deliveries = slices.DeleteFunc(deliveries, func(delivery string) bool { return delivery == "" })
	if len(deliveries) == 0 {
		return
	}
	if _, err := j.pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect)
		select d.id, $2::text from unnest($1::text[]) as d(id) on conflict (delivery_id, effect) do nothing`,
		deliveries, effectJobEvent); err != nil {
		j.tuning.log.Warn("dispatch delivery: the receipts of job events were not written; a repeat of them reads the run's jobs again",
			"repo", repo, "run_id", runID, "deliveries", len(deliveries), "error", err)
	}
}

func (j *JobIntake) schedule(key runKey, production Production, delivery string) {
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
	if delivery != "" {
		run.deliveries = append(run.deliveries, delivery)
	}
	due := now.Add(jobQuiet)
	if limit := run.first.Add(jobMaxWait); limit.Before(due) {
		due = limit
	}
	run.timer = j.clock.AfterFunc(due.Sub(j.clock.Now()), func() { j.fire(key, run) })
}

func (j *JobIntake) fire(key runKey, run *pendingRun) {
	j.mu.Lock()
	if j.pending[key] != run {
		j.mu.Unlock()
		return
	}
	delete(j.pending, key)
	deliveries := slices.Clone(run.deliveries)
	j.mu.Unlock()
	select {
	case j.reads <- struct{}{}:
	case <-j.ctx.Done():
		return
	}
	defer func() { <-j.reads }()
	ctx, cancel := j.clock.WithTimeout(j.ctx, j.tuning.messageTimeout)
	defer cancel()
	if j.read(ctx, key, run.production) {
		j.claimReceipts(ctx, key.repo, key.runID, deliveries...)
	}
}

// read lists the run's jobs from GitHub and stores them, and answers whether it did both with a
// whole listing (ListWorkflowRunJobs). A listing that is not whole is stored as it stands, and
// answers false, so its events claim no receipt and a repeat of them reads the jobs again.
func (j *JobIntake) read(ctx context.Context, key runKey, production Production) bool {
	owner, repo, err := refs.SplitGitHubRepo(key.repo)
	if err != nil {
		j.tuning.log.Error("dispatch delivery: job run repository", "repo", key.repo, "error", err)
		return false
	}
	attempt, err := StoredRunAttempt(ctx, j.pool, key.repo, key.runID)
	if err != nil {
		j.tuning.log.Error("dispatch delivery: read the attempt of a running deploy run", "repo", key.repo, "run_id", key.runID, "error", err)
		return false
	}
	fetched, whole, err := ListWorkflowRunJobs(ctx, j.clock, j.github, owner, repo, key.runID)
	if err != nil {
		j.tuning.log.Warn("dispatch delivery: read the jobs of a running deploy run; its end reads them again", "repo", key.repo, "run_id", key.runID, "error", err)
		return false
	}
	jobs := RunJobs(key.repo, key.runID, fetched, production)
	if err := UpsertRunJobs(ctx, j.pool, key.repo, key.runID, attempt, jobs, ListedWhileRunning()); err != nil {
		j.tuning.log.Error("dispatch delivery: store the jobs of a running deploy run", "repo", key.repo, "run_id", key.runID, "error", err)
		return false
	}
	if !whole {
		j.tuning.log.Info("dispatch delivery: the jobs listing of a running deploy run was not whole; its events claim no receipt",
			"repo", key.repo, "run_id", key.runID, "jobs", len(fetched))
		return false
	}
	return true
}

func (j *JobIntake) stopPending() {
	j.mu.Lock()
	defer j.mu.Unlock()
	for key, run := range j.pending {
		run.timer.Stop()
		delete(j.pending, key)
	}
}
