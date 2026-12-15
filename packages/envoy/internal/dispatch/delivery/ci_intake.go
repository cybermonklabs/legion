package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The CI lane: the hub's stream of the GitHub deliveries that report CI, and the durable the CI
// intake reads it through. The hub's provisioning makes both. Dispatch creates, changes and deletes
// neither, and binds the durable by name with no read of its configuration, so its NATS user needs
// the durable's pull and its acknowledgements alone.
const (
	// ciEventsStream holds, as GitHub sent it, each workflow_job delivery the webhook listener
	// verified, and each workflow_run and check_run delivery where the listener keeps those too, on
	// ciSubjectPrefix<owner>.<repo>.<event>, under the message id github.<delivery GUID>.
	ciEventsStream = "ENVOY_CI_EVENTS"
	// ciEventsDurable is the pull durable of ciEventsStream the CI intake reads: Dispatch's own, apart
	// from every other reader of the stream.
	ciEventsDurable = "dispatch-ci-delivery"
	ciSubjectPrefix = "notifications.ci."
	ciWorkflowRun   = "workflow_run"
	ciWorkflowJob   = "workflow_job"
)

// ciLaneReadGrace is how long the read the GitHub intake owes for each envelope of a deploy or
// PR-checks run of the deploy repository waits (Intake.oweLaneRun), so that the repair finds stored
// what the CI lane brought of the same delivery and settles the owe with no read
// (storedRunMeets). The CI intake answers a delivery it pulled within its one-minute bound on a
// message's handling (intakeMessageTimeout), and the durable hands one it does not answer out
// again at its two-minute ack wait, so a working lane has applied the delivery by then.
const ciLaneReadGrace = 2 * time.Minute

// ciIntake applies the CI lane's workflow_run and workflow_job deliveries to the delivery
// timeline, through the writes the GitHub intake and the reconcile make, for the deploy
// repository's deploy and PR-checks workflows alone, whatever pull requests a run names. A body on
// the lane is GitHub's own, which the webhook listener verified and stored whole, so the intake
// reads a run's and a job's facts from it and asks GitHub for nothing while a run runs:
//
//   - A run's delivery writes the run as it reports it, but never over a stored row of another
//     commit, of a later attempt, or of the same attempt completed (upsertRun's reported write), so
//     a late or repeated delivery moves nothing back.
//   - A started or finished job of a run the timeline stores writes that job: its times, its
//     conclusion and the configured apply step's conclusion from its own steps (RunJobs), and only
//     while the run's row holds the job's attempt and commit (upsertRunJobs' held write). A job of an
//     earlier attempt writes nothing; one of a later attempt has the run read from GitHub first
//     (readDeliveryRun), owed to the repair where that read does not finish. No job's delivery says
//     that the run's jobs are all there, so it writes no completion and no final listing.
//   - A completed run's delivery makes the one final read of its jobs (readEndedRunJobs), unless a
//     final listing of that attempt under the same rule still stands (runJobsProved); a
//     read that does not finish is owed to the reconcile's repair (readOwing).
//
// A message is acknowledged once what it asks for is stored, so each result stands after a restart,
// and a message delivered again writes what it wrote before. One whose write the database did not
// take is handed back, later at each delivery (owedWriteRedeliverAfter), for as many deliveries as
// the cap allows (headWriteMaxDeliveries); at the last, the read of its run is owed to the repair
// and it is acknowledged (oweSpent), so one message the database never takes does not hold the
// durable's one outstanding message for ever. One that is not GitHub's delivery as the listener
// stores it, or whose write Postgres refused for what it holds, is terminated. It takes no hold:
// every process may pull from the durable at once, since each write holds the run's row to what its
// delivery reported.
type ciIntake struct {
	pool     *store.Pool
	github   *githubapp.Client
	events   *events.Broker
	settings *SettingsCache
	nats     *bus.Client
	tuning   *intakeTuning
	clock    intakeClock
	// failed is the last failure to pull from the durable that was logged, and failedAt when, so a
	// durable out of reach is named once each standbyLogEvery rather than at every try.
	failed   string
	failedAt time.Time
}

