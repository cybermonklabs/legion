// Intake (LEGION-567): a Dispatch server consumer of the GitHub events Envoy already relays over
// NATS (every kind of GitHub's lane but ci and stream, githubIntakeSubjects), for live updates
// between the five-minute reconcile's passes.
// Every write here goes through the same upsert functions reconcile uses (store.go), so a NATS
// redelivery does not duplicate a write. If retries cannot store a merge or deploy run, intake
// keeps the accepted envelope for reconcile to retry by its pull request or run ID. The head
// pass itself reads only the rows a write left unread (ListStalePullRequestHeads). A head row
// write that did not land is handed back to NATS for a bounded number of redeliveries
// (ErrHeadNotStored, headWriteMaxDeliveries), and so is the record of a merge group event of a
// repository the merge-group cancel acts on (errMergeGroupNotRecorded), which is written before the
// message is acknowledged and which nothing else would write, a settlement of a pull request's
// checks whose mark of the check states of the issues holding it did not land
// (errCheckStatesNotMarked): no table stores an open head's CI run, so nothing else marks them, and
// a merge or a settlement of a merged head whose CI runs the intake could not keep
// (errMergedHeadCINotKept, ci_merged_heads.go), which nothing else keeps once the listener's record
// expires. A failed GitHub authority transaction retries without a cap
// (errGitHubAuthorityNotApplied). Intake.deliver explains why it keeps an in-flight slot and logs
// at ERROR past the head-write cap. The intake also hands a push of a branch to the architecture
// importer (PushImports), so a component source's branch is imported when it moves, and the
// importer's five-minute pass then leaves the source unread for an hour, so a hand-off that
// fails is handed back as well, under the head write's bound (errPushNotHandedOver).
//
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

// IntakeCaller is the caller kind of every call to GitHub the two intakes make for a webhook
// event (githubrate.WithCaller), which the rate reading counts the process's own calls by: the
// GitHub intake's handler (Intake.deliver) and the job intake's reads (JobIntake.Run).
const IntakeCaller = "webhook_intake"

// Intake handles the GitHub App's PR, workflow-run and branch-push envelopes. intakeKey decides
// before decoding which subjects it wants: notifications.github.<owner>.<repo>.pr.<n>,
// .pr.<n>.checks, .workflow.<file>.<action>, .push.branch.<branch> and a GitHub authority event's
// subject (contracts.IsGitHubAuthorityKind) of every repository; .pr.<n>.review of a repository in
// the merge window alone; and .merge_group of one in the window or in DISPATCH_MERGE_GROUP_CANCELS.
// Other subjects, including jobs and tag pushes, are acknowledged without decode. A renamed
// repository's duplicate envelope is dropped if its subject and payload name different
// repositories.
//
// A PR runs under its subject's repository and number; a branch push runs under its subject's
// repository; a workflow run uses its payload's repo and run_id. A key runs in delivery order
// so an older GitHub read cannot overwrite a newer one. Other keys run concurrently within
// intakeMaxAckPending. Branch pushes hand matching enabled sources to architecture.Importer.Pushed
// without changing last_event_at or writing issue.deployed. A failed hand-off
// (errPushNotHandedOver) is handed back for redelivery, logged at WARN, until the deliveries
// allowed are spent (headWriteMaxDeliveries); then it is logged at ERROR and acknowledged, and
// architecture.Run's pass reads the source once its latest successful sync is older than
// architecture's syncCover.
//
// StartIntakes wires the consumer, GitHub App, database, event broker and optional importer.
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
	return in
}

// PushImports is what the intake hands a push of a branch to: the architecture importer
// (architecture.Importer.Pushed), which imports every enabled component source on that repository
// and branch. repo is the push's payload's, `owner/name` in GitHub's case, and branch is the ref
// without `refs/heads/`. The delivery package declares it rather than importing the importer, so
// that it depends on no architecture package.
//
// Pushed runs on the push's key's goroutine (intakeKey) under the message's deadline, and the
// message holds one of the intake's in-flight slots (intakeMaxAckPending) until it returns, so it
// returns without waiting for the import it starts. ctx holds no connection of the pool (deliver),
// so Pushed may read through the pool. A failure it answers is errPushNotHandedOver's, and deliver
// hands the message back for redelivery, as it does one whose head row was not stored.
type PushImports interface {
	Pushed(ctx context.Context, repo, branch string) error
}

