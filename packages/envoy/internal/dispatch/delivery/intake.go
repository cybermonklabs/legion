// Intake (LEGION-567): a Dispatch server consumer of the GitHub events Envoy already relays over
// NATS (`notifications.github.>`), for live updates between the five-minute reconcile's passes.
// Every write here goes through the same upsert functions reconcile uses (store.go), so a NATS
// redelivery or a reconcile re-reading the same fact does not duplicate its effects.
// Once the listener has accepted a delivery, an unfinished read of a merged pull request
// or workflow run must be recorded in delivery_reads_owed before acknowledging it.
// Reconcile.repairOwedReads retries those reads. If the database is unavailable, NATS
// redelivers the message instead. Unstored head rows, merge groups and architecture
// pushes use bounded redelivery (Intake.deliver).
package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ompSessionTrailer matches a commit message's `Omp-Session: <id>` trailer line (the same shape
// LEGION-294's own collector reads).
var ompSessionTrailer = regexp.MustCompile(`(?m)^Omp-Session:\s*(\S+)\s*$`)

// issueKeyCandidate matches a bare Dispatch issue key mention (e.g. ACME-1072), the same shape
// this codebase's own issueKeyPattern uses elsewhere (packages/envoy/internal/dispatch/api/server.go,
// packages/envoy/internal/dispatch/text/refs.go) -- duplicated here rather than imported because
// both are unexported in their own packages and this package does not depend on either.
var issueKeyCandidate = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\b`)

// intakeCaller is the caller kind of every call to GitHub the intakes make for a webhook event
// (githubrate.WithCaller), which the rate reading counts the process's own calls by: the GitHub
// intake's handler (Intake.deliver), the job intake's reads (JobIntake.Run) and the CI intake's
// handler (ciIntake.handle).
const intakeCaller = "webhook_intake"

// Intake wires the NATS consumer to the database, the GitHub App client, the event broker the
// issue.deployed events go through (RecordDeployedEvents) and the importer a push of a branch is
// handed to (PushImports). StartIntakes builds it, and only with the App configured.
type Intake struct {
	pool   *store.Pool
	github *githubapp.Client
	events *events.Broker
	// windowRepos is the merge window's repositories, whose envelopes route also records for the
	// window (recordWindowFields); StartIntakes sets it, and empty records none.
	windowRepos []string
	// cancels is the merge-group cancel's entries (DISPATCH_MERGE_GROUP_CANCELS), whose
	// repositories' merge group events route records for the cancel (recordMergeGroupCancel);
	// StartIntakes sets it, and empty records none.
	cancels []cancel.Entry
	// pushes is what a push of a branch is handed to (handlePushEnvelope): the architecture
	// importer in the server, which StartIntakes sets. nil hands pushes nowhere. A field, and not
	// a parameter of newIntake, so a test that needs pushes sets it on the intake it builds.
	pushes PushImports
	// settings is the delivery settings every message is routed by, shared with the job intake or
	// the CI intake (StartIntakes).
	settings *SettingsCache
	// ciEvents is set where the CI intake runs beside this one (WithCIEvents), which stores the
	// deploy repository's deploy and PR-checks runs from the CI lane's deliveries of them, so route
	// reads none of those runs and owes each one's read to the repair instead
	// (routeWorkflowEnvelope, oweLaneRun). StartIntakes sets it.
	ciEvents bool
	// attributor attributes each pull request an envelope reports and keys its head row.
	attributor *Attributor
	// ciResults is the reader of CI-results runs a completed run of either CI-results workflow is
	// handed to (readCIResultsRun): newIntake builds it on the intake's pool and its App client,
	// and its page reads wait between their tries on the intake's clock (the tuning's), as every
	// reader below an intake does.
	ciResults *CIResults
	// heldDurable is this intake's delivery from bus.DispatchDeliveryDurable under the durable's
	// hold: the subscription, StopDelivering and the take-over.
	heldDurable
}

// newIntake builds an Intake on natsClient, a connected client StartIntakes opens for it alone,
// holding its durable and taking it over under a hold and a lease it takes on leases, routing by
// settings, and attributing each pull request by attributor, timed by tuning (intakeTuning):
// production's values, which StartIntakes passes, or a test's.
func newIntake(tuning *intakeTuning, natsClient *bus.Client, pool *store.Pool, leases DurableLeases, github *githubapp.Client, broker *events.Broker, settings *SettingsCache, attributor *Attributor) *Intake {
	in := &Intake{pool: pool, github: github, events: broker, settings: settings, attributor: attributor, ciResults: NewCIResults(pool, github)}
	in.ciResults.clock = tuning.clock
	// The key reads the window's repositories and the cancel's entries when each message arrives:
	// StartIntakes sets them once the intake is built, before any message can arrive.
	in.heldDurable = newHeldDurable(tuning, natsClient, leases, deliveryConsumerConfig, func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
		return intakeKey(msg, in.windowRepos, in.cancels)
	}, in.deliver)
	return in
}

// PushImports is what the intake hands a push of a branch to: the architecture importer
// (architecture.Importer.Pushed), which records the push on every enabled component source on that
// repository and branch and imports each. repo is the push's payload's, `owner/name` in GitHub's
// case, branch is the ref without `refs/heads/`, and after is the payload's `after`, the commit the
// push left the branch at. The delivery package declares it rather than importing the importer, so
// that it depends on no architecture package.
//
// Pushed runs on the push's key's goroutine (intakeKey) under the message's deadline, and the
// message holds one of the intake's in-flight slots (intakeMaxAckPending) until it returns, so it
// returns without waiting for the import it starts. ctx holds no connection of the pool (deliver),
// so Pushed may write through the pool. A failure it answers is a push it did not record, which
// deliver hands back to be delivered again rather than acknowledge (errPushNotRecorded).
type PushImports interface {
	Pushed(ctx context.Context, repo, branch, after string) error
}

// errPushNotRecorded marks a push of a branch the importer could not record (PushImports), which
// deliver hands back to NATS for redelivery: a source whose push no row records may be one a push's
// earlier import covers, which the importer's five-minute pass then leaves out for up to an hour.
var errPushNotRecorded = errors.New("the push was not recorded on its architecture sources")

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
// The durable carries one filter subject, githubIntakeSubject, which no setting changes, so no
// setting rebinds it. Each message is routed by the settings the cache holds when its handler
// runs, so a settings change -- saved settings, a different deploy repository or workflow path --
// takes effect as soon as the cache has read it, with no restart and no rebind. route does all
// the filtering, from those settings.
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
func (in *Intake) Run(ctx context.Context) {
	if hook := in.tuning.awaitingSettings.Load(); hook != nil {
		(*hook)()
	}
	select {
	case <-in.settings.Read():
	case <-ctx.Done():
		return
	}
	in.run(ctx)
}

// route dispatches one envelope's payload by its kind field: a pull request to
// handlePullRequestEnvelope, a workflow run to routeWorkflowEnvelope, a push to
// handlePushEnvelope, and no other kind to a handler of the delivery timeline. It is the whole
// filter: the durable is handed every GitHub notification on the bus (githubIntakeSubject), CI
// settlements and comments among them, and an envelope with no payload, which a NATS user granted
// the lane can still put there (the listener's publish route refuses GitHub's lane by name). The
// payload is decoded once, into its fields, which the handler and the merge window share. An
// empty payload is discarded before any GitHub call or write; the handlers read only a payload's
// string fields, as the flat string map they take (flatPayload). settings is what the settings
// cache holds when the envelope arrives, nil while no delivery_settings row is saved: a pull
// request is handed to its handler either way, since its head row reads no setting, and so is a
// completed CI-results run of a repository a project defaults to, which the reader of CI-results
// runs reads by no setting; every other workflow run is the delivery timeline's alone, so with no
// settings it is discarded before any GitHub call (routeWorkflowEnvelope). handled reports whether
// the kind is one route hands to a handler of the delivery timeline, whatever that handler then
// decides, so deliver records the event's time for a pull request that was not merged or another
// repository's run as well; with no settings it is false, since the event freshness is a column
// of the delivery_settings row (RecordEventAt). A push is no delivery fact: route hands it to its
// handler and answers it not handled, with the handler's error, so it records no issue.deployed and
// does not move the Delivery page's event freshness. A payload that is not a JSON object, and a
// kind that is not a string, are errMalformedPayload.
//
// Every envelope is then handed to the merge window (recordWindowFields), which records a pull
// request's, a push's, a review's, a checks settlement's and a merge group's facts for its
// repositories (windowRepos), with the approval check of the intake's Attributor
// (WithApprovalCheck), whose run a settlement may ask the window's reconcile to read, and ignores
// every other kind and repository. It comes after the handler, so the head row the window reads
// is this event's. None of its facts is a delivery fact, so a review, a settlement and a merge
// group are answered not handled. A window write that fails is logged and changes neither answer,
// so the envelope's delivery facts and freshness stand and the window's reconcile repairs the
// facts within five minutes.
//
// A merge group of a repository of the merge-group cancel's (cancels) is then recorded for the
// cancel (recordMergeGroupCancel), under the envelope's dedupe key and delivery GUID, which is why
// route takes the envelope and not its payload alone. That record is no delivery fact either, and
// a record that fails is route's error, errMergeGroupNotRecorded, which deliver hands back. A
// workflow run of such a repository is offered to the cancel as a hint of its asking run
// (recordMergeGroupRunHint), after the run's own handler; a hint that fails changes neither
// answer, since the cancel lists the asking run where it has none.
//
// route handles the envelope as the GitHub delivery it carries, its SourceEventID
// (withDeliveryID). Only the writes made through appliedOnce or claimEffect are written once for
// that delivery, however often NATS or the redelivery sweep hands the envelope back. The
// merge-group cancel's record is not one of them: it dedupes by the envelope's own dedupe key
// (cancel.RecordEvent), and a repeated delivery deliberately opens again an event decided failed
// or handed_off.
//
// An envelope whose handler stored a fact the issue.deployed rule reads (a pull request's row, a
// run, its jobs) ends with recordDeployed, whether or not the handler then failed: a run written
// before its jobs fetch failed may still be the run that shipped a pull request stored earlier.
// A handler stores such a fact only by the settings, so one that reports it wrote had settings.
func (in *Intake) route(ctx context.Context, settings *DeliverySettings, envelope *contracts.Envelope) (handled bool, err error) {
	ctx = withDeliveryID(ctx, envelope.SourceEventID)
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
	case "review", "checks", "merge_group":
	default:
		return false, nil
	}
	if handle != nil {
		var wrote bool
		wrote, err = handle(ctx, settings, payload)
		if wrote {
			recordDeployed(ctx, in.pool, in.events, in.tuning.log, *settings)
		}
		handled = settings != nil
	}
	if len(in.windowRepos) != 0 {
		if _, windowErr := recordWindowFields(ctx, in.pool, in.windowRepos, in.attributor.approvalCheck, payload, fields); windowErr != nil {
			in.tuning.log.Error("dispatch delivery: record the merge window's facts; the window's reconcile repairs them",
				"kind", kind, "error", windowErr)
		}
	}
	if kind == "merge_group" && len(in.cancels) != 0 {
		err = in.recordMergeGroupCancel(ctx, envelope, payload)
	}
	if kind == "workflow" && len(in.cancels) != 0 {
		in.recordMergeGroupRunHint(ctx, envelope, payload)
	}
	return handled, err
}

// handlePushEnvelope takes a push of a branch: it leaves unread each open head row whose close or
// merge the push says may never have reached Dispatch (Attributor.LeaveClosedHeadsUnread), and
// hands the push to the importer (PushImports): the payload's repo, its ref without `refs/heads/`
// and its after. A push of any other ref, a tag's above all, is handed nowhere, and the importer
// is skipped where none is wired (in.pushes is nil). It reads no setting and writes nothing of the
// delivery timeline. A failure of the head rows' write is logged and costs the push nothing more:
// the row then waits for the pull request's next event (ListStalePullRequestHeads). The importer's
// failure is errPushNotRecorded, which deliver hands back.
//
// ctx is the message's own context (deliver), which derives from the delivery's handling context,
// made from context.Background (heldDurable.subscribe), and nothing between holds a connection of
// the pool on it, so the importer's write of its sources through the pool is not refused as a
// second connection (store.ErrNestedAcquire).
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
	if err := in.pushes.Pushed(ctx, payload["repo"], branch, payload["after"]); err != nil {
		return fmt.Errorf("%w: %w", errPushNotRecorded, err)
	}
	return nil
}

// recordDeployed writes the issue.deployed of every pull request the delivery just handled may have
// shipped or completed (RecordDeployedEvents), and the production deploys it may have made
// (RecordProductionDeploys), logging to log, the intake's. A failure is logged and does not fail
// the delivery, which is acknowledged as every handled one is: the reconcile records at the end of
// every pass too, so a row this call could not write gets its event within five minutes.
func recordDeployed(ctx context.Context, pool *store.Pool, broker *events.Broker, log *slog.Logger, settings DeliverySettings) {
	written, err := RecordDeployedEvents(ctx, pool, settings, broker)
	if err != nil {
		log.Error("dispatch delivery: record issue.deployed after an envelope", "error", err)
	}
	if written > 0 {
		log.Info("dispatch delivery: recorded issue.deployed", "events", written, "by", "intake")
	}
	if _, err := RecordProductionDeploys(ctx, pool, settings); err != nil {
		log.Error("dispatch delivery: record production deploys after an envelope", "error", err)
	}
}

// routeWorkflowEnvelope hands the reader of CI-results runs (readCIResultsRun), which reads no
// delivery setting, a completed run of either CI-results workflow of a repository a project
// defaults to, and hands every other workflow run to handleWorkflowEnvelope as the run kind its
// file is configured as. The runs the delivery timeline records are the deploy repository's own:
// another repository's run of a file with the same path is not one of them, and routing it would
// fetch a run this slice never stores. A run of a file neither setting names is not fetched
// either, and with no settings (nil) no run is. With the CI intake beside it (ciEvents) none is
// read: the CI intake stores the deploy repository's runs from the CI lane's deliveries of them, so
// a read here would read again what the lane carries, and the envelope owes its run's read to the
// repair instead (oweLaneRun), which reads GitHub only where the lane lost the delivery; route still
// offers the envelope to the merge-group cancel's hint and the merge window. A CI-results run
// writes no fact of the delivery timeline, so it ends with no deployed pass, and so does a pr_checks
// run, since RecordProductionDeploys reads deploy runs alone.
func (in *Intake) routeWorkflowEnvelope(ctx context.Context, settings *DeliverySettings, payload map[string]string) (bool, error) {
	if taken, err := in.readCIResultsRun(ctx, payload); taken {
		return false, err
	}
	if settings == nil || payload["repo"] != settings.DeployRepo {
		return false, nil
	}
	kind, named := settings.runKind(payload["path"])
	if !named {
		return false, nil
	}
	if in.ciEvents {
		return false, in.oweLaneRun(ctx, kind, payload)
	}
	wrote, err := in.handleWorkflowEnvelope(ctx, *settings, kind, payload)
	return wrote && kind == DeliveryRunKindDeploy, err
}

// oweLaneRun owes the read of the run a workflow envelope names, a run of kind, and reads nothing,
// where the CI intake runs beside this one (ciEvents): the CI lane carries the same delivery, which
// the CI intake applies from GitHub's own body. The owe holds what the envelope reported, its
// attempt (runAttemptOf, none for an older listener's envelope), whether it reported that attempt
// completed, and its delivery, under the reason OwedReadLane, due ciLaneReadGrace after the
// intake's present. The repair then settles it with no read where the stored run meets it
// (storedRunMeets), and reads the run from GitHub where the lane lost the delivery. An owe the
// database did not take is the same error a read's owe answers (owedReadNotWritten), which deliver
// hands back.
func (in *Intake) oweLaneRun(ctx context.Context, kind DeliveryRunKind, payload map[string]string) error {
	runID, err := workflowRunID(payload)
	if err != nil {
		return err
	}
	now := in.clock.Now()
	if err := writeOwedRead(ctx, in.pool, owedRead{
		owedReadKey: owedReadKey{repo: payload["repo"], subject: OwedReadRun, number: runID},
		runKind:     kind,
		need:        runObligation{attempt: runAttemptOf(payload), completed: payload["action"] == "completed"},
		reason:      OwedReadLane,
		deliveryID:  deliveryIDOf(ctx),
	}, now, now.Add(ciLaneReadGrace)); err != nil {
		return owedReadNotWritten(err)
	}
	return nil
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
// (`process event`) and acknowledges, as it does a failed read of a deploy run: the CI reconcile
// pass lists every completed run no read is recorded of and reads it. A recorded and a refused read
// are logged at INFO. A run_attempt past the int32 range is malformed: an attempt is a small
// number, spec_check_run_reads keeps it in an integer (int4) column, and the reader converts it to
// int, which is 32 bits wide on a 32-bit platform.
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

// errMalformedPayload is an envelope payload route cannot read: not a JSON object, or a kind that
// is not a string.
var errMalformedPayload = errors.New("malformed envelope payload")

// flatPayload is a pull request's, a workflow run's or a push's string fields as the flat string
// map its handler reads. A field that is not a string is left out: payload members are additive,
// so a newer publisher may add one, and no handler reads it. A handler reads a field left out as
// the empty string, as it reads a field the payload does not carry.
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

// githubIntakeSubject is the durable's one filter subject: every GitHub event Envoy relays. The
// subscription's callback reads each message's subject first (intakeKey) and acknowledges every
// message intakeKey does not want; the handler decides what to do with the rest (route), and
// fetches nothing for the ones this slice does not want.
//
// One subject rather than the set this once carried -- the wildcard pull-request subject
// notifications.github.*.*.pr.* beside one notifications.github.<owner>.<repo>.workflow.<file>.>
// per configured workflow file, through FilterSubjects -- because a nats-server below v2.15 does
// not hand that set's workflow messages over. Measured on 2.10.29, on one stream holding five
// pull-request and twelve workflow-run messages: a durable carrying the set reports all of them in
// NumPending, then delivers the five pull requests and none of the runs, by pull fetch or push
// subscription alike. Each filter alone delivers its own messages, and so do two workflow filters
// together, or a concrete pull-request subject beside the workflow filter; only the wildcard
// pull-request filter beside it withholds the workflow messages, in either order. A withheld
// message is silent -- the consumer reports it pending and never errors -- so this takes the one
// shape that delivers everything and filters in the handler. It also means the filter no longer
// depends on the settings row, so a settings change needs no rebind.
//
// nats-server v2.15.1, the server the Go tests link from the release that requires v2.15.0 or
// later, hands every one of those shapes every message, the whole old set included
// (TestWhichFilterShapeDeliversAWorkflowSubject, which measures the table on the linked server).
// The one subject stays: it is what a hub below v2.15 needs, it costs nothing on one at or above
// it, and the durables this release replaces were created against the older servers.
const githubIntakeSubject = "notifications.github.>"

// intakeMessageTimeout bounds how long one envelope's own handling may take -- its GitHub calls
// (a pull request plus its commit pages, or a workflow run plus its jobs pages, each with this
// package's own bounded page retries) and its Postgres writes. A handler that runs past it is
// cancelled and logged, so one slow envelope does not hold the consumer. A read of a merged pull
// request or of a run that the deadline cut short is owed before the envelope is acknowledged
// (readOwing, whose write runs on a context the deadline does not end), and the reconcile's repair
// reads it. A deadline that falls on a pull request's head write, or on either of the reads
// before it, leaves a head row no pass can offer (ErrHeadNotStored); that envelope is handed back
// instead, for the bounded number of redeliveries deliver allows.
// It is the default of the intake's own messageTimeout (intakeTuning), and runs on the intake's
// clock (heldDurable.clock), as the job intake's read does (JobIntake.fire), so a test moves a fake
// past it rather than waiting it out.
const intakeMessageTimeout = time.Minute

// intakeMaxAckPending bounds how many messages NATS may have outstanding with this consumer at
// once, and so how many handlers run at once: one per key (intakeKey), and every message of a key
// waits for the one before it. All of them can be one key's, so the bound has to be what one
// handler can acknowledge in turn well inside the ack wait (intakeTuning.ackWait); the server's
// own default of 1,000 is far past it, and messages it redelivers under a handler still working
// accumulate in the client's pending buffer until that buffer drops them. It is the default of
// the intake's own maxAckPending (intakeTuning).
const intakeMaxAckPending = 4

// ackWait is how long NATS waits for an acknowledgement before redelivering. Derived from the
// intake's maxAckPending and messageTimeout rather than chosen: when every outstanding message is
// one key's, the last of maxAckPending waits for the ones before it, so the bound is their total
// handling time, plus ackLanding (intakeAckLanding, a minute) for the acknowledgement itself to
// land. A test that shortens any of them on its intakes gets an ack wait derived from what it set.
func (t *intakeTuning) ackWait() time.Duration {
	return time.Duration(t.maxAckPending)*t.messageTimeout + t.ackLanding
}

// intakeAckLanding is the part of the durable's ack wait left for an acknowledgement to land
// once every message outstanding has had its intakeMessageTimeout (ackWait): a minute. It is the
// default of the intake's own ackLanding (intakeTuning).
const intakeAckLanding = time.Minute

// deliveryConsumerConfig is the policy a take-over creates the durable with
// (bus.DispatchDeliveryDurable, one push consumer over githubIntakeSubject), unless the deployed
// durable carries a higher generation (takeOverConfig). The server holds a backlog undelivered
// until a subscriber attaches, so a restart with events waiting loses none of them and none of
// them count against MaxAckPending in the meantime.
//
// It asks for new messages only (DeliverNewPolicy), which a take-over that creates the durable
// with no start recorded turns into an explicit start at the stream's next sequence (takeOver;
// takeOverStart says why the start is explicit): the first bind of a deployment that never had the
// durable must not hand the intake the stream's whole retained history, 72 hours of every GitHub
// event Envoy relays, none of which it ever processed. Its consumer generation, 2, is the job
// durable's too (jobConsumerConfig).
//
// FilterSubject, AckWait and MaxAckPending keep the values of the build before generations: that
// build's processes, still running during a rolling release, update a durable whose three differ
// from theirs in place on every settings poll, so a change to any of them waits until no such
// process is left. A change to this config takes a new consumerConfigGeneration and a new row in
// TestTheConsumerConfigEqualsItsGenerationsPinnedRow. Its AckWait and MaxAckPending are tuning's,
// production's values outside tests.
func deliveryConsumerConfig(tuning *intakeTuning) natsgo.ConsumerConfig {
	return natsgo.ConsumerConfig{
		Durable:        bus.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubject:  githubIntakeSubject,
		DeliverPolicy:  natsgo.DeliverNewPolicy,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        tuning.ackWait(),
		MaxAckPending:  tuning.maxAckPending,
		Metadata:       consumerGenerationMetadata(),
	}
}

// consumerConfigGeneration is the generation of the intakes' consumer configs
// (deliveryConsumerConfig, jobConsumerConfig), stamped on each durable as its
// consumerGenerationKey metadata. A take-over that finds a durable of a higher generation
// creates it again, or keeps it, with the deployed config rather than this build's
// (takeOverConfig), so while two builds run, the older one never reverts what the newer one set.
const consumerConfigGeneration = 2

// consumerGenerationKey is the consumer metadata key that holds the generation of its config. A
// durable without it was last created by a build before generations: generation 0.
const consumerGenerationKey = "dispatch.consumer-generation"

// consumerGenerationMetadata is the metadata this build creates a durable with: its generation.
func consumerGenerationMetadata() map[string]string {
	return map[string]string{consumerGenerationKey: strconv.Itoa(consumerConfigGeneration)}
}

// deliver handles one message on its key's goroutine: it routes the envelope's payload by the
// settings the cache holds, or by none while no settings are saved, under the intake's
// messageTimeout on its clock (heldDurable.clock), and acks: a malformed envelope has nothing to
// retry. Before returning, readOwing records unfinished merge and run reads for repair.
// If a write fails, the cases below determine when to deliver the message again.
// The deadline is what makes the ack wait
// (intakeTuning.ackWait) a bound rather than a hope: without it one stuck GitHub call could hold an
// in-flight slot past the ack wait and have the message redelivered underneath it. An envelope
// route answers not handled (an empty payload, a kind route sends to no handler, a push, which
// is no delivery fact, or any envelope while no settings are saved) is acknowledged with no
// freshness write, and with no log line unless its handler failed. One it handles records the
// event's time, whatever its handler decided.
//
// The one message it does not ack is one whose handling the stop gave up (handling cancelled,
// StopDelivering): that is handed back, so the next holder of the durable redoes it at once
// rather than this event waiting five minutes for the reconcile. Its writes are the upserts
// reconcile makes too, so redoing what had in fact finished just before the stop gave it up
// writes the same facts again. That hand-back is withheld once the hold's loss deadline has
// passed (intakeDelivery.handBack), as the stop's own hand-backs are, and the message is then
// the next holder's take-over to hand over.
//
// The other message it does not acknowledge, for as many deliveries as the bound below allows,
// is one whose pull request's head row could not be stored at all (ErrHeadNotStored,
// handlePullRequestEnvelope): no reconcile pass catches that up, because the passes read only the
// rows a write left unread (ListStalePullRequestHeads), so an acknowledged envelope loses that
// pull request's head, or the move of it, until its next event, and with it every `before_merge`
// result measured against it. It is
// handed back with a delay (intakeDelivery.handBackOwn), and handed back now rather than at the
// stop: this message wants redelivering to this same process, which still holds the durable's
// hold and still routes that key to the one goroutine it is on. The delay is what keeps a
// failure that repeats from spinning: the write is the same write each time, so asking again
// within the second would buy nothing. The write is idempotent (both its statements are `on
// conflict … do update`), so a redelivery of an envelope whose write had in fact landed writes
// the same pair again.
//
// A merge group event of a repository the merge-group cancel acts on whose record could not be
// written (errMergeGroupNotRecorded, recordMergeGroupCancel) is handed back the same way, under the
// same bound, and logged with its delivery GUID: nothing else records it, so an acknowledged
// envelope loses its group's cancel. A redelivery of an envelope whose record had in fact landed
// finds the event: it leaves an open event, and one decided cancelled or kept, as it stands, and
// opens again one decided failed or handed_off (cancel.RecordEvent). So is a push of a branch the
// importer could not record (errPushNotRecorded, handlePushEnvelope), logged with its delivery
// GUID: an acknowledged one could leave the importer's five-minute pass skipping a source whose
// branch moved for up to an hour. A redelivery of a push the importer had in fact recorded records
// it again, which clears what it cleared and starts one more import.
//
// A read of a merged pull request or of a run that did not finish and whose owe the database did
// not take (errDeliveryReadNotOwed, readOwing), and a run's owe with the CI intake on that the
// database did not take (oweLaneRun), is handed back too, logged with its delivery GUID,
// but under no cap: the listener has answered GitHub for that delivery, so an acknowledged
// envelope loses the fact its read was for, and a database away, however long, is no reason to
// lose it. Its delay doubles from headWriteRedeliverAfter at each delivery, to at most
// owedWriteRedeliverLimit (owedWriteRedeliverAfter), so a database away for an hour costs it a
// write a minute and not one each ten seconds. It holds one of the in-flight slots throughout, as
// every delayed hand-back does, and four such envelopes hold all four; but the database they wait
// for is the one every other envelope's writes need too, and once it is back each comes round
// within owedWriteRedeliverLimit. An owe whose row Postgres refused for what it holds
// (errOwedReadRefused, owedWriteRefused), which no later delivery writes either, is handed back
// under the head row's cap instead, below, and then acknowledged. A redelivery reads GitHub again,
// and its effects are written once for the delivery (appliedOnce), so one that had in fact landed
// writes nothing new; an answer behind what the envelope reported claims no effect for it
// (readDeliveryRun), so its redelivery still writes what GitHub reports by then.
//
// That hand-back is this process's own answer to the durable, and it is made only while the
// hold still covers it (intakeDelivery.mayAnswer): a hand-back a process makes after its hold
// has lapsed reaches the durable a take-over created again or kept under the same name, where it
// would move the new holder's pending entry for that message and have it delivered a second time.
// Withheld, the message is not lost: it stays outstanding, and the next take-over hands it to the
// new holder once. Outside any stop, the hand-back is published;
// on a reconnecting link between attempts it is refused at once, and while an
// attempt holds nats.go's lock it waits until the attempt ends (intakeDelivery.handBackOwn).
//
// A head row, a merge group record and a refused owe are handed back a bounded number of times
// and then acknowledged, with an Error naming the envelope and the deliveries it spent
// (headWriteMaxDeliveries): a message handed back with a
// delay stays in the consumer's ack-pending set for the whole of that delay, so a write that
// fails the same way every time would hold one of the four in-flight slots
// (intakeMaxAckPending) for ever. The count is the server's own, read off the message
// (Msg.Metadata, NumDelivered), so it is the count of this envelope's deliveries and not of
// this process's attempts at it. A message carrying no such metadata is not a JetStream
// message, so no count can cap it; it is handed back rather than acknowledged, since the
// whole argument of this path is that nothing else writes that row, and a hand-back the ack
// wait bounds is the safer of the two answers.
//
// handling is read from the delivery, which is also what says whether that hand-back may be
// made, and nothing else calls deliver.
func (in *Intake) deliver(d *intakeDelivery, message intakeMessage) {
	msg, handling := message.msg, d.handling
	// An unstored event gets a delayed hand-back instead of an acknowledgement.
	// Temporary failures to persist a pending read use a longer delay on each retry.
	notStored, redeliverAfter := false, in.tuning.headWriteRedeliverAfter
	defer func() {
		if handling.Err() != nil {
			in.tuning.log.Warn("dispatch delivery: the intake stopped before the event's handling finished; handing it back", "subject", msg.Subject)
			d.handBack(msg)
			return
		}
		if notStored {
			d.handBackOwn(msg, redeliverAfter)
			return
		}
		d.acknowledge(msg)
	}()
	ctx, cancel := in.clock.WithTimeout(githubrate.WithCaller(handling, intakeCaller), in.tuning.messageTimeout)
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
	case errors.Is(err, errDeliveryReadNotOwed):
		notStored, redeliverAfter = true, in.owedReadHandBack(msg, err, "delivery_guid", envelope.SourceEventID)
		return
	case errors.Is(err, errOwedReadRefused):
		notStored = in.notStoredHandBack(msg, err,
			"Postgres refused the owe of an unfinished read of the delivery timeline in the deliveries allowed; the envelope is acknowledged, and only a scan of the delivery reconcile can still find its fact",
			"dispatch delivery: Postgres refused the owe of an unfinished read of the delivery timeline; handing the envelope back",
			"delivery_guid", envelope.SourceEventID)
		return
	case errors.Is(err, errPushNotRecorded):
		notStored = in.notStoredHandBack(msg, err,
			"dispatch delivery: a push of a branch could not be recorded by the architecture importer in the deliveries allowed; acknowledging the envelope, whose sources the importer's five-minute pass may leave out for up to an hour",
			"dispatch delivery: a push of a branch was not recorded by the architecture importer; handing the envelope back",
			"delivery_guid", envelope.SourceEventID)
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

// notStoredHandBack reports whether deliver hands msg back, an envelope whose write failed with
// err. It logs handBack at WARN until the delivery limit is reached, then logs spent at ERROR; where
// err is an owe Postgres refused (errOwedReadRefused), no owe stands for the envelope's fact, so
// spent is the reason of a drop of facts (logCIFactsDropped). Temporary failures to save pending
// reads use owedReadHandBack instead.
func (in *Intake) notStoredHandBack(msg *natsgo.Msg, err error, spent, handBack string, fields ...any) bool {
	delivered, done := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	attrs := append([]any{"subject", msg.Subject}, fields...)
	switch {
	case done && errors.Is(err, errOwedReadRefused):
		logCIFactsDropped(in.tuning.log, spent, append(attrs, "deliveries", delivered, "error", err)...)
		return false
	case done:
		in.tuning.log.Error(spent, append(attrs, "deliveries", delivered, "error", err)...)
		return false
	}
	in.tuning.log.Warn(handBack, append(attrs, "delivery", delivered, "deliveries_allowed", in.tuning.headWriteMaxDeliveries,
		"redeliver_after", in.tuning.headWriteRedeliverAfter, "error", err)...)
	return true
}

// owedReadHandBack is the delay deliver hands msg back with, an envelope whose read was neither
// finished nor owed because the database did not take the owe (errDeliveryReadNotOwed), logged at
// WARN with fields after the subject: owedWriteRedeliverAfter for the delivery the server counts.
// No count of deliveries ends it (deliver).
func (in *Intake) owedReadHandBack(msg *natsgo.Msg, err error, fields ...any) time.Duration {
	delivered, _ := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	after := owedWriteRedeliverAfter(in.tuning.headWriteRedeliverAfter, delivered)
	in.tuning.log.Warn("dispatch delivery: a read of the delivery timeline was neither finished nor owed; handing the envelope back",
		append(append([]any{"subject", msg.Subject}, fields...), "delivery", delivered, "redeliver_after", after, "error", err)...)
	return after
}

// owedWriteRedeliverLimit is the longest deliver waits to hand back again an envelope whose owe the
// database did not take (owedWriteRedeliverAfter): a minute, below the intake's five-minute ack
// wait (intakeTuning.ackWait), so the delay and not the ack wait says when the message comes back,
// and once the database is back, an envelope waiting on it comes round within the minute.
const owedWriteRedeliverLimit = time.Minute

// owedWriteRedeliverAfter is the delay of the hand-back of an envelope whose owe the database did
// not take, at its delivered-th delivery: base, the intake's headWriteRedeliverAfter, doubled for
// each delivery after the first, to at most owedWriteRedeliverLimit. A delivered of 0, a message
// whose count could not be read, waits base.
func owedWriteRedeliverAfter(base time.Duration, delivered uint64) time.Duration {
	return (retry.Backoff{Base: min(base, owedWriteRedeliverLimit), Cap: owedWriteRedeliverLimit}).Ceiling(int(min(delivered, 64)))
}

// headWriteRedeliverAfter is how long NATS waits before handing back an envelope whose pull
// request's head row, whose merge group event's record for the merge-group cancel, or whose owe
// of an unfinished read Postgres refused could not be stored (deliver), and the first delay of an
// envelope whose owe the database did not take (owedWriteRedeliverAfter). It is not zero because
// the write that failed is the same write each time: a plain Nak would have the server redeliver
// at once, and a database that is refusing writes would then spin the consumer against it as fast
// as the round trip allows.
//
// What the delay does not do is give the in-flight slot back. A delayed Nak leaves the message
// in the consumer's ack-pending set — nats-server's processNak moves that pending entry's
// timestamp and nothing else — so one such envelope holds one of the four slots
// (intakeMaxAckPending) for every second it is waiting to come round again, and four of them
// hold all four. Bounding that is headWriteMaxDeliveries' work, not this constant's: ten
// seconds only sets the rate, which is short beside the five minutes of the reconcile this
// message cannot wait for, and long enough that the cap's whole run of redeliveries is
// measured in minutes rather than in round trips.
//
// It is the default of the intake's own headWriteRedeliverAfter (intakeTuning), which a row that
// waits for the hand-back's redelivery shortens on the intakes it builds: the delay is the
// server's, which no clock of this module reaches.
const headWriteRedeliverAfter = 10 * time.Second

// headWriteMaxDeliveries limits retries for head rows, merge groups, architecture
// pushes and pending reads whose data Postgres rejects. It does not limit retries
// when the database is unavailable for a pending read. Without it there is no bound
// at all: the durable sets no MaxDeliver, and a delayed Nak holds the message in the
// consumer's ack-pending set, so a write that fails the same way every time is redelivered
// every headWriteRedeliverAfter for ever and holds an in-flight slot throughout. Four such
// envelopes stop the intake outright, and everything behind them — every other pull request
// and every workflow run — waits on a row nothing was ever going to write.
//
// Thirty is where the two costs it sits between cross. Too few, and a database away for a
// minute loses a head row that nothing else repairs: a minute is six deliveries at
// headWriteRedeliverAfter, and an outage is counted in minutes rather than in seconds, so a
// cap of five or ten would throw away heads that waiting a little longer was always going to
// write. Too many, and four envelopes hold the consumer's whole in-flight window for longer
// than the thing that catches every other failure up. At thirty deliveries and a ten-second
// delay, one envelope's hand-backs are 29 × 10 s = 4 min 50 s of wall clock, plus what each
// refused attempt itself spends. A write Postgres refuses outright spends milliseconds, so
// the window is held for about five minutes — the reconcile's own period, which is already
// the longest any other failure of this intake waits. A database that hangs rather than
// refusing spends up to intakeMessageTimeout on each attempt instead, which is a minute, so
// thirty of them hold the window for about 35 minutes. That is the worst, and the cap is what
// bounds it: without one the window is held for ever. A database away for anything up to its
// own case's span still gets the head row written.
//
// The count it is measured against is the consumer's. A take-over that creates the durable again
// at its ack floor starts it afresh: the consumer it creates has delivered nothing, so an envelope
// it redelivers arrives at NumDelivered 1 however many deliveries the holder before it spent. A
// take-over that keeps the durable (takeOverStart) keeps its counts, and moving its delivery to the
// new holder delivers each message it still owes once more. Starting afresh is right for what
// this cap is for, which is the in-flight window of one consumer (intakeMaxAckPending): the
// window the new holder must not have held for ever is its own. It does mean the hand-backs are
// bounded per holder rather than for all time where the take-over creates the durable again, so a
// head row nothing can write costs thirty deliveries again after each such take-over — at a
// take-over per rolling release, beside a cap whose whole run is five minutes, that is a cost no
// reader of this slice can measure.
//
// It is the default of the intake's own headWriteMaxDeliveries (intakeTuning), which a test
// lowers on the intakes it builds: thirty deliveries of one envelope is minutes of wall clock no
// test should spend.
const headWriteMaxDeliveries uint64 = 30

// headWriteDeliveriesSpent reports how many times the server has delivered msg and whether
// that is every delivery the intake allows a head write, a merge group record or a refused owe to
// fail in (allowed, its headWriteMaxDeliveries), writing a metadata read that fails to logger, the
// intake's.
//
// A message whose metadata cannot be read is not a JetStream message at all (Msg.Metadata
// answers an error for one with no JetStream reply subject). No count can be read from it and
// so no cap can be applied, and the answer is "not spent": the caller hands it back, which is
// the answer that keeps the write's one chance of being made, and the ack wait bounds a
// hand-back the server never takes.
func headWriteDeliveriesSpent(logger *slog.Logger, msg *natsgo.Msg, allowed uint64) (delivered uint64, spent bool) {
	meta, err := msg.Metadata()
	if err != nil {
		logger.Error("dispatch delivery: read how often the envelope whose write was not stored has been delivered",
			"subject", msg.Subject, "error", err)
		return 0, false
	}
	return meta.NumDelivered, meta.NumDelivered >= allowed
}

// handlePullRequestEnvelope processes one `kind:"pr"` envelope. Every action — opened,
// synchronize, reopened, edited and closed — records the pull request's head first
// (recordPullRequestHead, pull_request_heads.go), for any author and any repository, since a
// check result is measured against that head. A head write that could not be made at all is
// one failure this hands the envelope back for (delivery.ErrHeadNotStored), and an owe of the
// merge's read that could not be written (below) is the other: nothing else
// repairs a head row that write did not reach, since the reconcile's passes read only the rows a
// write left unread, and both statements behind that write are `on conflict … do update`, so the
// redelivery writes the same pair. That covers the write itself and the read of Postgres before
// it, the attribution.
// One other failure of it is logged here and the merge handling goes on from it: a repository
// name that is not `owner/repo` is malformed in the envelope itself, so the same envelope
// delivered again fails on the same name. A read of GitHub the App refused, a rate limit
// included, is no failure of this write at all: the row is written from the envelope alone,
// incomplete and unstamped, and the reconcile's own pass reads it again.
// The head write reads no setting, so it runs with no settings saved (settings nil) as well.
//
// An `edited` envelope of a merged pull request first marks the attribution inputs of its
// delivery row stale (ForgetAttributionInputs), so the backfill reads the edited text from
// GitHub, as the head write reads it from the envelope; a failure of that write returns before
// the head write and is handed back with it. Only a merge (action "closed", merged "true") does
// anything else for the delivery timeline, and only by the settings, with one more case: a label
// added to or taken from a merged pull request ("labeled", "unlabeled") reads it where its read
// is owed, since a label is what a read that found the pull request with neither task label waits
// for. The author and excluded-repository checks run on the envelope's own fields, so a merge by
// anyone outside the population costs no GitHub call of its own. The merge's read of GitHub
// (Attributor.readMerge) runs under readOwing: a read that does not finish is owed to the
// reconcile's repair before the envelope is acknowledged, and an owe that cannot be written
// hands the envelope back (errDeliveryReadNotOwed). It reports whether it stored the pull
// request's delivery row: a head write is not one, and neither is a row it deleted or a pull
// request outside the population, so neither ships with anything.
//
// The forget and the merge key the delivery row by the envelope's own `repo`, as the head write
// keys the head row.
func (in *Intake) handlePullRequestEnvelope(ctx context.Context, settings *DeliverySettings, payload map[string]string) (wrote bool, err error) {
	if payload["kind"] != "pr" {
		return false, nil
	}
	repoFull := payload["repo"]
	number, err := strconv.Atoi(payload["number"])
	if err != nil {
		return false, fmt.Errorf("pull-request envelope: malformed number %q: %w", payload["number"], err)
	}
	if payload["action"] == "edited" && payload["merged"] == "true" {
		if err := ForgetAttributionInputs(ctx, in.pool, repoFull, number); err != nil {
			return false, markHeadNotStored(err)
		}
	}
	// The commit messages the head write read, when it needed them, so the merge below pages
	// the same commits once rather than twice.
	messages, headErr := in.recordPullRequestHead(ctx, payload, number)
	if headErr != nil {
		in.tuning.log.Warn("dispatch delivery: record a pull request's head",
			"repo", repoFull, "number", number, "error", headErr)
		if errors.Is(headErr, ErrHeadNotStored) {
			return false, headErr
		}
	}
	if settings == nil || payload["merged"] != "true" {
		return false, nil
	}
	action := payload["action"]
	if action != "closed" && action != "labeled" && action != "unlabeled" {
		return false, nil
	}
	if containsString(settings.ExcludedRepos, repoFull) || !containsString(settings.PopulationAuthors, payload["author"]) {
		return false, nil
	}
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, err
	}
	if number <= 0 {
		return false, fmt.Errorf("pull-request envelope: malformed number %q: no pull request has it", payload["number"])
	}
	owe := owedRead{owedReadKey: owedReadKey{repo: repoFull, subject: OwedReadMerge, number: int64(number)}, deliveryID: deliveryIDOf(ctx)}
	return in.readOwing(ctx, owe, action != "closed", func(runObligation) (bool, OwedReadReason, error) {
		return in.attributor.readMerge(ctx, in.clock, in.pool, in.github, *settings, owner, repo, repoFull, number, messages)
	})
}