// newCIIntake builds a ciIntake on natsClient, a connected client StartIntakes opens for it alone,
// routing by settings, timed by tuning and on its clock.
func newCIIntake(tuning *intakeTuning, natsClient *bus.Client, pool *store.Pool, github *githubapp.Client, broker *events.Broker, settings *SettingsCache) *ciIntake {
	return &ciIntake{pool: pool, github: github, events: broker, settings: settings, nats: natsClient, tuning: tuning, clock: tuning.clock}
}

// Run pulls one message at a time from the durable and handles it, until ctx ends, once the
// settings cache's first read has answered (SettingsCache.Read), as Intake.Run waits for it. The
// message in hand when ctx ends gets until the intake's stopBudget to finish (stopContext); one it
// does not finish is handed back at once. A bind or a pull that fails is logged and tried again
// after durableBindInterval, the interval a standby intake tries for its durable.
func (c *ciIntake) Run(ctx context.Context) {
	select {
	case <-c.settings.Read():
	case <-ctx.Done():
		return
	}
	handling, _, release := stopContext(ctx, c.clock, c.tuning.stopBudget)
	defer release()
	var sub *natsgo.Subscription
	defer func() {
		if sub != nil {
			_ = sub.Unsubscribe()
		}
	}()
	for ctx.Err() == nil {
		// A subscription is no longer valid once the bus client has replaced the connection it was
		// made on, so it is made again on the client's present one.
		if sub == nil || !sub.IsValid() {
			bound, err := c.nats.JS().PullSubscribe("", ciEventsDurable, natsgo.Bind(ciEventsStream, ciEventsDurable), natsgo.SkipConsumerLookup())
			if err != nil {
				c.pullFailed(ctx, "bind", err)
				continue
			}
			sub = bound
		}
		// The pull asks for one message and waits for it the client's JetStream wait at most; one
		// that ends with none is the quiet stream's answer.
		msgs, err := sub.Fetch(1, natsgo.Context(ctx))
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, natsgo.ErrTimeout) {
				c.pullFailed(ctx, "pull from", err)
			}
			continue
		}
		for _, msg := range msgs {
			c.handle(handling, msg)
		}
	}
}

// pullFailed logs at WARN that step of the durable failed with err, unless the same failure was
// logged within standbyLogEvery, and waits durableBindInterval on the intake's clock.
func (c *ciIntake) pullFailed(ctx context.Context, step string, err error) {
	if failed := step + ": " + err.Error(); failed != c.failed || time.Since(c.failedAt) >= standbyLogEvery {
		c.failed, c.failedAt = failed, time.Now()
		c.tuning.log.Warn("dispatch delivery: the CI intake could not "+step+" its durable; it tries again",
			"stream", ciEventsStream, "durable", ciEventsDurable, "error", err)
	}
	_ = c.clock.Sleep(ctx, durableBindInterval)
}

// ciAnswer is the CI intake's answer to the durable for one message it handled.
type ciAnswer int

const (
	// ciDone acknowledges the message: what it asks for is stored, or it asks for nothing.
	ciDone ciAnswer = iota
	// ciRefused terminates it: no delivery of it can ever be stored.
	ciRefused
	// ciAgain hands it back to be delivered again: a write it asks for was not stored.
	ciAgain
)

