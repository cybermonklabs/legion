// Intake (LEGION-567): a Dispatch server consumer of the GitHub events Envoy already relays over
// NATS (githubIntakeSubjects, including merge_conflict from Event Streams), for live updates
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
// expires. A failed GitHub authority transaction is handed back while the envelope's age, the time
// since the stream stored it, is below envelopeParkAge (errGitHubAuthorityNotApplied); the first
// failed delivery at or past that age keeps the envelope in delivery_owed_envelopes, where the
// reconcile applies it, and has it acknowledged (githubAuthorityHandBack). The intake also hands a
// push of a branch to the architecture importer (PushImports), which marks each component source
// on the branch for the importer's next pass in the transaction in which the intake claims the
// push's delivery, and whose import starts only once that transaction commits; that pass otherwise
// leaves a source unread for an hour, and one whose notes its last sync refused unread until a
// push marks it, so a hand-off the intake did not see commit is handed back as well, under the
// head write's bound (errPushNotHandedOver). A push whose delivery was handed over before is not
// handed over again (handlePushEnvelope).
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

	"github.com/jackc/pgx/v5"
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

// IntakeCaller is the caller kind of every call to GitHub the two intakes make for a webhook
// event (githubrate.WithCaller), which the rate reading counts the process's own calls by: the
// GitHub intake's handler (Intake.deliver) and the job intake's reads (JobIntake.Run).
const IntakeCaller = "webhook_intake"

// Intake handles the GitHub App's PR, workflow-run and branch-push envelopes. intakeKey decides
// before decoding which subjects it wants: notifications.github.<owner>.<repo>.pr.<n>,
// .pr.<n>.checks, .workflow.<file>.<action>, .push.branch.<branch> and a GitHub authority event's
// subject (contracts.IsGitHubAuthorityKind) of every repository; .pr.<n>.review and
// .stream.<n>.merge_conflict of a repository in the merge window alone; and .merge_group of one in
// the window or in DISPATCH_MERGE_GROUP_CANCELS. Other subjects, including jobs and tag pushes,
// are acknowledged without decode. The intake drops a renamed repository's duplicate envelope
// if its subject and payload name different repositories.
//
// A PR runs under its subject's repository and number; a branch push runs under its subject's
// repository; a workflow run uses its payload's repo and run_id. A key runs in delivery order
// so an older GitHub read cannot overwrite a newer one. Other keys run concurrently within
// intakeMaxAckPending. Branch pushes hand matching enabled sources to architecture.Importer.Pushed,
// in one transaction with the claim of the push's delivery and the lost-close check's write,
// without changing last_event_at or writing issue.deployed. A hand-off the intake did not see
// commit (errPushNotHandedOver) started no import; it is handed back for redelivery, logged at
// WARN, until the deliveries allowed are spent (headWriteMaxDeliveries); then it is logged at ERROR
// and acknowledged, and architecture.Run's pass reads a source whose latest sync succeeded once
// that sync is older than architecture's syncCover; a source whose latest sync refused its notes
// stays as it is until its next push or a person's sync. A delivery of a push that was handed over
// before is logged at INFO and handed over no more (effectPushHandOff).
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
	ciResults         *CIResults
	records           heldRecordWatch
	openHeads         openHeadMarks
	mergedHeadRecords CIRecords
	projections       *ProjectionTimer
	heldDurable
}

func newIntake(tuning *intakeTuning, natsClient *bus.Client, pool *store.Pool, leases DurableLeases, github *githubapp.Client, broker *events.Broker, settings *SettingsCache, attributor *Attributor) *Intake {
	in := &Intake{pool: pool, github: github, events: broker, settings: settings, attributor: attributor, ciResults: NewCIResults(pool, github)}
	in.ciResults.clock = tuning.clock
	in.heldDurable = newHeldDurable(tuning, natsClient, leases, deliveryConsumerConfig, func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
		return intakeKey(msg, in.windowRepos, in.cancels)
	}, in.deliver)
	in.fencedHold = true
	in.records.watch = &recordWatch{nats: natsClient, pool: pool, tuning: tuning}
	in.mergedHeadRecords = newMergedHeadRecords(natsClient, tuning.mergedHeadClock)
	in.heldDurable.fallback = deliveryFallbackConfig
	in.openHeads = openHeadMarks{pool: pool, log: tuning.log.With("name", bus.DispatchDeliveryDurable), intake: "dispatch delivery"}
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