// errDeliveryReadNotOwed is readOwing's answer where a read did not finish and its owe could not
// be written because the database did not take it then (owedWriteRefused says which): nothing else
// would read the fact, so deliver hands the envelope back for as long as that lasts
// (owedWriteRedeliverAfter).
var errDeliveryReadNotOwed = errors.New("a read of the delivery timeline was neither finished nor owed")

// errOwedReadRefused is readOwing's answer where a read did not finish and Postgres refused the
// owe's row itself (owedWriteRefused), as it refuses a delivery GUID holding a NUL byte: no later
// delivery writes that row either, so deliver hands the envelope back under the cap a head row has
// (headWriteMaxDeliveries) and then acknowledges it.
var errOwedReadRefused = errors.New("a read of the delivery timeline was not finished, and Postgres refused its owe")

// owedWriteRefused reports whether Postgres refused an owe's row for what it holds: a data
// exception (SQLSTATE class 22, such as a NUL byte in a delivery GUID) or a constraint the row breaks
// (class 23). Every other failure, a database away, a connection lost, a deadline, a table
// missing, may pass, and its write is made again at the envelope's next delivery.
func owedWriteRefused(err error) bool {
	var pgError *pgconn.PgError
	return errors.As(err, &pgError) && (strings.HasPrefix(pgError.Code, "22") || strings.HasPrefix(pgError.Code, "23"))
}