// handle applies msg under the intake's messageTimeout on its clock, its GitHub calls counted as
// the intakes' (intakeCaller), and answers the durable: an acknowledgement, a termination, or a
// hand-back, at once where the stop gave the handling up and otherwise after
// owedWriteRedeliverAfter for the delivery the server counts. At the last delivery the cap allows
// (headWriteDeliveriesSpent), a message whose writes were not stored is acknowledged once the read
// of its run is owed (oweSpent), and terminated where Postgres refused that owe for what it holds;
// one whose owe the database did not take either is handed back still, since nothing else would
// bring its fact. Each answer waits for NATS at most the intake's callWait (callNATS).
func (c *ciIntake) handle(handling context.Context, msg *natsgo.Msg) {
	ctx, cancel := c.clock.WithTimeout(githubrate.WithCaller(handling, intakeCaller), c.tuning.messageTimeout)
	defer cancel()
	answer := c.apply(ctx, msg)
	attrs := []any{"subject", msg.Subject}
	var delivered uint64
	if answer == ciAgain && handling.Err() == nil {
		var spent bool
		if delivered, spent = headWriteDeliveriesSpent(c.tuning.log, msg, c.tuning.headWriteMaxDeliveries); spent {
			err := c.oweSpent(ctx, msg)
			switch {
			case err == nil:
				answer = ciDone
				c.tuning.log.Error("dispatch delivery: a CI event's writes were not stored in the deliveries allowed; acknowledging it, and the delivery timeline's repair reads its run",
					append(attrs, "deliveries", delivered)...)
			case owedWriteRefused(err):
				answer = ciRefused
				c.tuning.log.Error("dispatch delivery: a CI event's writes were not stored in the deliveries allowed, and Postgres refused the owe of its run; terminating it",
					append(attrs, "deliveries", delivered, "error", err)...)
			default:
				c.tuning.log.Warn("dispatch delivery: a CI event's writes were not stored in the deliveries allowed, nor the owe of its run; handing it back",
					append(attrs, "deliveries", delivered, "error", err)...)
			}
		}
	}
	switch {
	case answer == ciDone:
		callNATS(c.tuning, "acknowledge CI event", func() (struct{}, error) { return struct{}{}, msg.Ack() }, attrs...)
	case answer == ciRefused:
		callNATS(c.tuning, "terminate CI event", func() (struct{}, error) { return struct{}{}, msg.Term() }, attrs...)
	case handling.Err() != nil:
		c.tuning.log.Warn("dispatch delivery: the CI intake stopped before an event's writes were stored; handing it back", attrs...)
		callNATS(c.tuning, "hand back CI event", func() (struct{}, error) { return struct{}{}, msg.Nak() }, attrs...)
	default:
		after := owedWriteRedeliverAfter(c.tuning.headWriteRedeliverAfter, delivered)
		callNATS(c.tuning, "hand back CI event", func() (struct{}, error) { return struct{}{}, msg.NakWithDelay(after) },
			append(attrs, "redeliver_after", after)...)
	}
}

// oweSpent owes the repair the read of the run of msg, a delivery whose writes were not stored at
// any delivery the cap allows, at the intake's present, for the delivery's key, under
// OwedReadFailure: a run's delivery owes the attempt and the completion it reported, and a job's
// the end of its attempt, whose final listing holds the job (readDeliveryRun), as a run of the kind
// the run's row holds. A delivery that asks for nothing any more owes nothing: settings that no
// longer route it, or a job of a run no longer stored. It answers the error of a read or a write
// the database did not take, on a context of its own, as readOwing writes an owe.
func (c *ciIntake) oweSpent(ctx context.Context, msg *natsgo.Msg) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), owedReadWriteTimeout)
	defer cancel()
	event, _ := ciEventName(msg.Subject)
	envelope, err := ciEnvelope(msg)
	if err != nil {
		return err
	}
	reported, err := decodeCIEvent(msg.Subject, event, envelope.Payload)
	if err != nil {
		return err
	}
	settings := c.settings.Load()
	if settings == nil || reported.repo != settings.DeployRepo {
		return nil
	}
	owe := owedRead{
		owedReadKey: owedReadKey{repo: reported.repo, subject: OwedReadRun, number: reported.runID},
		reason:      OwedReadFailure,
		deliveryID:  envelope.DedupeKey,
	}
	if event == ciWorkflowRun {
		kind, named := settings.runKind(reported.run.Path)
		if !named {
			return nil
		}
		attempt := int64(*reported.run.RunAttempt)
		owe.runKind, owe.need = kind, runObligation{attempt: &attempt, completed: reported.run.CompletedAt != nil}
	} else {
		stored, found, err := storedRun(ctx, c.pool, reported.repo, reported.runID)
		if err != nil || !found {
			return err
		}
		attempt := int64(*reported.job.RunAttempt)
		owe.runKind, owe.need = stored.Kind, runObligation{attempt: &attempt, completed: true}
	}
	now := c.clock.Now()
	return writeOwedRead(ctx, c.pool, owe, now, now)
}