var errPushNotHandedOver = errors.New("the push of a branch was not handed to the architecture importer")

// Run delivers GitHub events from the durable consumer while this process holds the durable's
// hold, and stands by for the hold while another process holds it, until ctx is cancelled; then
// it stops delivering and releases the hold (heldDurable.stop) under intakeStopBudget from ctx's
// end before it returns. It binds the durable whether or not delivery settings are saved: a pull
// request's head row (recordPullRequestHead) and a push of a branch (handlePushEnvelope) read no
// setting, and a deployment with none still compares its check results with pull request heads
// (api/results_ci.go, NewestPullRequestHead). Only the delivery timeline's own work reads the
// settings (route). It binds nothing before the settings cache's first read has answered
// (SettingsCache.Read), whatever that read found: until then the cache holds nil, and a deployment
// with settings would route a merge, a workflow run and the event freshness by no settings and drop
// them. A Run whose ctx ends before that read returns at once, having bound and held nothing. As it
// begins that wait it runs its tuning's awaitingSettings hook, when a test set one.
//
// The durable carries the filter subjects githubIntakeSubjects, which no setting changes, so no
// setting rebinds it. Each message is routed by the settings the cache holds when its handler
// runs, so a settings change -- saved settings, a different deploy repository or workflow path --
// takes effect as soon as the cache has read it, with no restart and no rebind. route does the
// rest of the filtering, from those settings.
//
// Several envoy-dispatch processes run at once during a rolling release, of this build and of the
// one before it, and exactly one of them delivers from the durable: the one holding its hold
// (heldDurable). The others stand by, trying for the hold every durableBindInterval for the life
// of the process, with no deadline, and take the durable over within seconds of the holder
// releasing its hold, or of the hold lapsing when the holder dies. A holder checks every
// intakeHoldRenew that the durable still delivers to it, and stops delivering the moment its hold
// is lost.
//
// The PR-checks workflow path is live-reachable only for a fork-originated pull request: Envoy's
// own webhook normalizer (contracts.GithubEnvelopes, untouched by this package) drops a
// workflow_run envelope whose pull_requests array is non-empty, which GitHub populates for a
// same-repo PR's run but reports empty for a cross-fork one. For the common same-repo case those
// runs never arrive here at all; the five-minute reconcile is the only path that ever records
// them. Routed rather than ignored because it is the only live-update path for the fork case,
// which does reach it. The normalizer relays a run of either CI-results workflow
// (contracts.CIResultsPath, contracts.CIResultsPushPath) whatever pull requests it names, so each
// such run arrives here, and route hands a completed one to the reader of CI-results runs
// (readCIResultsRun).
//
// While it holds the durable's hold it also runs the CI record watch (heldRecordWatch), which each
// take-over starts and which stops with the hold or with ctx; Run returns once that watch has
// stopped, so the caller's stop closes neither the client nor the pool under it.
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
		return false, nil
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
		return false, nil
	}
	if handle != nil {
		var wrote bool
		wrote, err = handle(ctx, settings, payload)
		if wrote {
			in.recordDeployed(ctx, *settings)
		}
		handled = settings != nil
	}
	if len(in.windowRepos) != 0 {
		formerBase, baseErr := windowFormerBase(ctx, in.pool, in.windowRepos, payload)
		if _, windowErr := recordWindowFields(ctx, in.pool, in.windowRepos, in.attributor.approvalCheck, payload, fields); windowErr != nil {
			if errors.Is(windowErr, errWindowBasePushNotRecorded) {
				err = errors.Join(err, windowErr)
			} else {
				in.tuning.log.Error("dispatch delivery: record the merge window's facts; the window's reconcile repairs them",
					"kind", kind, "error", windowErr)
			}
		}
		if journalErr := errors.Join(baseErr, RecordWindowEvents(ctx, in.pool, in.github, in.windowCI, in.windowRepos, payload, fields, formerBase)); journalErr != nil {
			in.tuning.log.Error("dispatch delivery: journal the merge window's GitHub events", "kind", kind, "error", journalErr)
		}
	}
	switch {
	case kind == "merge_group" && len(in.cancels) != 0:
		err = in.recordMergeGroupCancel(ctx, envelope, payload)
	case kind == "workflow" && len(in.cancels) != 0:
		in.recordMergeGroupCancelRun(ctx, payload)
	}
	return handled, err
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
		// A pr_checks run records no deploy (RecordProductionDeploys reads deploy runs alone), so
		// storing one can ship nothing: the envelope ends with no deployed pass.
		_, err := storeWorkflowDelivery(ctx, in.clock, in.pool, in.github, *settings, DeliveryRunKindPRChecks, payload)
		return false, err
	default:
		return false, nil
	}
}