// owedReadNotWritten is the answer to err, an owe's write that failed: errOwedReadRefused where
// Postgres refused the row for what it holds (owedWriteRefused), and errDeliveryReadNotOwed
// otherwise, each beside err.
func owedReadNotWritten(err error) error {
	if owedWriteRefused(err) {
		return fmt.Errorf("%w: %w", errOwedReadRefused, err)
	}
	return fmt.Errorf("%w: %w", errDeliveryReadNotOwed, err)
}

// owedReadWriteTimeout bounds the write of an owe (readOwing), which runs on a context of its own:
// one row, which Postgres answers in milliseconds, and within the intake's stop budget
// (intakeStopBudget), so a stop waits no longer for it than for the handler it ends.
const owedReadWriteTimeout = 5 * time.Second

// readOwing is readOwing on the intake's pool, logger and clock.
func (in *Intake) readOwing(ctx context.Context, owe owedRead, onlyOwed bool, read func(need runObligation) (bool, OwedReadReason, error)) (bool, error) {
	return readOwing(ctx, in.pool, in.tuning.log, in.clock, owe, onlyOwed, read)
}

// readOwing makes read, the read of GitHub a delivery asks for of owe's pull request or run, and
// keeps what it leaves owed in pool, logging to log, the intake's. It takes the state of the row
// owed for that key before the read begins (owedStateOf), and read gets the obligation of owe and
// that row together (runObligation.with), so a read made for an envelope that reported less of a
// run than the row was owed for, a `requested` one after a `completed` one or an earlier attempt's,
// finishes only where GitHub meets the row's obligation too. Where onlyOwed is set and no read is
// owed, it reads nothing. A read that finishes deletes the row, only while the row still holds that
// state, so an owe a concurrent read or repair made since stands (settleOwedRead). A read that does
// not finish owes the read at clock's present, with the reason read gave, the delivery and the
// obligation read was given (writeOwedRead), on a context that ctx's end does not end, since a read
// that ran out of the message's time is the one most in need of its owe. Where that write fails it
// answers the read's error joined with owedReadNotWritten's answer, which the intake hands back. It
// answers whether read stored the fact, and read's error, which the intake logs at WARN once the
// read is owed.
//
// A failed read of the owed row's state is logged and the read goes on, for owe's obligation
// alone: a read that finishes then deletes no row, which the repair reads again for the row's own,
// and one that does not still owes it. With onlyOwed set it reads nothing and answers that failure.
func readOwing(ctx context.Context, pool *store.Pool, log *slog.Logger, clock intakeClock, owe owedRead, onlyOwed bool, read func(need runObligation) (bool, OwedReadReason, error)) (bool, error) {
	state, owed, err := owedStateOf(ctx, pool, owe.owedReadKey)
	if err != nil {
		if onlyOwed {
			return false, fmt.Errorf("read whether a read of %s %s #%d is owed: %w", owe.subject, owe.repo, owe.number, err)
		}
		log.Warn("dispatch delivery: read no owed read's state; reading GitHub all the same",
			"repo", owe.repo, "subject", owe.subject, "number", owe.number, "error", err)
	}
	if onlyOwed && !owed {
		return false, nil
	}
	if owed {
		owe.need = owe.need.with(state.need)
	}
	wrote, again, readErr := read(owe.need)
	if again == "" {
		if owed {
			if _, err := settleOwedRead(ctx, pool, owe.owedReadKey, state, "", 0, time.Time{}); err != nil {
				log.Warn("dispatch delivery: a finished read did not end its owed row; the repair reads it again",
					"repo", owe.repo, "subject", owe.subject, "number", owe.number, "error", err)
			}
		}
		return wrote, readErr
	}
	owe.reason = again
	oweCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), owedReadWriteTimeout)
	defer cancel()
	now := clock.Now()
	if err := writeOwedRead(oweCtx, pool, owe, now, now); err != nil {
		return wrote, errors.Join(readErr, owedReadNotWritten(err))
	}
	log.Info("dispatch delivery: owed a read the delivery timeline's repair makes",
		"repo", owe.repo, "subject", owe.subject, "number", owe.number, "reason", again, "delivery_guid", owe.deliveryID,
		"run_attempt", attemptText(owe.need.attempt), "completed", owe.need.completed)
	return wrote, readErr
}