// apply handles one message of the durable. A subject of no workflow_run or workflow_job, a
// check_run's among them, is answered done with no decode. A message that is not the listener's
// stored delivery (ciEnvelope), or whose body is not one GitHub sends (decodeCIEvent), is refused.
// A delivery of any repository but the deploy repository, or one that arrives while no settings
// are saved, asks for nothing. Each write is made for the delivery's key, github.<delivery GUID>
// (withDeliveryID), apart from the GUID alone that the GitHub intake writes a run's summary for.
func (c *ciIntake) apply(ctx context.Context, msg *natsgo.Msg) ciAnswer {
	event, ok := ciEventName(msg.Subject)
	if !ok {
		return ciDone
	}
	envelope, err := ciEnvelope(msg)
	if err != nil {
		c.tuning.log.Error("dispatch delivery: the CI intake refused a message that is not a delivery the webhook listener stored",
			"subject", msg.Subject, "error", err)
		return ciRefused
	}
	reported, err := decodeCIEvent(msg.Subject, event, envelope.Payload)
	if err != nil {
		c.tuning.log.Error("dispatch delivery: the CI intake refused a delivery whose body GitHub does not send",
			"subject", msg.Subject, "delivery_key", envelope.DedupeKey, "error", err)
		return ciRefused
	}
	settings := c.settings.Load()
	if settings == nil || reported.repo != settings.DeployRepo {
		return ciDone
	}
	ctx = withDeliveryID(ctx, envelope.DedupeKey)
	if event == ciWorkflowRun {
		return c.applyRun(ctx, *settings, reported)
	}
	return c.applyJob(ctx, *settings, reported)
}

// applyRun writes a run of the deploy workflow or the PR-checks workflow as its delivery reports
// it (upsertRun, reported), and, for a completed attempt, makes its final read of the jobs
// (readEndedRun). A deploy run's write may ship pull requests, so it ends with recordDeployed, and
// a run of either workflow moves the Delivery page's event freshness (RecordEventAt), as the GitHub
// intake's run does. A run of any other workflow asks for nothing.
func (c *ciIntake) applyRun(ctx context.Context, settings DeliverySettings, reported ciEvent) ciAnswer {
	kind, named := settings.runKind(reported.run.Path)
	if !named {
		return ciDone
	}
	if err := upsertRun(ctx, c.pool, StoredRun(reported.repo, kind, reported.run), true); err != nil {
		return c.notStored("store the run a CI event reported", err, reported)
	}
	answer := ciDone
	if reported.run.CompletedAt != nil {
		answer = c.readEndedRun(ctx, settings, kind, reported)
	}
	if kind == DeliveryRunKindDeploy {
		recordDeployed(ctx, c.pool, c.events, c.tuning.log, settings)
	}
	if err := RecordEventAt(ctx, c.pool); err != nil {
		c.tuning.log.Error("dispatch delivery: record event freshness", "error", err)
	}
	return answer
}

// readEndedRun makes the final read of the jobs of the completed attempt a run's delivery
// reported, while the run's row holds that attempt completed at that commit: a row moved on to a
// later attempt is no longer that attempt's, and its own completion reads its jobs. A final listing
// of the attempt that still stands, under the settings' production rule (runJobsProved),
// proves the jobs read already, so a repeated delivery reads nothing. The read lists the jobs once
// (readEndedRunJobs) for the run the delivery reported, asking GitHub nothing of the run itself, and
// runs under readOwing: a read owed for a later attempt is not met by this one and stays owed, and
// a read that does not finish is owed to the repair.
func (c *ciIntake) readEndedRun(ctx context.Context, settings DeliverySettings, kind DeliveryRunKind, reported ciEvent) ciAnswer {
	run := reported.run
	stored, found, err := storedRun(ctx, c.pool, reported.repo, run.RunID)
	if err != nil {
		return c.notStored("read the run a CI event reported", err, reported)
	}
	if !found || stored.HeadSHA != run.HeadSHA || stored.CompletedAt == nil || stored.RunAttempt == nil || *stored.RunAttempt != *run.RunAttempt {
		return ciDone
	}
	production := settings.Production()
	proved, err := runJobsProved(ctx, c.pool, reported.repo, run, production)
	if err != nil {
		return c.notStored("read whether a final listing of the run's jobs stands", err, reported)
	}
	if proved {
		return ciDone
	}
	attempt := int64(*run.RunAttempt)
	owe := owedRead{
		owedReadKey: owedReadKey{repo: reported.repo, subject: OwedReadRun, number: run.RunID},
		runKind:     kind,
		need:        runObligation{attempt: &attempt, completed: true},
		deliveryID:  deliveryIDOf(ctx),
	}
	_, err = readOwing(ctx, c.pool, c.tuning.log, c.clock, owe, false, func(need runObligation) (bool, OwedReadReason, error) {
		if !need.metBy(run.RunAttempt, true) {
			return false, OwedReadBehind, fmt.Errorf("run %d of %s: its delivery reports attempt %d completed, behind the owed attempt %s",
				run.RunID, reported.repo, *run.RunAttempt, attemptText(need.attempt))
		}
		reason, err := readEndedRunJobs(ctx, c.clock, c.pool, c.github, reported.owner, reported.name, reported.repo, production, run)
		return true, reason, err
	})
	return c.owed(err, reported)
}

