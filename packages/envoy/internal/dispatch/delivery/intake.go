//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var ompSessionTrailer = regexp.MustCompile(`(?m)^Omp-Session:\s*(\S+)\s*$`)

var issueKeyCandidate = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\b`)

const IntakeCaller = "webhook_intake"

type Intake struct {
	pool              *store.Pool
	github            *githubapp.Client
	events            *events.Broker
	windowRepos       []string
	windowCI          CIRecords
	cancels           []cancel.Entry
	pushes            PushImports
	settings          *SettingsCache
	attributor        *Attributor
	headCommits       headCommitMessages
	ciResults         *CIResults
	records           heldRecordWatch
	mergedHeadRecords CIRecords
	heldDurable
}

func newIntake(tuning *intakeTuning, natsClient *bus.Client, pool *store.Pool, leases DurableLeases, github *githubapp.Client, broker *events.Broker, settings *SettingsCache, attributor *Attributor) *Intake {
	in := &Intake{pool: pool, github: github, events: broker, settings: settings, attributor: attributor, ciResults: NewCIResults(pool, github)}
	in.ciResults.clock = tuning.clock
	in.heldDurable = newHeldDurable(tuning, natsClient, leases, deliveryConsumerConfig, func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
		return intakeKey(msg, in.windowRepos, in.cancels)
	}, in.deliver)
	in.records.watch = &recordWatch{nats: natsClient, pool: pool, tuning: tuning}
	in.mergedHeadRecords = newMergedHeadRecords(natsClient)
	in.heldDurable.beforeTakeOver = func(ctx context.Context) error { return markOpenHeadsOwed(ctx, pool) }
	in.heldDurable.fallback = deliveryFallbackConfig
	in.heldDurable.bound = func() { in.records.start(in.hold) }
	in.heldDurable.createdAtTip = in.recordTipCreateGap
	in.heldDurable.missed = in.recordMissedGap
	return in
}

func (in *Intake) recordTipCreateGap(ctx context.Context) error {
	if len(in.windowRepos) == 0 {
		return nil
	}
	_, err := in.pool.Exec(ctx, `
		insert into merge_window_event_gaps (repo, reason, recorded_at)
		select null, $1, clock_timestamp() where exists (select from merge_window_event_positions)`,
		"the delivery durable was created at the stream's next message with no start of its own")
	return err
}

const windowMissedGapWait = 10 * time.Second

func (in *Intake) recordMissedGap(missed, after, at uint64) {
	if len(in.windowRepos) == 0 {
		return
	}
	reason := fmt.Sprintf("the delivery durable lost %d messages its filters held between stream sequences %d and %d: a purge, an expiry or a loss", missed, after, at)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), windowMissedGapWait)
		defer cancel()
		err := recordWindowGap(ctx, in.pool, "", reason)
		in.windowLog().Error("dispatch delivery: the delivery durable lost messages before delivering them; each merge window repository owes a cold start",
			"missed", missed, "after", after, "at", at, "gap_recorded", err == nil, "error", err)
	}()
}

type PushImports interface {
	Pushed(ctx context.Context, repo, branch string) error
}

var errPushNotHandedOver = errors.New("the push of a branch was not handed to the architecture importer")

func (in *Intake) Run(ctx context.Context) {
	if hook := in.tuning.awaitingSettings.Load(); hook != nil {
		(*hook)()
	}
	select {
	case <-in.settings.Read():
	case <-ctx.Done():
		return
	}
	in.records.ctx = ctx
	in.run(ctx)
	in.records.running.Wait()
}

func (in *Intake) route(ctx context.Context, settings *DeliverySettings, envelope *contracts.Envelope) (handled bool, err error) {
	ctx = withReceivedAt(withDeliveryID(ctx, envelope.SourceEventID), envelopeReceivedAt(envelope))
	raw := envelope.Payload
	if raw == "" {
		return false, in.applyWindow(ctx, envelope, nil, nil)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return false, fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	var kind string
	if field, ok := fields["kind"]; ok {
		if err := json.Unmarshal(field, &kind); err != nil {
			return false, fmt.Errorf("%w: kind: %w", errMalformedPayload, err)
		}
	}
	payload := flatPayload(fields)
	var handle func(context.Context, *DeliverySettings, map[string]string) (bool, error)
	switch kind {
	case "pr":
		handle = in.handlePullRequestEnvelope
	case "workflow":
		handle = in.routeWorkflowEnvelope
	case "push":
		err = in.handlePushEnvelope(ctx, payload)
	case "checks":
		err = in.handleChecksEnvelope(ctx, payload)
	case "review", "merge_group":
	case contracts.GitHubAuthorityKindRepository, contracts.GitHubAuthorityKindInstallation,
		contracts.GitHubAuthorityKindInstallationRepositories, contracts.GitHubAuthorityKindAuthorization:
		return false, in.applyGitHubAuthority(ctx, envelope, payload["repo"])
	default:
		return false, in.applyWindow(ctx, envelope, payload, fields)
	}
	if handle != nil {
		var wrote bool
		wrote, err = handle(ctx, settings, payload)
		if wrote {
			in.recordDeployed(ctx, *settings)
		}
		handled = settings != nil
	}
	windowErr := in.applyWindow(ctx, envelope, payload, fields)
	switch {
	case kind == "merge_group" && len(in.cancels) != 0:
		err = errors.Join(err, in.recordMergeGroupCancel(ctx, envelope, payload))
	case kind == "workflow" && len(in.cancels) != 0:
		in.recordMergeGroupCancelRun(ctx, payload)
	}
	return handled, errors.Join(err, windowErr)
}

func (in *Intake) handlePushEnvelope(ctx context.Context, payload map[string]string) error {
	branch, isBranch := strings.CutPrefix(payload["ref"], "refs/heads/")
	if !isBranch {
		return nil
	}
	left, err := in.attributor.LeaveClosedHeadsUnread(ctx, in.pool, payload["repo"], branch, payload["after"], payload["head_subject"])
	switch {
	case err != nil:
		in.tuning.log.Warn("dispatch delivery: a push's lost-close check wrote nothing", "repo", payload["repo"], "branch", branch, "error", err)
	case left > 0:
		in.tuning.log.Info("dispatch delivery: a push left open pull request heads unread: their close or merge may not have reached Dispatch",
			"repo", payload["repo"], "branch", branch, "heads", left)
	}
	if in.pushes == nil {
		return nil
	}
	if err := in.pushes.Pushed(ctx, payload["repo"], branch); err != nil {
		return fmt.Errorf("%w: %w", errPushNotHandedOver, err)
	}
	return nil
}

func (in *Intake) recordDeployed(ctx context.Context, settings DeliverySettings) {
	written, err := RecordDeployedEvents(ctx, in.pool, settings, in.events)
	if err != nil {
		in.tuning.log.Error("dispatch delivery: record issue.deployed after an envelope", "error", err)
	}
	if written > 0 {
		in.tuning.log.Info("dispatch delivery: recorded issue.deployed", "events", written, "by", "intake")
	}
	if _, err := RecordProductionDeploys(ctx, in.pool, in.events, settings); err != nil {
		in.tuning.log.Error("dispatch delivery: record production deploys after an envelope", "error", err)
	}
}

func (in *Intake) routeWorkflowEnvelope(ctx context.Context, settings *DeliverySettings, payload map[string]string) (bool, error) {
	if taken, err := in.readCIResultsRun(ctx, payload); taken {
		return false, err
	}
	if settings == nil || !strings.EqualFold(payload["repo"], settings.DeployRepo) {
		return false, nil
	}
	switch path := payload["path"]; {
	case workflowPathIs(path, settings.DeployWorkflowPath):
		return storeDeployDelivery(ctx, in.clock, in.pool, in.github, *settings, payload)
	case workflowPathIs(path, settings.PRChecksWorkflowPath):
		_, err := storeWorkflowDelivery(ctx, in.clock, in.pool, in.github, *settings, DeliveryRunKindPRChecks, payload)
		return false, err
	default:
		return false, nil
	}
}

func workflowPathIs(path, setting string) bool {
	return path == setting || (!strings.Contains(setting, "/") && path == ".github/workflows/"+setting)
}

func sameWorkflow(a, b string) bool {
	return workflowPathIs(a, b) || workflowPathIs(b, a)
}

var (
	errTimelineNotStored  = errors.New("delivery timeline row not stored")
	errWorkflowRunID      = errors.New("workflow envelope: malformed run_id")
	errDeployNotInstalled = fmt.Errorf("%w: the App is not installed on the deploy repository", errTimelineNotStored)
)

func timelineFinal(err error) bool {
	return errors.Is(err, errWorkflowRunID) || errors.Is(err, githubapp.ErrNoInstallation) ||
		errors.Is(err, ErrPullRequestNotFound) || errors.Is(err, ErrRunNotFound)
}

func timelineRetry(err error) error {
	if err == nil || timelineFinal(err) {
		return err
	}
	return fmt.Errorf("%w: %w", errTimelineNotStored, err)
}

func storeDeployDelivery(ctx context.Context, clock pageClock, pool *store.Pool, github *githubapp.Client, settings DeliverySettings, payload map[string]string) (bool, error) {
	wrote, err := storeWorkflowDelivery(ctx, clock, pool, github, settings, DeliveryRunKindDeploy, payload)
	return wrote, deployTimelineRetry(err, settings.DeployRepo, settings)
}

func deployTimelineRetry(err error, repoFull string, settings DeliverySettings) error {
	if errors.Is(err, githubapp.ErrNoInstallation) && strings.EqualFold(repoFull, settings.DeployRepo) {
		return fmt.Errorf("%w: %w", errDeployNotInstalled, err)
	}
	return timelineRetry(err)
}

func (in *Intake) readCIResultsRun(ctx context.Context, payload map[string]string) (bool, error) {
	if payload["action"] != "completed" || !contracts.IsCIResultsPath(payload["path"]) {
		return false, nil
	}
	repository := payload["repo"]
	projects, err := specresults.DefaultRepositoryProjects(ctx, in.pool, repository)
	if err != nil {
		return true, fmt.Errorf("CI-results run %s of %s: %w", payload["run_id"], repository, err)
	}
	if len(projects) == 0 {
		return false, nil
	}
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return true, fmt.Errorf("CI-results workflow envelope of %s: malformed run_id %q: %w", repository, payload["run_id"], err)
	}
	attempt, err := strconv.ParseInt(payload["run_attempt"], 10, 32)
	if err != nil {
		return true, fmt.Errorf("CI-results workflow envelope of %s run %d: malformed run_attempt %q: %w", repository, runID, payload["run_attempt"], err)
	}
	read, err := in.ciResults.Read(ctx, projects[0], specresults.RunKey{Repository: repository, RunID: runID, Attempt: attempt})
	switch {
	case err != nil:
		return true, err
	case read.Outcome == CIRunPending:
		return true, fmt.Errorf("CI-results run %d attempt %d of %s is not completed at GitHub, so its read is pending; the CI reconcile pass reads it once it is", runID, attempt, repository)
	case read.Outcome == specresults.ReadRecorded, read.Outcome == specresults.ReadRefused:
		in.tuning.log.Info("dispatch delivery: read a CI-results run", "repo", repository, "run_id", runID, "attempt", attempt,
			"project", projects[0], "outcome", read.Outcome, "results", read.Results, "code", read.Code)
	}
	return true, nil
}

var errMalformedPayload = errors.New("malformed envelope payload")

func flatPayload(fields map[string]json.RawMessage) map[string]string {
	payload := make(map[string]string, len(fields))
	for name, field := range fields {
		var value string
		if json.Unmarshal(field, &value) == nil {
			payload[name] = value
		}
	}
	return payload
}

var githubIntakeSubjects = append(contracts.GithubFiltersWithoutNamedOnly(contracts.GithubTopicPrefix+"*.*"),
	contracts.GithubTopicPrefix+"*.*.stream.*.merge_conflict")

const intakeMessageTimeout = time.Minute

const intakeMaxAckPending = 4

func (t *intakeTuning) ackWait() time.Duration {
	return time.Duration(t.maxAckPending)*t.messageTimeout + t.ackLanding
}

const intakeAckLanding = time.Minute

func deliveryConsumerConfig(tuning *intakeTuning) natsgo.ConsumerConfig {
	return natsgo.ConsumerConfig{
		Durable:        bus.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: githubIntakeSubjects,
		DeliverPolicy:  natsgo.DeliverNewPolicy,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        tuning.ackWait(),
		MaxAckPending:  tuning.maxAckPending,
		Metadata:       consumerGenerationMetadata(),
	}
}

const deliveryFallbackGeneration = 2

func deliveryFallbackConfig(config natsgo.ConsumerConfig) natsgo.ConsumerConfig {
	config.FilterSubject = contracts.GithubTopicPrefix + ">"
	config.FilterSubjects = nil
	config.Metadata = map[string]string{consumerGenerationKey: strconv.Itoa(deliveryFallbackGeneration)}
	return config
}

const consumerConfigGeneration = 4

const consumerGenerationKey = "dispatch.consumer-generation"

func consumerGenerationMetadata() map[string]string {
	return map[string]string{consumerGenerationKey: strconv.Itoa(consumerConfigGeneration)}
}

func (in *Intake) deliver(d *intakeDelivery, message intakeMessage) {
	msg, handling := message.msg, d.handling
	notStored := false
	defer func() {
		if handling.Err() != nil {
			in.tuning.log.Warn("dispatch delivery: the intake stopped before the event's handling finished; handing it back", "subject", msg.Subject)
			d.handBack(msg)
			return
		}
		if notStored {
			d.handBackOwn(msg, in.tuning.headWriteRedeliverAfter)
			return
		}
		d.acknowledge(msg)
	}()
	ctx, cancel := in.clock.WithTimeout(githubrate.WithCaller(handling, IntakeCaller), in.tuning.messageTimeout)
	defer cancel()
	if meta, err := msg.Metadata(); err == nil {
		ctx = withStreamSeq(ctx, meta.Sequence.Stream)
	}

	envelope := message.envelope
	if envelope == nil {
		decoded, err := decodeEnvelope(msg.Data)
		if err != nil {
			in.tuning.log.Error("dispatch delivery: decode envelope", "subject", msg.Subject, "error", err)
			notStored = in.windowUndecodable(ctx, msg.Subject, err)
			return
		}
		envelope = &decoded
	}
	handled, err := in.route(ctx, in.settings.Load(), envelope)
	if errors.Is(err, errWindowNotRecorded) {
		notStored = in.windowNotRecorded(withDeliveryID(ctx, envelope.SourceEventID), msg, err)
		return
	}
	switch {
	case errors.Is(err, errMalformedPayload):
		in.tuning.log.Error("dispatch delivery: decode envelope payload", "subject", msg.Subject, "error", err)
		notStored = in.windowUndecodable(ctx, msg.Subject, err)
		return
	case errors.Is(err, errTimelineNotStored) ||
		((errors.Is(err, ErrHeadNotStored) || errors.Is(err, errMergedHeadCINotKept)) && needsPullRequestReplay(envelope.Payload)):
		notStored = in.handBackOrOweDelivery(handling, msg, envelope, err)
		return
	case errors.Is(err, ErrHeadNotStored):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a pull request's head row could not be stored in the deliveries allowed; acknowledging the envelope, whose pull request now has no head row until a later `pull_request` event for it, or the read-through a recorded result makes, writes one",
			"dispatch delivery: a pull request's head row was not stored; handing the envelope back")
		return
	case errors.Is(err, errMergeGroupNotRecorded):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a merge group event could not be recorded for the merge-group cancel in the deliveries allowed; acknowledging the envelope, whose group the cancel does not act on",
			"dispatch delivery: a merge group event was not recorded for the merge-group cancel; handing the envelope back",
			"delivery_guid", envelope.SourceEventID)
		return
	case errors.Is(err, errGitHubAuthorityNotApplied):
		notStored = true
		in.logGitHubAuthorityHandBack(msg, err, envelope.SourceEventID)
		return
	case errors.Is(err, errCheckStatesNotMarked):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a settlement of a pull request's checks could not mark its issues in the deliveries allowed; acknowledging the envelope, whose issues' check states wait for their next mark",
			"dispatch delivery: a settlement of a pull request's checks marked no issue; handing the envelope back")
		return
	case errors.Is(err, errPushNotHandedOver):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a push of a branch could not be handed to the architecture importer in the deliveries allowed; acknowledging the envelope, whose sources the importer's pass reads once an hour has passed since their last successful sync",
			"dispatch delivery: a push of a branch was not handed to the architecture importer; handing the envelope back")
		return
	case errors.Is(err, errMergedHeadCINotKept):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: the CI runs of a merged pull request's final head could not be kept in the deliveries allowed; acknowledging the envelope",
			mergedHeadHandBackLine)
		return
	case err != nil:
		in.tuning.log.Warn("dispatch delivery: process event", "subject", msg.Subject, "error", err)
		return
	case !handled:
		return
	}
	if err := RecordEventAt(ctx, in.pool); err != nil {
		in.tuning.log.Error("dispatch delivery: record event freshness", "error", err)
	}
}

func (in *Intake) notStoredHandBack(msg *natsgo.Msg, err error, spent, handBack string, fields ...any) bool {
	delivered, done := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	attrs := append([]any{"subject", msg.Subject}, fields...)
	if done {
		in.tuning.log.Error(spent, append(attrs, "deliveries", delivered, "error", err)...)
		return false
	}
	in.tuning.log.Warn(handBack, append(attrs, "delivery", delivered, "deliveries_allowed", in.tuning.headWriteMaxDeliveries,
		"redeliver_after", in.tuning.headWriteRedeliverAfter, "error", err)...)
	return true
}

func (in *Intake) logGitHubAuthorityHandBack(msg *natsgo.Msg, err error, guid string) {
	delivered, _ := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	if delivered > in.tuning.headWriteMaxDeliveries {
		in.tuning.log.Error("dispatch delivery: a GitHub authority event was not applied past the head-write delivery cap; handing the envelope back, still holding an in-flight slot",
			"subject", msg.Subject, "delivery_guid", guid, "deliveries", delivered,
			"redeliver_after", in.tuning.headWriteRedeliverAfter, "error", err)
		return
	}
	in.tuning.log.Warn("dispatch delivery: a GitHub authority event was not applied; handing the envelope back",
		"subject", msg.Subject, "delivery_guid", guid, "delivery", delivered,
		"redeliver_after", in.tuning.headWriteRedeliverAfter, "error", err)
}

const headWriteRedeliverAfter = 10 * time.Second

const headWriteMaxDeliveries uint64 = 30

func headWriteDeliveriesSpent(logger *slog.Logger, msg *natsgo.Msg, allowed uint64) (delivered uint64, spent bool) {
	meta, err := msg.Metadata()
	if err != nil {
		logger.Error("dispatch delivery: read how often the envelope whose write was not stored has been delivered",
			"subject", msg.Subject, "error", err)
		return 0, false
	}
	return meta.NumDelivered, meta.NumDelivered >= allowed
}

var errCheckStatesNotMarked = errors.New("the check states of the issues holding the settled pull request were not marked owed")

func (in *Intake) handleChecksEnvelope(ctx context.Context, payload map[string]string) error {
	number, err := strconv.Atoi(payload["number"])
	if err != nil {
		return fmt.Errorf("checks envelope: malformed number %q: %w", payload["number"], err)
	}
	repo := payload["repo"]
	if _, err := in.pool.Exec(ctx, settledPullRequestOwed, repo, number); err != nil {
		return fmt.Errorf("%w: %s#%d: %w", errCheckStatesNotMarked, repo, number, err)
	}
	return in.pullRequestWriter().keepMergedHeadCI(ctx, repo, number, payload["sha"], mergedHeadSourceSettlement)
}

var settledPullRequestOwed = recordedPullRequestOwed("true")

func markOpenHeadsOwed(ctx context.Context, pool *store.Pool) error {
	if _, err := pool.Exec(ctx, `
		select check_states_owe(owed.issue_key)
		from (
		  select h.issue_key from pull_request_heads h
		  where h.state = 'open' and h.issue_key is not null
		  union
		  select l.issue_key
		  from (
		    select issue_key, regexp_match(url, '`+pullRequestURLPattern+`') as part
		    from issue_external_links
		  ) l
		  join pull_request_heads h
		    on lower(h.repo) = any(check_states_repo_spellings(lower(l.part[1] || '/' || l.part[2])))
		   and h.number = l.part[3]::integer and h.state = 'open'
		  where l.part is not null and l.part[2] not in ('.', '..')
		) owed
		order by owed.issue_key`); err != nil {
		return fmt.Errorf("mark the check states of every issue holding an open pull request owed: %w", err)
	}
	return nil
}

type pullRequestWriter struct {
	pool              *store.Pool
	github            *githubapp.Client
	events            *events.Broker
	attributor        *Attributor
	clock             pageClock
	log               *slog.Logger
	headCommits       *headCommitMessages
	mergedHeadRecords CIRecords
}

func (in *Intake) pullRequestWriter() pullRequestWriter {
	return pullRequestWriter{
		pool: in.pool, github: in.github, events: in.events, attributor: in.attributor,
		clock: in.clock, log: in.tuning.log, headCommits: &in.headCommits, mergedHeadRecords: in.mergedHeadRecords,
	}
}

func (in *Intake) handlePullRequestEnvelope(ctx context.Context, settings *DeliverySettings, payload map[string]string) (bool, error) {
	return in.pullRequestWriter().apply(ctx, settings, payload)
}

func (w pullRequestWriter) apply(ctx context.Context, settings *DeliverySettings, payload map[string]string) (bool, error) {
	if payload["kind"] != "pr" {
		return false, nil
	}
	repoFull := payload["repo"]
	number, err := strconv.Atoi(payload["number"])
	if err != nil {
		return false, fmt.Errorf("pull-request envelope: malformed number %q: %w", payload["number"], err)
	}
	if payload["action"] == "edited" && payload["merged"] == "true" {
		if err := ForgetAttributionInputs(ctx, w.pool, repoFull, number); err != nil {
			return false, markHeadNotStored(err)
		}
	}
	merge := payload["action"] == "closed" && payload["merged"] == "true"
	storesMerge := merge && settings != nil
	messages, headErr := w.recordPullRequestHead(ctx, payload, number)
	headStored := true
	if headErr != nil {
		w.log.Warn("dispatch delivery: record a pull request's head",
			"repo", repoFull, "number", number, "error", headErr)
		if errors.Is(headErr, ErrHeadNotStored) {
			if !storesMerge {
				return false, headErr
			}
			headStored = false
		}
	}
	var owed error
	if !headStored {
		owed = headErr
	}
	var wrote bool
	var timelineErr error
	if storesMerge {
		var err error
		wrote, err = w.attributor.storeMergedDelivery(ctx, w.clock, w.pool, w.github, *settings, payload, number, messages)
		timelineErr = deployTimelineRetry(err, repoFull, *settings)
	}
	if payload["action"] == "closed" && headStored {
		if err := w.keepMergedHeadCI(ctx, repoFull, number, payload["head_sha"], mergedHeadSourceMerge); err != nil {
			if !storesMerge {
				return false, err
			}
			owed = errors.Join(owed, err)
		}
	}
	return wrote, errors.Join(owed, timelineErr)
}

func (a *Attributor) storeMergedDelivery(ctx context.Context, clock pageClock, pool *store.Pool, github *githubapp.Client, settings DeliverySettings, payload map[string]string, number int, messages []string) (bool, error) {
	repoFull, author := payload["repo"], payload["author"]

	if containsString(settings.ExcludedRepos, repoFull) {
		return false, nil
	}
	if !containsString(settings.PopulationAuthors, author) {
		return false, nil
	}

	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, err
	}

	fetched, fetchErr := FetchPullRequest(ctx, clock, github, owner, repo, number)
	if fetchErr != nil {
		return false, fmt.Errorf("complete merged PR %s#%d: %w", repoFull, number, fetchErr)
	}
	if fetched.MergedAt == nil {
		return false, fmt.Errorf("merged-PR envelope for %s#%d, but GitHub reports it unmerged", repoFull, number)
	}

	raw := RawPullRequest{Repo: repoFull, Number: number, Title: fetched.Title, Author: fetched.Author, Labels: fetched.Labels, MergedAt: *fetched.MergedAt}
	isPopulation, err := IsPopulationPR(raw, settings)
	if err != nil {
		return false, fmt.Errorf("classify %s#%d: %w", repoFull, number, err)
	}
	if !isPopulation {
		return false, DeletePullRequest(ctx, pool, repoFull, number)
	}

	return a.completePullRequest(ctx, clock, pool, github, owner, repo, repoFull, number, fetched, messages, envelopeEventTime(payload["updated_at"], receivedAt(ctx)))
}

func envelopeHeadMove(payload map[string]string) (before string, reopened bool) {
	switch payload["action"] {
	case "synchronize":
		if given := payload["before"]; commitid.Valid(given) && !commitid.Zero(given) {
			return given, false
		}
	case "reopened":
		return "", true
	}
	return "", false
}

func (a *Attributor) completePullRequest(ctx context.Context, waits pageClock, pool *store.Pool, github *githubapp.Client, owner, repo, repoFull string, number int, fetched FetchedPullRequest, read []string, mergeEventAt *time.Time) (bool, error) {
	messages := read
	if messages == nil {
		paged, err := fetchCommitMessages(ctx, waits, github, owner, repo, number)
		if err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return false, limited
			}
			return false, fmt.Errorf("complete %s#%d: %w", repoFull, number, err)
		}
		messages = paged
	}
	inputs := attributionInputsFrom(attributionFacts{
		Repo: repoFull, URL: fetched.URL, Title: fetched.Title, Body: fetched.Body,
		HeadRef: fetched.HeadRef, CommitMessages: messages,
	})
	inputs.HeadRepo = &fetched.HeadRepo
	return a.storeCompletedPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: repoFull, Number: number, Title: fetched.Title, URL: fetched.URL, Author: fetched.Author,
		CreatedAt: &fetched.CreatedAt, MergedAt: fetched.MergedAt, FirstCommitAt: fetched.FirstCommitAt,
		MergeCommitSHA: fetched.MergeCommitSHA, Additions: fetched.Additions, Deletions: fetched.Deletions,
		Rework: IsRework(fetched.Title), Sessions: sessionTrailers(messages),
		Attribution: &inputs, Partial: false,
	}, mergeEventAt)
}

func storeWorkflowDelivery(ctx context.Context, clock pageClock, pool *store.Pool, github *githubapp.Client, settings DeliverySettings, kind DeliveryRunKind, payload map[string]string) (bool, error) {
	if payload["kind"] != "workflow" {
		return false, nil
	}
	repoFull := settings.DeployRepo
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, err
	}
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return false, fmt.Errorf("%w %q: %w", errWorkflowRunID, payload["run_id"], err)
	}

	fetched, err := FetchWorkflowRun(ctx, clock, github, owner, repo, runID)
	if err != nil {
		return false, fmt.Errorf("verify run %d against GitHub: %w", runID, err)
	}

	if kind == DeliveryRunKindDeploy && payload["action"] == "completed" {
		eventAttempt, _ := strconv.Atoi(payload["run_attempt"])
		readAttempt := 0
		if fetched.RunAttempt != nil {
			readAttempt = *fetched.RunAttempt
		}
		if readAttempt < eventAttempt || (fetched.CompletedAt == nil && (eventAttempt == 0 || readAttempt == eventAttempt)) {
			return false, fmt.Errorf("deploy run %d attempt %d has not reported its completion", runID, eventAttempt)
		}
	}

	if err := UpsertRun(ctx, pool, StoredRun(repoFull, kind, fetched)); err != nil {
		return false, fmt.Errorf("upsert run %d: %w", runID, err)
	}

	if fetched.CompletedAt == nil {
		return true, nil
	}
	fetchedJobs, whole, err := ListWorkflowRunJobs(ctx, clock, github, owner, repo, runID)
	if err != nil {
		return true, fmt.Errorf("fetch jobs of run %d: %w", runID, err)
	}
	jobs := RunJobs(repoFull, runID, fetchedJobs, settings.Production())
	return true, UpsertRunJobs(ctx, pool, repoFull, runID, fetched.RunAttempt, jobs, listedAfterEnd(fetched.RunAttempt, whole))
}

const maxCommitPages = 5

const commitPageLimit = 16 << 20

func fetchCommitMessages(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) ([]string, error) {
	token := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number)
	return messages, err
}

func fetchCommitMessagesWithToken(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) ([]string, int, error) {
	return client.PullRequestCommitMessages(ctx, owner, repo, number, maxCommitPages, commitPageLimit, token, pageRetry(waits))
}

type CommitMessageReads struct {
	mu    sync.Mutex
	reads map[pullRequestKey]*commitMessageRead
}

type commitMessageRead struct {
	done     chan struct{}
	messages []string
	err      error
}

func (m *CommitMessageReads) read(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) ([]string, error) {
	if m == nil {
		messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number)
		return messages, err
	}
	key := pullRequestKey{repo: strings.ToLower(owner + "/" + repo), number: number}
	m.mu.Lock()
	held, found := m.reads[key]
	if !found {
		if m.reads == nil {
			m.reads = map[pullRequestKey]*commitMessageRead{}
		}
		held = &commitMessageRead{done: make(chan struct{})}
		m.reads[key] = held
	}
	m.mu.Unlock()
	if found {
		select {
		case <-held.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else {
		held.messages, _, held.err = fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number)
		close(held.done)
	}
	return slices.Clip(held.messages), held.err
}

func sessionTrailers(messages []string) []string {
	sessions := distinct.New()
	for _, message := range messages {
		for _, match := range ompSessionTrailer.FindAllStringSubmatch(message, -1) {
			sessions.Add(match[1])
		}
	}
	return sessions.List()
}

func mapRunConclusion(raw string) *DeliveryRunConclusion {
	c := DeliveryRunConclusion(raw)
	if !slices.Contains(DeliveryRunConclusions, c) {
		return nil
	}
	return &c
}

func mapJobConclusion(raw *string) *DeliveryJobConclusion {
	if raw == nil {
		return nil
	}
	c := DeliveryJobConclusion(*raw)
	if !slices.Contains(DeliveryJobConclusions, c) {
		return nil
	}
	return &c
}

func containsString(values []string, s string) bool {
	for _, v := range values {
		if v == s {
			return true
		}
	}
	return false
}