// completePullRequest finishes writing one merged pull request's complete row -- session
// trailers, attribution inputs, issue resolution, and the upsert -- once its GitHub facts
// (FetchPullRequest's answer) are in hand. The shared tail of the merge's read (readMerge), which
// the intake and the reconcile's repair of owed reads make, and of reconcile's
// completePartialPullRequest, so "a live webhook completes a PR" and "reconcile completes a
// partial row" write through the exact same last steps, never two copies that can drift from each
// other. A commit fetch that fails, for any reason, returns its error without writing anything:
// completing the row from what was read would record its sessions and commit-message keys short
// for good. The row stays as it was (still partial, for reconcile's own caller; unwritten, for the
// merge's read, which stays owed), so a later read retries the whole completion. A rate limit
// comes back as the *githubapp.RateLimitError, which stops reconcile's batch.
//
// read is the pull request's commit messages when the caller has already paged them — intake's
// head write does where no source above commit trailers names an issue — and nil when it has
// not. A non-nil read spares this the same paginated call a second time. Its commit pages wait
// between their tries on waits, the caller's clock (readGitHubPage).
func (a *Attributor) completePullRequest(ctx context.Context, waits pageClock, pool *store.Pool, github *githubapp.Client, owner, repo, repoFull string, number int, fetched FetchedPullRequest, read []string) error {
	messages := read
	if messages == nil {
		paged, err := fetchCommitMessages(ctx, waits, github, owner, repo, number)
		if err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			return fmt.Errorf("complete %s#%d: %w", repoFull, number, err)
		}
		messages = paged
	}
	inputs := a.attributionInputsFrom(attributionFacts{
		Repo: repoFull, URL: fetched.URL, Title: fetched.Title, Body: fetched.Body,
		HeadRef: fetched.HeadRef, CommitMessages: messages,
	})
	issueKey, _, err := a.resolveStoredIssueKey(ctx, pool, repoFull, fetched.URL, inputs)
	if err != nil {
		return err
	}
	return UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: repoFull, Number: number, Title: fetched.Title, URL: fetched.URL, Author: fetched.Author,
		CreatedAt: &fetched.CreatedAt, MergedAt: fetched.MergedAt, FirstCommitAt: fetched.FirstCommitAt,
		MergeCommitSHA: fetched.MergeCommitSHA, Additions: fetched.Additions, Deletions: fetched.Deletions,
		Rework: IsRework(fetched.Title), IssueKey: issueKey, Sessions: sessionTrailers(messages),
		Attribution: &inputs, Partial: false,
	})
}