// applyJob writes a started or finished job of a run the timeline stores, as its delivery reports
// it, under the settings' production rule (RunJobs), while the run's row holds the job's attempt
// and commit (upsertRunJobs, held). A queued or waiting job, and a job of a run the timeline does
// not store, ask for nothing: the run's own deliveries or the reconcile store the run, and its final
// read lists the job. A job of an earlier attempt than the row's asks for nothing either. A job of
// a later one has the run read from GitHub first (readRunBehind), and is written once the row holds
// its attempt. A finished production job of a deploy run may ship pull requests, so its write ends
// with recordDeployed. A job whose commit is not its run's is refused.
func (c *ciIntake) applyJob(ctx context.Context, settings DeliverySettings, reported ciEvent) ciAnswer {
	if reported.action != "in_progress" && reported.action != "completed" {
		return ciDone
	}
	stored, found, err := storedRun(ctx, c.pool, reported.repo, reported.runID)
	if err != nil {
		return c.notStored("read the run of the job a CI event reported", err, reported)
	}
	if !found {
		return ciDone
	}
	if stored.HeadSHA != reported.job.HeadSHA {
		c.tuning.log.Error("dispatch delivery: the CI intake refused a job whose commit is not its run's",
			"repo", reported.repo, "run_id", reported.runID, "job", reported.job.Name, "job_head_sha", reported.job.HeadSHA, "run_head_sha", stored.HeadSHA)
		return ciRefused
	}
	attempt := *reported.job.RunAttempt
	if stored.RunAttempt == nil || *stored.RunAttempt < attempt {
		if answer := c.readRunBehind(ctx, settings, stored.Kind, reported); answer != ciDone {
			return answer
		}
		if stored, found, err = storedRun(ctx, c.pool, reported.repo, reported.runID); err != nil {
			return c.notStored("read the run of the job a CI event reported", err, reported)
		}
	}
	if !found || stored.RunAttempt == nil || *stored.RunAttempt != attempt {
		return ciDone
	}
	jobs := RunJobs(reported.repo, reported.runID, []FetchedJob{reported.job}, settings.Production())
	err = upsertRunJobs(ctx, c.pool, reported.repo, reported.runID, jobs, false, nil, "", &runHead{attempt: attempt, sha: reported.job.HeadSHA})
	switch {
	case errors.Is(err, ErrRunGone):
		return ciDone
	case err != nil:
		return c.notStored("store the job a CI event reported", err, reported)
	}
	if stored.Kind == DeliveryRunKindDeploy && reported.job.CompletedAt != nil && slices.Contains(settings.ProductionJobNames, reported.job.Name) {
		recordDeployed(ctx, c.pool, c.events, c.tuning.log, settings)
	}
	return ciDone
}

// readRunBehind reads from GitHub the run of a job whose attempt is later than the one its row
// holds, as a run of kind (readDeliveryRun), under readOwing: the run's delivery of that attempt
// is late or lost, and a read that does not finish is owed to the repair.
func (c *ciIntake) readRunBehind(ctx context.Context, settings DeliverySettings, kind DeliveryRunKind, reported ciEvent) ciAnswer {
	attempt := int64(*reported.job.RunAttempt)
	owe := owedRead{
		owedReadKey: owedReadKey{repo: reported.repo, subject: OwedReadRun, number: reported.runID},
		runKind:     kind,
		need:        runObligation{attempt: &attempt},
		deliveryID:  deliveryIDOf(ctx),
	}
	_, err := readOwing(ctx, c.pool, c.tuning.log, c.clock, owe, false, func(need runObligation) (bool, OwedReadReason, error) {
		return readDeliveryRun(ctx, c.clock, c.pool, c.github, reported.owner, reported.name, reported.repo, kind, settings.Production(), reported.runID, need)
	})
	return c.owed(err, reported)
}