// PushImports is what the intake hands a push of a branch to: the architecture importer
// (architecture.Importer.Pushed), which imports every enabled component source on that repository
// and branch. repo is the push's payload's, `owner/name` in GitHub's case, and branch is the ref
// without `refs/heads/`. The delivery package declares it rather than importing the importer, so
// that it depends on no architecture package.
//
// Pushed runs on the push's key's goroutine (intakeKey) under the message's deadline, inside tx,
// the transaction in which the intake also claims the push's delivery and writes its lost-close
// check (handlePushEnvelope). It marks each source of the push for the importer's next pass in tx,
// and writes through nothing but tx: the intake holds tx's connection while Pushed runs. It
// answers start, which begins the import of the marked sources; a nil start begins nothing. The
// intake runs start only once tx has committed, so no import starts for a hand-off that did not
// commit, and a push the intake acknowledges is imported by the importer's pass even when the
// process stops before start runs. The message holds one of the intake's in-flight slots
// (intakeMaxAckPending) until its handler returns, so start returns without waiting for the
// import. A failure Pushed answers is errPushNotHandedOver's: the intake rolls tx back, and
// deliver hands the message back for redelivery, as it does one whose head row was not stored.
type PushImports interface {
	Pushed(ctx context.Context, tx pgx.Tx, repo, branch string) (start func(), err error)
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
// take-over starts and which stops with the hold or with ctx, and the marking each take-over starts
// (openHeadMarks); Run returns once both have stopped, so the caller's stop closes neither the
// client nor the pool under them.
func (in *Intake) Run(ctx context.Context) {
	if hook := in.tuning.awaitingSettings.Load(); hook != nil {
		(*hook)()
	}
	select {
	case <-in.settings.Read():
	case <-ctx.Done():
		return
	}
	in.bound = func() {
		in.openHeads.start(ctx, in.hold)
		in.records.start(ctx, in.hold)
	}
	in.run(ctx)
	in.openHeads.running.Wait()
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
	ctx = withWebhookEvent(ctx, kind)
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
		if !in.leftToReconcile(ctx, kind) {
			var wrote bool
			wrote, err = handle(ctx, settings, payload)
			if wrote {
				in.recordDeployed(ctx, *settings)
			}
		}
		handled = settings != nil
	}
	if fencedOut(ctx) {
		return handled, err
	}
	windowErr := in.applyWindow(ctx, envelope, payload, fields)
	switch {
	case fencedOut(ctx):
	case kind == "merge_group" && len(in.cancels) != 0:
		err = errors.Join(err, in.recordMergeGroupCancel(ctx, envelope, payload))
	case kind == "workflow" && len(in.cancels) != 0:
		in.recordMergeGroupCancelRun(ctx, payload)
	}
	return handled, errors.Join(err, windowErr)
}

// leftToReconcile is whether the intake left the delivery in ctx to the reconcile before: a row
// of delivery_owed_envelopes holds its GUID (handBackOrOweDelivery saved it, and acknowledged
// the envelope). The reconcile applies that envelope (Reconcile.replayOwedDeliveries) and deletes
// the row, so a later delivery of it (a take-over's replay of the stream, or GitHub's redelivery)
// reads nothing from GitHub: its pull request or workflow handling is skipped, and the window
// and merge-group parts, which read their own receipts, still run. A read of the row that fails
// or does not answer within owedReadWithin answers false, and the delivery is handled as new.
func (in *Intake) leftToReconcile(ctx context.Context, kind string) bool {
	guid := deliveryIDOf(ctx)
	if guid == "" {
		return false
	}
	read, cancel := context.WithTimeout(ctx, owedReadWithin(in.tuning.messageTimeout))
	_, owed, err := owedSince(read, in.pool, guid)
	cancel()
	if err != nil {
		in.tuning.log.Warn("dispatch delivery: could not read whether the delivery was left to the reconcile; it is handled as new",
			"delivery_guid", guid, "kind", kind, "error", err)
		return false
	}
	if owed {
		in.tuning.log.Info("dispatch delivery: the delivery was left to the reconcile before; it reads nothing from GitHub again",
			"delivery_guid", guid, "kind", kind)
	}
	return owed
}