// liveIntakeWindow is the window IsPopulationPR is checked against for a live merge event. The
// 28-day rolling window is the reconcile backfill's concern (which historical PRs to import), not
// a live event's: a merge event is, by construction, happening now, so this window is wide enough
// to always contain it and exists only to satisfy IsPopulationPR's signature.
func liveIntakeWindow() TimeWindow {
	return TimeWindow{Start: time.Unix(0, 0), End: time.Now().Add(time.Hour)}
}

// handleWorkflowEnvelope processes one `kind:"workflow"` envelope for the workflow bound to kind
// (the deploy workflow or the PR-checks workflow, whichever subject this consumer was bound to).
// The envelope's repo/run_id are used only to know which run to ask GitHub about: every stored
// field (head SHA, timing, conclusion, URL, PR number) comes from GitHub's own answer, never
// trusted from the envelope directly -- an Envoy /v1 bearer (any agent session) can publish an
// arbitrary envelope naming any repo/run_id/conclusion/timing, and this is the one place a forged
// value could otherwise rewrite a real run's stored facts. The read (readDeliveryRun) writes a run
// row whatever its current state (so an in-progress run appears before it concludes, per
// CONTRACT.md), and its jobs only once GitHub reports the run concluded. It runs under readOwing:
// a read that does not finish, the jobs' included, or whose answer is behind what this envelope or
// the read already owed reported of the run (an earlier attempt, or running after a `completed`
// envelope), is owed to the reconcile's repair before the envelope is acknowledged, since no listing
// of the reconcile names a run created before its window, and an owe that cannot be written hands
// the envelope back. It reports whether it stored the run, with or without its jobs.
func (in *Intake) handleWorkflowEnvelope(ctx context.Context, settings DeliverySettings, kind DeliveryRunKind, payload map[string]string) (wrote bool, err error) {
	if payload["kind"] != "workflow" {
		return false, nil
	}
	repoFull := payload["repo"]
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, err
	}
	runID, err := workflowRunID(payload)
	if err != nil {
		return false, err
	}
	owe := owedRead{
		owedReadKey: owedReadKey{repo: repoFull, subject: OwedReadRun, number: runID},
		runKind:     kind,
		need:        runObligation{attempt: runAttemptOf(payload), completed: payload["action"] == "completed"},
		deliveryID:  deliveryIDOf(ctx),
	}
	return in.readOwing(ctx, owe, false, func(need runObligation) (bool, OwedReadReason, error) {
		return readDeliveryRun(ctx, in.clock, in.pool, in.github, owner, repo, repoFull, kind, settings.Production(), runID, need)
	})
}