// owed answers a delivery whose read ran under readOwing and ended with err: done where the read
// finished, and where it did not and is owed to the repair, which it logs at WARN; refused where
// Postgres refused the owe's row for what it holds; and handed back where the database did not
// take the owe.
func (c *ciIntake) owed(err error, reported ciEvent) ciAnswer {
	attrs := []any{"repo", reported.repo, "run_id", reported.runID, "error", err}
	switch {
	case err == nil:
		return ciDone
	case errors.Is(err, errOwedReadRefused):
		c.tuning.log.Error("dispatch delivery: Postgres refused the owe of a read a CI event asked for; terminating the event", attrs...)
		return ciRefused
	case errors.Is(err, errDeliveryReadNotOwed):
		c.tuning.log.Warn("dispatch delivery: a read a CI event asked for was neither finished nor owed; handing the event back", attrs...)
		return ciAgain
	default:
		c.tuning.log.Warn("dispatch delivery: a read a CI event asked for did not finish; the delivery timeline's repair makes it", attrs...)
		return ciDone
	}
}

// notStored answers a delivery whose write, what, failed with err: refused where Postgres refused
// what the write holds (owedWriteRefused), which no later delivery writes either, and handed back
// otherwise.
func (c *ciIntake) notStored(what string, err error, reported ciEvent) ciAnswer {
	attrs := []any{"repo", reported.repo, "run_id", reported.runID, "error", err}
	if owedWriteRefused(err) {
		c.tuning.log.Error("dispatch delivery: Postgres refused what a CI event holds; terminating the event", append([]any{"write", what}, attrs...)...)
		return ciRefused
	}
	c.tuning.log.Warn("dispatch delivery: a write a CI event asked for was not stored; handing the event back", append([]any{"write", what}, attrs...)...)
	return ciAgain
}

// ciEventName is the event subject names, a subject of the CI lane, where it is workflow_run or
// workflow_job.
func ciEventName(subject string) (string, bool) {
	rest, ok := strings.CutPrefix(subject, ciSubjectPrefix)
	if !ok {
		return "", false
	}
	tokens := strings.Split(rest, ".")
	if len(tokens) != 3 || (tokens[2] != ciWorkflowRun && tokens[2] != ciWorkflowJob) {
		return "", false
	}
	return tokens[2], true
}

// ciEnvelope is msg's envelope where msg is a delivery as the webhook listener stores it on the CI
// lane: an envelope of source github on msg's own subject, keyed github.<its delivery GUID>, stored
// under that key as its message id, and holding the body. A message the stream holds by a republish
// from another stream carries that stream's name, appended after the message's own headers
// (nats.go's JSStream header), and the listener's publish carries none, so a message that carries
// the header at all, whatever value an earlier one of its name holds, is refused.
func ciEnvelope(msg *natsgo.Msg) (contracts.Envelope, error) {
	if streams, republished := msg.Header[natsgo.JSStream]; republished {
		return contracts.Envelope{}, fmt.Errorf("it was republished from stream %q", streams)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		return contracts.Envelope{}, fmt.Errorf("decode its envelope: %w", err)
	}
	switch {
	case envelope.Source != "github":
		return contracts.Envelope{}, fmt.Errorf("its source is %q, not github", envelope.Source)
	case envelope.Topic != msg.Subject:
		return contracts.Envelope{}, fmt.Errorf("its envelope names the topic %q", envelope.Topic)
	case envelope.SourceEventID == "" || envelope.DedupeKey != "github."+envelope.SourceEventID:
		return contracts.Envelope{}, fmt.Errorf("its dedupe key %q is not github.<its delivery GUID %q>", envelope.DedupeKey, envelope.SourceEventID)
	case msg.Header.Get(natsgo.MsgIdHdr) != envelope.DedupeKey:
		return contracts.Envelope{}, fmt.Errorf("it is stored under the message id %q, not its dedupe key", msg.Header.Get(natsgo.MsgIdHdr))
	case envelope.Payload == "":
		return contracts.Envelope{}, errors.New("it carries no body")
	}
	return envelope, nil
}