// workflowPathIs reports whether path, a run's workflow path as GitHub sends it, is the workflow a
// setting names. A stored setting can hold the file name alone, such as deploy.yml, which GitHub's
// workflow API takes too.
func workflowPathIs(path, setting string) bool {
	return path == setting || (!strings.Contains(setting, "/") && path == ".github/workflows/"+setting)
}

// sameWorkflow reports whether two workflow settings name one workflow, each by its path or its
// file name.
func sameWorkflow(a, b string) bool {
	return workflowPathIs(a, b) || workflowPathIs(b, a)
}

var (
	errTimelineNotStored = errors.New("delivery timeline row not stored")
	errWorkflowRunID     = errors.New("workflow envelope: malformed run_id")
	// The deploy repository's merges and deploy runs have no other source once their delivery is
	// acknowledged, and the App can be off the deploy repository for a while, as when Dispatch
	// moves to another App.
	errDeployNotInstalled = fmt.Errorf("%w: the App is not installed on the deploy repository", errTimelineNotStored)
)

// timelineFinal reports whether err is an answer about the envelope that no retry changes. A
// merge in a repository other than the deploy repository that no installation covers stays final
// (deployTimelineRetry): a population author can merge there, and its saved envelope would be read
// again for 28 days.
func timelineFinal(err error) bool {
	return errors.Is(err, errWorkflowRunID) || errors.Is(err, githubapp.ErrNoInstallation) ||
		errors.Is(err, ErrPullRequestNotFound) || errors.Is(err, ErrRunNotFound)
}

// GitHub's sweep only retries failed HTTP deliveries. If intake already received the envelope,
// its durable consumer must retry failures that prevented it from storing the timeline row.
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

// deployTimelineRetry is timelineRetry for a timeline write of repoFull, which saves the delivery
// of the deploy repository while the App is not installed there; the permission check holds its
// replay until the App is back.
func deployTimelineRetry(err error, repoFull string, settings DeliverySettings) error {
	if errors.Is(err, githubapp.ErrNoInstallation) && strings.EqualFold(repoFull, settings.DeployRepo) {
		return fmt.Errorf("%w: %w", errDeployNotInstalled, err)
	}
	return timelineRetry(err)
}

// readCIResultsRun reads the run a workflow envelope names with the reader of CI-results runs
// (CIResults.Read) where the envelope is one of a run of contracts.CIResultsPath or
// contracts.CIResultsPushPath (contracts.IsCIResultsPath), with the action completed, of a
// repository a project defaults to, as the reader tests it (specresults.DefaultRepositoryProjects),
// and answers whether it was one. Any other envelope, a requested or in_progress one among them, is
// not one, and routeWorkflowEnvelope routes it as it routes every other workflow run.
//
// The envelope names the run and the attempt alone: the reader reads every fact it records from
// GitHub, so an envelope a bearer forged can have Dispatch read a run, and never record one GitHub
// does not hold. The run is read for the first of the projects by key, and the read refuses a run of
// a repository two projects default to, naming them. A read that is pending, an attempt GitHub has
// not completed or names no such attempt of yet, a read that failed, and an envelope whose run_id
// or run_attempt is malformed are answered as an error, which deliver logs at WARN
// (`process event`) and acknowledges. A recorded and a refused read are logged at INFO.
// A run_attempt past the int32 range is malformed: an attempt is a small
// number, spec_check_run_reads keeps it in an integer (int4) column, and the reader converts it to
// int, which is 32 bits wide on a 32-bit platform.
// This hand-off ships with its CI reconcile recovery: the next watermark-based listing reads
// a run created since the watermark, and the resumable sweep reads a later attempt of an older
// run (cireconcile.Reconciler.readCIResultsRuns). No such envelope is acknowledged without that
// recovery in the same release.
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