// workflowRunID is the run a workflow envelope's run_id names, and an error where it names none.
func workflowRunID(payload map[string]string) (int64, error) {
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("workflow envelope: malformed run_id %q: %w", payload["run_id"], err)
	}
	if runID <= 0 {
		return 0, fmt.Errorf("workflow envelope: malformed run_id %q: no run has it", payload["run_id"])
	}
	return runID, nil
}

type commitMessagePayload struct {
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
}

// maxCommitPages bounds fetchCommitMessages' pagination: 500 commits is already an enormous pull
// request, and a PR beyond that is not worth the API cost of chasing its full history.
const maxCommitPages = 5

// commitPageLimit bounds the body of one page of a pull request's commits, in place of
// githubapp's generic 1 MiB. Each commit in that list carries its message, which GitHub cuts to
// 65,536 characters, and a signed commit also carries its verification payload: the raw commit,
// whose message GitHub does not cut. A page of 97 signed commits has measured 1,694,058 bytes, its
// largest commit 202,339 bytes (a message cut to 65,536 characters and a payload of 127,720).
// Sixteen MiB holds 100 commits of 167,772 bytes each, about ten times that page's mean commit.
// A page is read whole and only its messages are decoded (commitMessagePayload).
const commitPageLimit = 16 << 20

// errCommitPageUndecodable marks a page of a pull request's commits whose body does not decode as
// GitHub's commit list: fetchCommitMessagesWithToken wraps it beside the decoder's error, and its
// words open that error's text ("decode commits of PR #<n> page <p>: <the decoder's error>"). The
// same read meets the same body again, so attributeHead counts it among the commit reads GitHub
// refuses for good (commitReadRefusedForGood).
var errCommitPageUndecodable = errors.New("decode commits")