// ciEvent is one workflow_run or workflow_job delivery as the CI intake applies it: the body's
// action, the repository it names (owner/name, and its two parts), and its run's id, with the run a
// workflow_run reports or the job a workflow_job reports.
type ciEvent struct {
	action      string
	repo        string
	owner, name string
	runID       int64
	run         FetchedRun
	job         FetchedJob
}

// ciBody is what the CI intake reads of a delivery's body: a workflow_run's run has the shape of a
// run of GitHub's runs API (workflowRunItem), and a workflow_job's job the shape of a job of its
// jobs listing (jobItem), with the job's own id and its run's.
type ciBody struct {
	Action      string           `json:"action"`
	Repository  *repositoryItem  `json:"repository"`
	WorkflowRun *workflowRunItem `json:"workflow_run"`
	WorkflowJob *ciJobItem       `json:"workflow_job"`
}

type ciJobItem struct {
	jobItem
	ID    int64 `json:"id"`
	RunID int64 `json:"run_id"`
}

// decodeCIEvent reads payload, the body of a delivery of event on subject. It refuses a body that
// does not decode as GitHub's JSON of that event, whose repository is no owner/name or is not the
// one subject names as the listener builds it, or whose run or job lacks what every delivery of it
// carries: an id, an attempt, a commit, a workflow file and a creation time for a run, a name for a
// job, and a completion with a conclusion exactly where the action is completed.
func decodeCIEvent(subject, event, payload string) (ciEvent, error) {
	var body ciBody
	if err := json.Unmarshal([]byte(payload), &body); err != nil {
		return ciEvent{}, fmt.Errorf("decode its body: %w", err)
	}
	repo := body.Repository.fullName()
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return ciEvent{}, err
	}
	if want := ciSubjectPrefix + contracts.SanitizeSubjectSegment(owner) + "." + contracts.SanitizeSubjectSegment(name) + "." + event; want != subject {
		return ciEvent{}, fmt.Errorf("its repository %s's %s is published on %s, not on its subject", repo, event, want)
	}
	decoded := ciEvent{action: body.Action, repo: repo, owner: owner, name: name}
	completed := body.Action == "completed"
	if event == ciWorkflowRun {
		run := body.WorkflowRun
		switch {
		case run == nil:
			return ciEvent{}, errors.New("it holds no workflow_run")
		case run.ID <= 0:
			return ciEvent{}, fmt.Errorf("its run's id is %d", run.ID)
		case run.RunAttempt == nil || *run.RunAttempt < 1:
			return ciEvent{}, fmt.Errorf("its run %d names no attempt", run.ID)
		case run.HeadSHA == "" || run.Path == "" || run.CreatedAt.IsZero():
			return ciEvent{}, fmt.Errorf("its run %d names no commit, workflow file or creation time", run.ID)
		case run.Repository.fullName() != repo:
			return ciEvent{}, fmt.Errorf("its run %d is of %q, not of its repository %q", run.ID, run.Repository.fullName(), repo)
		case completed != (run.Status == "completed"), run.Status == "completed" && run.UpdatedAt.IsZero():
			return ciEvent{}, fmt.Errorf("its action %q and its run %d's status %q disagree", body.Action, run.ID, run.Status)
		}
		decoded.runID, decoded.run = run.ID, fetchedRunFromItem(*run)
		return decoded, nil
	}
	job := body.WorkflowJob
	switch {
	case job == nil:
		return ciEvent{}, errors.New("it holds no workflow_job")
	case job.ID <= 0 || job.RunID <= 0:
		return ciEvent{}, fmt.Errorf("its job's id is %d and its run's %d", job.ID, job.RunID)
	case job.RunAttempt == nil || *job.RunAttempt < 1:
		return ciEvent{}, fmt.Errorf("its job %d names no attempt", job.ID)
	case job.Name == "" || job.HeadSHA == "":
		return ciEvent{}, fmt.Errorf("its job %d names no name or commit", job.ID)
	case completed != (job.Status == "completed"), job.Status == "completed" && job.Conclusion == nil:
		return ciEvent{}, fmt.Errorf("its action %q and its job %d's status %q disagree", body.Action, job.ID, job.Status)
	}
	decoded.runID, decoded.job = job.RunID, fetchedJobOf(job.jobItem)
	return decoded, nil
}