var githubIntakeSubjects = contracts.GithubFiltersWithoutNamedOnly(contracts.GithubTopicPrefix + "*.*")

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

const consumerConfigGeneration = 3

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

	envelope := message.envelope
	if envelope == nil {
		decoded, err := decodeEnvelope(msg.Data)
		if err != nil {
			in.tuning.log.Error("dispatch delivery: decode envelope", "subject", msg.Subject, "error", err)
			return
		}
		envelope = &decoded
	}
	handled, err := in.route(ctx, in.settings.Load(), envelope)
	switch {
	case errors.Is(err, errMalformedPayload):
		in.tuning.log.Error("dispatch delivery: decode envelope payload", "subject", msg.Subject, "error", err)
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
	case errors.Is(err, errWindowBasePushNotRecorded):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: could not record the base branch move; the old file lists stay current until the head or base name changes or a later event invalidates them",
			"dispatch delivery: base branch move was not recorded; handing the envelope back",
			"delivery_guid", envelope.SourceEventID)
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

// pullRequestWriter applies just the pull request's writes, not the intake's other routes.
// Reconcile runs the same sequence under the original delivery ID.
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

// apply processes one `kind:"pr"` envelope. Every action — opened,
// synchronize, reopened, edited and closed — records the pull request's head first
// (recordPullRequestHead, pull_request_heads.go), for any author and any repository, since a
// check result is measured against that head. A `synchronize` also records the head its push
// replaced, and a `reopened` starts a new open lifetime of the pull request (envelopeHeadMove).
// A head write that fails is handed back (ErrHeadNotStored). When the cap is reached, a
// merge or reopen is saved for reconcile. The head write claims the original delivery in
// its transaction (effectPullRequestHead), so a retry can finish a rolled-back write but
// does not repeat a committed one. This applies to attribution reads of Postgres too.
// One other failure of it is logged here and the merge handling goes on from it: a repository
// name that is not `owner/repo` is malformed in the envelope itself, so the same envelope
// delivered again fails on the same name. A read of GitHub the App refused, a rate limit
// included, is no failure of this write at all: the row is written from the envelope alone,
// incomplete and unstamped, and the reconcile's own pass reads it again.
// The head write reads no setting, so it runs with no settings saved (settings nil) as well.
//
// A `closed` envelope then keeps the CI runs of the pull request's final head, where the head row
// holds the pull request merged at the envelope's head (keepMergedHeadCI): the listener's record of
// a head leaves its bucket a week after its last write. The keep runs after the head write has
// committed and after a merge's timeline row, in a transaction of its own, and it keeps with no
// settings saved as well. It claims no effect of the delivery: it folds the record into what is kept
// (RecordMergedHeadCI), so a redelivery writes nothing kept already. A failure to keep them is
// errMergedHeadCINotKept. Retrying goes straight to the keep when the head write has
// already claimed the delivery. A merge's delivery row is stored even when the head write or
// the keep fails, and the error joins theirs, so the saved delivery stays until both are made.
//
// An `edited` envelope of a merged pull request first marks the attribution inputs of its
// delivery rows stale, every spelling of its repository (ForgetAttributionInputs), so the backfill reads the edited text from
// GitHub, as the head write reads it from the envelope; a failure of that write returns before
// the head write and is handed back with it. Only a merge (action "closed", merged "true") does
// anything else for the delivery timeline, and only by the settings; its author and
// excluded-repository checks run on the envelope's own fields, so a merge by anyone outside the
// population costs no GitHub call of its own. It reports whether it stored the pull request's
// delivery row: a head write is not one, and neither is a row it deleted or a pull request
// outside the population, so neither ships with anything.
//
// The forget and the merge key the delivery row by the envelope's own `repo`, as the head write
// keys the head row.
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
	// A merge's own row does not wait on the head write or the CI keep: both are retried from the
	// saved delivery, and a merge held back by them would be lost when its saved delivery expires.
	storesMerge := merge && settings != nil
	// The commit messages the head write read, when it needed them, so the merge below pages
	// the same commits once rather than twice.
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
	// The timeline row goes before the CI keep, whose read of the listener's record can take the
	// whole of a replay's deadline. Its writes are upserts, so a redo writes it again.
	var wrote bool
	var timelineErr error
	if storesMerge {
		var err error
		wrote, err = w.attributor.storeMergedDelivery(ctx, w.clock, w.pool, w.github, *settings, payload, number, messages)
		timelineErr = deployTimelineRetry(err, repoFull, *settings)
	}
	// The keep reads the head row the head write stores, so it waits for that write.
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