// handlePushEnvelope hands a push of a branch over once per GitHub delivery, in one transaction it
// begins through the intake's fence (beginWindowWrite), so a former holder of the durable writes
// none of it: the claim of the delivery's effectPushHandOff, the lost-close check's write
// (Attributor.LeaveClosedHeadsUnread) and the importer's mark of the branch's sources
// (PushImports.Pushed). It starts the import Pushed answers only once that transaction has
// committed, and returns only then, so deliver acknowledges a push only after its claim and its
// marks are stored. A delivery whose claim a delivery before committed (a NATS replay from an
// older position, or GitHub's redelivery) is logged and left: handing it over again would read
// every source of the branch from GitHub again for no new commit. A failure of a write answers
// errPushNotHandedOver with nothing committed and no import started, and deliver hands the
// envelope back. A failure of the commit answers errPushNotHandedOver too and starts no import,
// though PostgreSQL may have committed before its reply was lost. That case is safe: the
// redelivery finds the claim stored and starts no import, and the importer's periodic pass takes
// the source the commit marked due. Past the deliveries allowed (headWriteMaxDeliveries) deliver
// acknowledges the push at ERROR, unclaimed and with nothing marked unless such a commit landed, a
// limit. A push with no delivery id claims nothing and is handed over each time it comes.
//
// A process that stops after the commit and before the import runs, and an import that fails,
// leave the sources marked: the importer's five-minute pass reads a source whose mark no import
// covered, and a replay of the delivery finds the claim and starts nothing. An import that records
// a refusal of a source's notes clears the mark, as one that succeeds does, so the pass leaves
// that source until its next push or a person's sync, a limit.
func (in *Intake) handlePushEnvelope(ctx context.Context, payload map[string]string) error {
	branch, isBranch := strings.CutPrefix(payload["ref"], "refs/heads/")
	if !isBranch {
		return nil
	}
	repo := payload["repo"]
	tx, err := beginWindowWrite(ctx, in.pool)
	if err != nil {
		return fmt.Errorf("%w: begin its transaction: %w", errPushNotHandedOver, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if claimed, err := claimEffect(ctx, tx, effectPushHandOff); err != nil {
		return fmt.Errorf("%w: claim its delivery: %w", errPushNotHandedOver, err)
	} else if !claimed {
		in.tuning.log.Info("dispatch delivery: a push's delivery was applied before",
			"delivery_guid", deliveryIDOf(ctx), "repo", repo, "branch", branch)
		return nil
	}
	left, err := in.attributor.LeaveClosedHeadsUnread(ctx, tx, repo, branch, payload["after"], payload["head_subject"])
	if err != nil {
		return fmt.Errorf("%w: %w", errPushNotHandedOver, err)
	}
	var start func()
	if in.pushes != nil {
		if start, err = in.pushes.Pushed(ctx, tx, repo, branch); err != nil {
			return fmt.Errorf("%w: %w", errPushNotHandedOver, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: commit its hand-off: %w", errPushNotHandedOver, err)
	}
	if left > 0 {
		in.tuning.log.Info("dispatch delivery: a push left open pull request heads unread: their close or merge may not have reached Dispatch",
			"repo", repo, "branch", branch, "heads", left)
	}
	if start != nil {
		start()
	}
	return nil
}

func (in *Intake) recordDeployed(ctx context.Context, settings DeliverySettings) {
	written, err := RecordDeployedEvents(ctx, in.pool, settings, in.events)
	if written > 0 {
		in.tuning.log.Info("dispatch delivery: recorded issue.deployed", "events", written, "by", "intake")
	}
	if fencedOut(ctx) {
		return
	}
	if err != nil {
		in.tuning.log.Error("dispatch delivery: record issue.deployed after an envelope", "error", err)
	}
	if _, err := RecordProductionDeploys(ctx, in.pool, in.events, settings); err != nil && !fencedOut(ctx) {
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

// readCIResultsRun reads the run of a completed CI-results delivery once per delivery. A read
// GitHub answers pending, or that fails, leaves the run to the CI-results repair pass, which reads
// every completed run with no recorded read (CIResultsRepair), and the delivery writes that it
// owes the read (effectResultsReadOwed) before it is acknowledged. A delivery that owes it already
// (a take-over's replay of the stream, or a NATS redelivery) reads nothing from GitHub again: its
// read is the repair's. A run whose read is recorded costs no request (CIResults.Read).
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
	if owed, err := effectClaimed(ctx, in.pool, effectResultsReadOwed); err != nil {
		return true, fmt.Errorf("CI-results run %d attempt %d of %s: read whether its delivery left the read to the repair before: %w", runID, attempt, repository, err)
	} else if owed {
		in.tuning.log.Info("dispatch delivery: a CI-results run's delivery left its read to the CI-results repair before; it reads nothing again",
			"delivery_guid", deliveryIDOf(ctx), "repo", repository, "run_id", runID, "attempt", attempt)
		return true, nil
	}
	read, err := in.ciResults.Read(ctx, projects[0], specresults.RunKey{Repository: repository, RunID: runID, Attempt: attempt})
	switch {
	case err != nil:
		in.oweResultsRead(ctx, repository, runID, attempt)
		return true, err
	case read.Outcome == CIRunPending:
		in.oweResultsRead(ctx, repository, runID, attempt)
		return true, fmt.Errorf("CI-results run %d attempt %d of %s is not completed at GitHub, so its read is pending; the CI reconcile pass reads it once it is", runID, attempt, repository)
	case read.Outcome == specresults.ReadRecorded, read.Outcome == specresults.ReadRefused:
		in.tuning.log.Info("dispatch delivery: read a CI-results run", "repo", repository, "run_id", runID, "attempt", attempt,
			"project", projects[0], "outcome", read.Outcome, "results", read.Results, "code", read.Code)
	}
	return true, nil
}

// oweResultsRead writes that the delivery in ctx left its run's read to the CI-results repair. A
// write that fails is logged, and a later delivery of it reads the run again.
func (in *Intake) oweResultsRead(ctx context.Context, repository string, runID, attempt int64) {
	if err := appliedOnce(ctx, in.pool, effectResultsReadOwed, func(dbWriter) error { return nil }); err != nil {
		in.tuning.log.Warn("dispatch delivery: a CI-results run's read is left to the CI-results repair, but its delivery could not record that; a later delivery of it reads the run again",
			"delivery_guid", deliveryIDOf(ctx), "repo", repository, "run_id", runID, "attempt", attempt, "error", err)
	}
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
	contracts.GithubTopicPrefix+"*.*.stream.*.merge_conflict",
	contracts.GithubTopicPrefix+"*.*."+contracts.GithubReadinessKind)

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

const consumerConfigGeneration = 5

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
	ctx = in.withDeliveryMetadata(ctx, msg)

	envelope := message.envelope
	if envelope == nil {
		decoded, err := decodeEnvelope(msg.Data)
		if err != nil {
			in.tuning.log.Error("dispatch delivery: decode envelope", "subject", msg.Subject, "error", err)
			notStored = in.windowUndecodable(ctx, msg.Subject, nil, err)
			return
		}
		envelope = &decoded
	}
	handled, err := in.route(ctx, in.settings.Load(), envelope)
	if fencedOut(handling) {
		return
	}
	if errors.Is(err, errWindowNotRecorded) {
		notStored = in.windowNotRecorded(withDeliveryID(ctx, envelope.SourceEventID), msg, err)
		if notStored {
			return
		}
	}
	switch {
	case errors.Is(err, errMalformedPayload):
		in.tuning.log.Error("dispatch delivery: decode envelope payload", "subject", msg.Subject, "error", err)
		notStored = in.windowUndecodable(ctx, msg.Subject, envelope, err)
		return
	case errors.Is(err, errTimelineNotStored) ||
		((errors.Is(err, ErrHeadNotStored) || errors.Is(err, errMergedHeadCINotKept)) && needsPullRequestReplay(envelope.Payload)):
		notStored = in.handBackOrOweDelivery(handling, msg, envelope, err)
		return
	case errors.Is(err, ErrHeadNotStored):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a pull request's head row could not be stored in the deliveries allowed; acknowledging the envelope, whose pull request now has no head row until a later `pull_request` event for it, the read-through a recorded result makes, or the merge window reconcile, where it reads the pull request while it is open, writes one",
			headRowHandBackLine)
		return
	case errors.Is(err, errMergeGroupNotRecorded):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a merge group event could not be recorded for the merge-group cancel in the deliveries allowed; acknowledging the envelope, whose group the cancel does not act on",
			"dispatch delivery: a merge group event was not recorded for the merge-group cancel; handing the envelope back",
			"delivery_guid", envelope.SourceEventID)
		return
	case errors.Is(err, errGitHubAuthorityNotApplied):
		notStored = in.githubAuthorityHandBack(ctx, msg, envelope, err)
		return
	case errors.Is(err, errCheckStatesNotMarked):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a settlement of a pull request's checks could not mark its issues in the deliveries allowed; acknowledging the envelope, whose issues' check states wait for their next mark",
			"dispatch delivery: a settlement of a pull request's checks marked no issue; handing the envelope back")
		return
	case errors.Is(err, errPushNotHandedOver):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a push of a branch could not be handed to the architecture importer in the deliveries allowed; acknowledging the envelope, whose sources it did not mark unless a commit whose reply was lost landed: the importer's pass reads each once an hour has passed since its last successful sync, and one whose last sync refused its notes at its next push or a person's sync",
			"dispatch delivery: a push of a branch was not handed to the architecture importer; handing the envelope back")
		return
	case errors.Is(err, errMergedHeadCINotKept):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: the CI runs of a merged pull request's final head could not be kept in the deliveries allowed; acknowledging the envelope",
			mergedHeadHandBackLine)
		return
	case errors.Is(err, errWindowNotRecorded):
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

// githubAuthorityHandBack hands back a GitHub authority event whose transaction failed while the
// envelope's age, the time since the stream stored it, is below envelopeParkAge (pastParkAge). The
// first failed delivery at or past that age parks the envelope in delivery_owed_envelopes, where
// the reconcile applies it through the same transaction (replayOwedDelivery), so a revocation still
// takes effect once Postgres takes it, and has the envelope acknowledged, so the durable's ack
// floor does not wait on it. An envelope it could not park is handed back again: acknowledging it
// would lose the authority change it carries. An envelope whose row a delivery before wrote (its
// acknowledgement did not reach the server) is acknowledged again, and neither logged at ERROR nor
// counted a second time.
//
// The age is the stream's, the same on every delivery of the envelope from any consumer, so a
// take-over that creates the consumer again, which counts its deliveries from 1, does not hold the
// park back. The stream stores an envelope after the listener receives it, so a park comes at
// least envelopeParkAge after that receipt, which the cut-off of a parked revocation relies on
// (store.GitHubAuthorityChange.ConnectionsWrittenBy).
//
// envelopeParkAge is when an envelope becomes parkable, not when it is parked. It is parked on the
// first failed delivery at or past that age whose park write succeeds within the delivery's
// budget. That delivery can start later than envelopeParkAge: it waits behind the other handlers
// of its key (keyedRunner) before its budget starts, and the broker brings it headWriteRedeliverAfter
// after the hand-back before it. An acknowledgement or a hand-back that does not reach the server
// adds the consumer's AckWait before the next delivery, which finds the row and acknowledges the
// envelope again. A park write that fails, because Postgres or delivery_owed_envelopes refuses it,
// hands the envelope back as any delivery before the park age does, so the floor waits for as long
// as the refusal lasts, since nothing parks an envelope outside Postgres. The age is the intake's
// clock less the NATS server's (or the listener's, for IssuedAt), so a skew between the two moves
// the park by as much. A delivery whose age is unknown (pastParkAge) never parks, so it holds the
// floor for good, logged at ERROR on each delivery.
//
// ctx is the delivery's own budget (messageTimeout), and the park is written within it. On a
// delivery that can park, the authority transaction spends at most half of that budget
// (Intake.applyGitHubAuthority, which asks the same pastParkAge), so the park keeps the other half
// as far as ctx still has it; every delivery before it gives the transaction the whole budget. The
// parked counter counts new rows in delivery_owed_envelopes, not acknowledgements.
func (in *Intake) githubAuthorityHandBack(ctx context.Context, msg *natsgo.Msg, envelope *contracts.Envelope, cause error) bool {
	delivered, _ := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	age, parkable, err := in.pastParkAge(ctx, envelope)
	if err != nil {
		in.tuning.log.Error("dispatch delivery: neither the stream nor the envelope says when a GitHub authority envelope was received, so it cannot be parked; handing the envelope back",
			"subject", msg.Subject, "delivery_guid", envelope.SourceEventID, "delivery", delivered,
			"redeliver_after", in.tuning.headWriteRedeliverAfter, "error", cause, "age_error", err)
		return true
	}
	if !parkable {
		in.tuning.log.Warn("dispatch delivery: a GitHub authority event was not applied; handing the envelope back",
			"subject", msg.Subject, "delivery_guid", envelope.SourceEventID, "delivery", delivered, "age", age,
			"park_age", in.tuning.envelopeParkAge, "redeliver_after", in.tuning.headWriteRedeliverAfter, "error", cause)
		return true
	}
	if ctx.Err() != nil {
		return true
	}
	fields, _ := readOwedPayload(envelope.Payload)
	saved, err := saveOwedEnvelope(ctx, in.pool, envelope.SourceEventID, msg.Subject, envelope.Payload, cause.Error(), envelopeReceivedAt(envelope))
	if err != nil {
		in.tuning.log.Error("dispatch delivery: a GitHub authority delivery could not be parked past the cap; handing the envelope back, still holding an in-flight slot",
			"subject", msg.Subject, "kind", fields.Kind, "delivery_guid", envelope.SourceEventID, "deliveries", delivered, "age", age,
			"redeliver_after", in.tuning.headWriteRedeliverAfter, "error", cause, "park_error", err)
		return true
	}
	if !saved {
		in.tuning.log.Info("dispatch delivery: a GitHub authority delivery was parked before; acknowledging it again",
			"subject", msg.Subject, "kind", fields.Kind, "delivery_guid", envelope.SourceEventID, "deliveries", delivered, "error", cause)
		return false
	}
	in.tuning.log.Error("dispatch delivery: a GitHub authority delivery was parked past the cap",
		"subject", msg.Subject, "kind", fields.Kind, "delivery_guid", envelope.SourceEventID, "deliveries", delivered, "age", age, "error", cause)
	in.tuning.metrics.parkedEnvelope(fields.Kind)
	return false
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

// envelopeParkAge is the age of an envelope, the time since the stream stored it, from which a
// delivery that fails stops handing the envelope back (pastParkAge): a GitHub authority envelope is
// parked (githubAuthorityHandBack), and an envelope of the merge window that did not decode and
// whose gap was not recorded is acknowledged (windowUndecodable). It is when an envelope becomes
// parkable, not a bound on when it is parked: the first failed delivery at or past it parks. It is
// the time the deliveries allowed take at the defaults, headWriteMaxDeliveries ×
// (intakeMessageTimeout + headWriteRedeliverAfter), but counted from the stream, so it does not
// start again with a consumer created again.
const envelopeParkAge = 35 * time.Minute

var errEnvelopeAgeUnknown = errors.New("neither the message's metadata nor the envelope gives a time it was stored or received")

type storedAtKey struct{}

// withDeliveryMetadata carries what a delivery's metadata gives the handlers: the message's stream
// sequence (withStreamSeq), the time the stream stored it (withStoredAt), and the webhook timing.
// A delivery whose metadata does not read carries none of them.
func (in *Intake) withDeliveryMetadata(ctx context.Context, msg *natsgo.Msg) context.Context {
	meta, err := msg.Metadata()
	if err != nil {
		return ctx
	}
	return withWebhook(withStoredAt(withStreamSeq(ctx, meta.Sequence.Stream), meta.Timestamp), timedWebhook{timer: in.projections, stored: meta.Timestamp})
}

// withStoredAt carries the time the stream stored the message being handled (its metadata's
// Timestamp), from which pastParkAge counts the message's age.
func withStoredAt(ctx context.Context, stored time.Time) context.Context {
	return context.WithValue(ctx, storedAtKey{}, stored)
}

// knownTime is whether at is a time a stream or a listener gave: one after the Unix epoch. The
// metadata parser of nats.go reads a timestamp that is not a number as the epoch, with no error.
func knownTime(at time.Time) bool {
	return at.After(time.Unix(0, 0))
}

// pastParkAge is the age of the message being handled, by the intake's clock (intakeTuning.clock),
// and whether that age has reached envelopeParkAge. It is the one rule for whether a delivery that
// fails stops handing its envelope back (githubAuthorityHandBack, windowUndecodable) and for
// whether the authority transaction gets half the delivery's budget (Intake.applyGitHubAuthority).
// The age counts from the time the stream stored the message (withStoredAt). Where ctx carries no
// such time after the epoch (knownTime), because the delivery's metadata did not read, gave a
// timestamp that is not a time, or the call comes from outside a delivery, it counts from the
// listener's receipt of envelope (its IssuedAt, envelopeReceivedAt), which comes before the stream
// stored it, so a park is never sooner than envelopeParkAge after that receipt. With neither,
// because envelope is nil or carries no receipt time too, it returns errEnvelopeAgeUnknown and the
// delivery is not past the park age: a park whose time after the receipt nothing bounds could come
// before the revocation cut-off assumes. That is a named limit, not a case seen: JetStream sets a
// timestamp in the metadata of each message it delivers, and the listener sets each envelope's
// IssuedAt.
func (in *Intake) pastParkAge(ctx context.Context, envelope *contracts.Envelope) (age time.Duration, past bool, err error) {
	since, _ := ctx.Value(storedAtKey{}).(time.Time)
	if !knownTime(since) && envelope != nil {
		since = envelopeReceivedAt(envelope)
	}
	if !knownTime(since) {
		return 0, false, errEnvelopeAgeUnknown
	}
	age = in.tuning.clock.Now().Sub(since)
	return age, age >= in.tuning.envelopeParkAge, nil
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
	marked := time.Now()
	if err := in.pullRequestWriter().keepMergedHeadCI(ctx, repo, number, payload["sha"], mergedHeadSourceSettlement); err != nil {
		return err
	}
	projectionCommitted(ctx, projectionCheckStatesOwed, marked)
	return nil
}

var settledPullRequestOwed = recordedPullRequestOwed("true")

type pullRequestWriter struct {
	pool              *store.Pool
	github            *githubapp.Client
	events            *events.Broker
	attributor        *Attributor
	clock             pageClock
	deadlines         deadlineClock
	log               *slog.Logger
	mergedHeadRecords CIRecords
}

// deadlineClock is the clock a writer's contexts end by, which bounds its commit read
// (pullRequestWriter.boundCommitRead).
type deadlineClock interface {
	Now() time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

func (in *Intake) pullRequestWriter() pullRequestWriter {
	return pullRequestWriter{
		pool: in.pool, github: in.github, events: in.events, attributor: in.attributor,
		clock: in.clock, deadlines: in.clock, log: in.tuning.log, mergedHeadRecords: in.mergedHeadRecords,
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
		if fencedOut(ctx) {
			return false, headErr
		}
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

// storeMergedDelivery completes the row of a merged pull request in the population from GitHub:
// the pull request, its first commit and its commit messages. Every outcome of those reads that
// handles the delivery claims effectPullRequest for it: the row's write, the delete of a pull
// request outside the population, and a merge its head's later reopen supersedes. So a delivery
// handled before (a take-over's replay of the stream, or a NATS redelivery) reads nothing from
// GitHub again; one whose reads or write failed claimed nothing, and its redelivery reads them.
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
	if handled, err := effectClaimed(ctx, pool, effectPullRequest); err != nil {
		return false, fmt.Errorf("read whether the merged delivery of %s#%d was handled before: %w", repoFull, number, err)
	} else if handled {
		return false, nil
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
		return false, appliedOnce(ctx, pool, effectPullRequest, func(q dbWriter) error {
			return deletePullRequest(ctx, q, repoFull, number)
		})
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

// storeWorkflowDelivery verifies a deploy or pull-request-checks workflow delivery's run against
// GitHub and stores it, with its jobs once GitHub answers it completed. A delivery handled before
// (a take-over's replay of the stream, or a redelivery) reads nothing from GitHub when main's read
// of it could write nothing, whatever GitHub answers (workflowDeliveryHandled), and answers wrote,
// as its first handling did, so a deploy's completion is still recorded from the store. A delivery
// that wrote the run's row and no jobs, of a run whose stored jobs are final, reads the run once:
// it is handled unless GitHub answers a later attempt than the stored one, which it then handles
// as main does (UpsertRunJobs refuses that attempt's listing under the stored attempt with the
// retryable ErrRunAttemptMoved, so the delivery stays owed until the store holds that attempt).
// Any other delivery reads the run, and its jobs once GitHub answers it completed, as main's does.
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
	eventAttempt, _ := strconv.Atoi(payload["run_attempt"])
	handled, finalAttempt, err := workflowDeliveryHandled(ctx, pool, repoFull, runID, eventAttempt)
	if err != nil {
		return false, fmt.Errorf("read whether the delivery of run %d was handled before: %w", runID, err)
	}
	if handled {
		return true, nil
	}

	fetched, err := FetchWorkflowRun(ctx, clock, github, owner, repo, runID)
	if err != nil {
		return false, fmt.Errorf("verify run %d against GitHub: %w", runID, err)
	}
	if finalAttempt > 0 && (fetched.RunAttempt == nil || *fetched.RunAttempt <= finalAttempt) {
		return true, nil
	}

	if kind == DeliveryRunKindDeploy && payload["action"] == "completed" {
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
	if superseded, err := runSuperseded(ctx, pool, repoFull, runID, fetched.RunAttempt); err != nil || superseded {
		return true, err
	}
	fetchedJobs, whole, err := ListWorkflowRunJobs(ctx, clock, github, owner, repo, runID)
	if err != nil {
		return true, fmt.Errorf("fetch jobs of run %d: %w", runID, err)
	}
	jobs := RunJobs(repoFull, runID, fetchedJobs, settings.Production())
	return true, UpsertRunJobs(ctx, pool, repoFull, runID, fetched.RunAttempt, jobs, listedAfterEnd(fetched.RunAttempt, whole))
}

// workflowDeliveryHandled is whether a read of run runID of repo for the workflow delivery in ctx,
// of eventAttempt, can write nothing, whatever GitHub answers, and, when the answer decides it,
// the stored attempt whose final jobs a read of GitHub's same or older attempt cannot change
// (finalAttempt > 0). Only a delivery that wrote the run's row before can be handled: it claimed
// effectRun (every release claims it with the row), so UpsertRun writes no row for it, and main's
// read of it can write only the run's jobs. A delivery that wrote no row (its read failed, or
// GitHub answered the run unfinished) reads the run, as main's does: GitHub may answer a later
// attempt that Dispatch never heard of, and UpsertRun writes it.
//
// A delivery that wrote the row is handled when it can write no jobs: it wrote them
// (effectRunJobs), or the store holds no row of the run to write them against. When the store
// holds final jobs for its attempt or a later one (trackedRun.finalFor), the delivery reads the
// run: main writes a listing only under the attempt the store holds (UpsertRunJobs), so a listing
// of that attempt, completed, holds the jobs its final proof holds, and the delivery is handled.
// A later attempt GitHub re-ran is refused (ErrRunAttemptMoved), an error the intake retries, and
// main's retry writes that attempt's jobs once its own delivery stored its row, even when that
// delivery's jobs listing failed; so that delivery is handled as main's.
//
// A delivery that wrote the row and no jobs is not handled otherwise. A deploy run's jobs record
// its production deploy whatever its row holds (productionDeployCandidatesQuery). A
// pull-request-checks run's jobs are read once its row is completed (measures.PRChecksDay,
// measures.FailingJobs, pipelineNextExpiry), and the checks reconcile that completes the row marks
// its jobs unfetchable on a 404 only while none are stored (MarkRunJobsUnfetchable). So when GitHub
// lost the run's completed delivery, the repeat of a delivery that wrote no jobs is what writes
// them, at one read of the run and, once GitHub answers it completed, of its jobs, as main's repeat
// does. A delivery with no delivery id was never recorded as handled.
func workflowDeliveryHandled(ctx context.Context, pool *store.Pool, repo string, runID int64, eventAttempt int) (handled bool, finalAttempt int, err error) {
	delivery := deliveryIDOf(ctx)
	if delivery == "" {
		return false, 0, nil
	}
	var wrote, jobs bool
	if err := pool.QueryRow(ctx, `select
			exists (select 1 from applied_deliveries where delivery_id = $1 and effect = $2),
			exists (select 1 from applied_deliveries where delivery_id = $1 and effect = $3)`,
		delivery, effectRun, effectRunJobs).Scan(&wrote, &jobs); err != nil {
		return false, 0, err
	}
	if !wrote || jobs {
		return wrote, 0, nil
	}
	stored, err := storedRunJobs(ctx, pool, repo, runID)
	if err != nil {
		return false, 0, fmt.Errorf("read what the store holds of run %d: %w", runID, err)
	}
	if !stored.tracked {
		return true, 0, nil
	}
	if stored.finalFor(eventAttempt) {
		return false, stored.attempt, nil
	}
	return false, 0, nil
}

const maxCommitPages = 5

const commitPageLimit = 16 << 20

func fetchCommitMessages(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) ([]string, error) {
	token := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	list, err := fetchCommitList(ctx, waits, client, token, owner, repo, number)
	return list.Messages, err
}

func fetchCommitList(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) (githubapp.CommitList, error) {
	return client.PullRequestCommits(ctx, owner, repo, number, maxCommitPages, commitPageLimit, token, pageRetry(waits))
}

// commitHead is the head a commit read is filed under: its commit, its base branch, whether the
// pull request is merged, and where the base came from. A commit list names no base, so a head
// whose base came from neither GitHub's answer of the same read (baseRead) nor the event that
// carries it (baseEvent) files no keys at all.
type commitHead struct {
	sha, base string
	merged    bool
	baseRead  bool
	baseEvent bool
}

var errCommitsOfNoHead = errors.New("the commit list names no head to file it under")

// proves reports whether list, GitHub's list of a pull request's commits (PullRequestCommits), is
// the list of the commits at: a merged pull request's list is its final head's, since GitHub moves
// no merged head, and any other list is at's only when all its commits came from the first page
// and its last commit is at's commit. Nonempty later pages may join commits GitHub answered at
// different heads; empty continuation probes cannot. A list that names no last commit, one of
// no commits included, names no head: GitHub answers the commits of the head the pull request
// stands at when it reads them, which a head or base move can change under the read. Where the
// list proves nothing, the head's own commits are read through GitHub's comparison of the base
// and the head (readAt), which names both.
//
// The list names no base either. The reconcile's refresh and the results read-through take the
// base from GitHub's answer of the same read (baseRead, payloadCommitHead), so their pair is one
// read's and their keys are filed under it. An intake takes the base from its envelope
// (baseEvent): GitHub may have retargeted the pull request between the event and this read, so
// the list can be of another base. It decides that event's own issue, as every read before the
// stored keys did, and the write files no keys from it (readCommitKeys), so no later event is
// attributed from a pair no read named.
func (at commitHead) proves(list githubapp.CommitList) bool {
	return at.merged || at.sha != "" && (at.baseRead || at.baseEvent) &&
		list.FirstPageOnly && list.Last == at.sha
}

// CommitMessageReads is a memo of the commit-message reads attributions make (attributeHead):
// what each read of a pull request's commit list answered, its commits or its error, by the
// repository, lowercased, and the pull request's number. Two commits of one results read
// whose pull requests GitHub names as the same pull request attribute it twice, and the second
// attribution takes the first's answer, whether it read the list or failed, rather than paging
// the pull request's commits again: one read fetches each key from GitHub once. A results read
// attributes side by side in its speculative reads (api/results_comparison.go,
// comparisonReader.prefetchCommitPulls), so a caller of a key whose read is under way waits for
// that read's answer, and its merge-time refresh reads through the same memo (api/results_merge.go,
// refreshMerge; Attributor.RefreshPullRequestHead, Attributor.ReadPullRequestHead). The reader
// makes one and drops it with its request, so no answer reaches another request (ReadCommitPulls).
// Nil holds nothing and reads every time, which every other caller of the attribution passes: the
// record-time read-through, the reconcile and the intakes. An intake reads no commit list for a
// head and base whose commits' keys a write stored (storedCommitKeys).
//
// Each attribution files the messages only under the head the list proves (commitHead.proves);
// where the list proves another head or none, readAt reads the head's own commits through GitHub's
// comparison of its base and its commit (CompareCommits), which the memo holds under that pair, so
// two pull requests of one read whose commits are of one head and base compare once.
type CommitMessageReads struct {
	mu       sync.Mutex
	reads    map[pullRequestKey]*commitMessageRead
	compares map[comparedCommits]*commitMessageRead
}

type comparedCommits struct {
	repo       string
	base, head string
}

type commitMessageRead struct {
	done chan struct{}
	list githubapp.CommitList
	err  error
}

func (m *CommitMessageReads) read(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) (githubapp.CommitList, error) {
	if m == nil {
		return fetchCommitList(ctx, waits, client, token, owner, repo, number)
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
			return githubapp.CommitList{}, ctx.Err()
		}
	} else {
		held.list, held.err = fetchCommitList(ctx, waits, client, token, owner, repo, number)
		close(held.done)
	}
	list := held.list
	list.Messages = slices.Clip(list.Messages)
	return list, held.err
}

func (m *CommitMessageReads) readAt(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int, at commitHead) ([]string, error) {
	list, err := m.read(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		return nil, err
	}
	if at.proves(list) {
		return list.Messages, nil
	}
	if at.sha == "" || at.base == "" {
		return nil, errCommitsOfNoHead
	}
	compared, err := m.compare(ctx, waits, client, token, owner, repo, at.base, at.sha)
	if err != nil {
		return nil, err
	}
	return append([]string{}, compared.Messages...), nil
}

func (m *CommitMessageReads) compare(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo, base, head string) (githubapp.CommitList, error) {
	fetch := func() (githubapp.CommitList, error) {
		return client.CompareCommits(ctx, owner, repo, base, head, maxCommitPages, commitPageLimit, token, pageRetry(waits))
	}
	if m == nil {
		return fetch()
	}
	key := comparedCommits{repo: strings.ToLower(owner + "/" + repo), base: base, head: head}
	m.mu.Lock()
	held, found := m.compares[key]
	if !found {
		if m.compares == nil {
			m.compares = map[comparedCommits]*commitMessageRead{}
		}
		held = &commitMessageRead{done: make(chan struct{})}
		m.compares[key] = held
	}
	m.mu.Unlock()
	if found {
		select {
		case <-held.done:
		case <-ctx.Done():
			return githubapp.CommitList{}, ctx.Err()
		}
	} else {
		held.list, held.err = fetch()
		close(held.done)
	}
	list := held.list
	list.Messages = slices.Clip(list.Messages)
	return list, held.err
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