// fetchCommitMessages reads a pull request's commit messages, in commit order: what its session
// trailers (sessionTrailers) and its commit-message issue keys (AttributionInputs.CommitKeys) are
// read from. Shared by Intake and Reconcile (both complete a PR the same way; reconcile must read
// them itself rather than carrying forward whatever a stale row already had, see store.go's
// UpsertPullRequest doc comment on why a partial row is never allowed to regress a complete one's
// attribution). On an error it answers the messages of the pages it read. Each page waits between
// its tries on waits (readGitHubPage).
func fetchCommitMessages(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) ([]string, error) {
	token := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number)
	return messages, err
}

// fetchCommitMessagesWithToken is fetchCommitMessages asking token for each page's installation
// token, by readGitHubPage's rule. It also answers how many commit pages it asked GitHub for, the
// failed one included, so a caller can count what a read cost (reconcileAttributionInputs' call
// budget).
func fetchCommitMessagesWithToken(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) ([]string, int, error) {
	var messages []string
	for page := 1; page <= maxCommitPages; page++ {
		current, err := token()
		if err != nil {
			return messages, page - 1, fmt.Errorf("mint installation token for %s/%s PR #%d commits page %d: %w", owner, repo, number, page, err)
		}
		commitsPath := fmt.Sprintf("/repos/%s/%s/pulls/%d/commits?per_page=100&page=%d", url.PathEscape(owner), url.PathEscape(repo), number, page)
		body, status, header, err := readGitHubPageWithin(ctx, waits, client, current, commitsPath, commitPageLimit)
		if err != nil {
			return messages, page, fmt.Errorf("fetch commits of PR #%d page %d: %w", number, page, err)
		}
		if err := githubapp.CheckResponse(status, header, body); err != nil {
			return messages, page, fmt.Errorf("fetch commits of PR #%d page %d: %w", number, page, err)
		}
		var commits []commitMessagePayload
		if err := json.Unmarshal(body, &commits); err != nil {
			return messages, page, fmt.Errorf("%w of PR #%d page %d: %w", errCommitPageUndecodable, number, page, err)
		}
		for _, c := range commits {
			messages = append(messages, c.Commit.Message)
		}
		if len(commits) < 100 {
			return messages, page, nil
		}
	}
	return messages, maxCommitPages, nil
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
// record-time read-through, the reconcile and the intakes.
type CommitMessageReads struct {
	mu    sync.Mutex
	reads map[pullRequestKey]*commitMessageRead
}

// commitMessageRead is one read CommitMessageReads holds: done is closed once messages and err
// hold its answer.
type commitMessageRead struct {
	done     chan struct{}
	messages []string
	err      error
}

// read is the commit messages of pull request number of owner/repo and the error of their read
// (fetchCommitMessagesWithToken), read once for each key of m: a later caller of the key takes the
// first's answer, waiting for it while it is under way, and gives up when its own ctx ends first.
// A nil m reads every time.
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
	// Clipped, so a caller that appends to its messages copies them rather than writing into
	// another caller's.
	return slices.Clip(held.messages), held.err
}

// sessionTrailers is every `Omp-Session:` commit trailer across messages (LEGION-294's rule,
// ported from the prototype's `session_ids`), first-seen order, no repeats.
func sessionTrailers(messages []string) []string {
	sessions := distinct.New()
	for _, message := range messages {
		for _, match := range ompSessionTrailer.FindAllStringSubmatch(message, -1) {
			sessions.Add(match[1])
		}
	}
	return sessions.List()
}

// mapRunConclusion is the conclusion a run stores for GitHub's raw one: nil for every conclusion
// delivery_runs does not accept, the empty one of a run still in progress among them.
func mapRunConclusion(raw string) *DeliveryRunConclusion {
	c := DeliveryRunConclusion(raw)
	if !slices.Contains(DeliveryRunConclusions, c) {
		return nil
	}
	return &c
}

// mapJobConclusion is the conclusion a job stores for GitHub's raw one: nil for none and for every
// conclusion delivery_run_jobs does not accept.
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

// containsString reports whether values contains s, exactly.
func containsString(values []string, s string) bool {
	for _, v := range values {
		if v == s {
			return true
		}
	}
	return false
}