// completePullRequest finishes writing one merged pull request's complete row -- session
// trailers, attribution inputs with the head repository, its issue (storeCompletedPullRequest:
// the head row's whatever write left it, else its owner row's), and the upsert -- once its GitHub
// facts (FetchPullRequest's answer) are in hand. The shared tail both intake's live
// handlePullRequestEnvelope and reconcile's completePartialPullRequest call, so "a live webhook
// completes a PR" and "reconcile completes a partial row" write through the exact same last
// steps, never two copies that can drift from each other. A commit fetch that fails, for any
// reason, returns its error without writing anything: completing the row from what was read
// would record its sessions and commit-message keys short for good. The caller retries.
//
// read is the pull request's commit messages when the caller has already paged them — intake's
// head write does where no source above commit trailers names an issue — and nil when it has
// not. A non-nil read spares this the same paginated call a second time. Its commit pages wait
// between their tries on waits, the caller's clock (readGitHubPage).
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

// storeWorkflowDelivery stores the run a `kind:"workflow"` envelope names, as kind, and its jobs
// once GitHub reports the run concluded; FetchWorkflowRun supplies the facts. The caller has
// matched the envelope's repository to the deploy repository's setting, and the run is stored
// under the setting: the settings hold the name in lower case (refs.ParseGitHubRepo), the key the
// measures read, while GitHub's payload spells it as the repository does.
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
		// The run read can lag a delivery. Do not claim its write on an earlier attempt or an
		// in-progress copy of the completed attempt: the same delivery must be able to finish it.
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
	fetchedJobs, err := ListWorkflowRunJobs(ctx, clock, github, owner, repo, runID)
	if err != nil {
		return true, fmt.Errorf("fetch jobs of run %d: %w", runID, err)
	}
	jobs := RunJobs(repoFull, runID, fetchedJobs, settings.Production())
	return true, UpsertRunJobs(ctx, pool, repoFull, runID, fetched.RunAttempt, jobs, JobsComplete(jobs))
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

// CommitMessageReads is one results read's memo of the commit-message reads its attributions make
// (attributeHead): what each read of a pull request's commits answered, its messages or its error,
// by the repository, lowercased, and the pull request's number. Two commits of one read
// whose pull requests GitHub names as the same pull request attribute it twice, and the second
// attribution takes the first's answer, whether it read the messages or failed, rather than paging
// the pull request's commits again: one read fetches each key from GitHub once. A results read
// attributes side by side in its speculative reads (api/results_comparison.go,
// comparisonReader.prefetchCommitPulls), so a caller of a key whose read is under way waits for
// that read's answer, and its merge-time refresh reads through the same memo (api/results_merge.go,
// refreshMerge; Attributor.RefreshPullRequestHead, Attributor.ReadPullRequestHead). The reader
// makes one and drops it with its request, so no answer reaches another request (ReadCommitPulls).
// Nil holds nothing and reads every time, which every other caller of the attribution passes: the
// record-time read-through, the reconcile and the intakes, but for an `edited` envelope that an
// intake's memo of its last commit read answers (headCommitMessages.commitReads).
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
