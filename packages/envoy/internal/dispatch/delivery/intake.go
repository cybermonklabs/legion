// Intake (LEGION-567): a Dispatch server consumer of the GitHub events Envoy already relays over
// NATS (every kind of GitHub's lane but ci and stream, githubIntakeSubjects), for live updates
// between the five-minute reconcile's passes.
// Every write here goes through the same upsert functions reconcile uses (store.go), so a NATS
// redelivery or a reconcile re-reading the same fact is a no-op, not a duplicate. A GitHub call
// that fails here is logged and the message is still acked, because the reconcile that runs every
// five minutes catches the delivery timeline up. A pull request's head row is not caught up that
// way: the head pass reads only the rows a write left unread (UpsertPullRequestHead lists those
// writes), so a missed `pull_request` event reaches the row at that pull request's next event
// (ListStalePullRequestHeads states the limits). A head row write that did not land at all is
// handed back to NATS for a bounded number of redeliveries instead (ErrHeadNotStored,
// Intake.deliver, headWriteMaxDeliveries), and so is the record of a merge group event of a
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

// ompSessionTrailer matches a commit message's `Omp-Session: <id>` trailer line (the same shape
// LEGION-294's own collector reads).
var ompSessionTrailer = regexp.MustCompile(`(?m)^Omp-Session:\s*(\S+)\s*$`)

// issueKeyCandidate matches a bare Dispatch issue key mention (e.g. ACME-1072), the shape of the
// shared rule text.IssueKeyShape (packages/envoy/internal/dispatch/text/refs.go) between word
// bounds: a number from 1 up with no leading zero. It is written out here because this package
// does not depend on text.
var issueKeyCandidate = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\b`)

// intakeCaller is the caller kind of every call to GitHub the two intakes make for a webhook
// event (githubrate.WithCaller), which the rate reading counts the process's own calls by: the
// GitHub intake's handler (Intake.deliver) and the job intake's reads (JobIntake.Run).
const intakeCaller = "webhook_intake"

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
	pool   *store.Pool
	github *githubapp.Client
	events *events.Broker
	// windowRepos is the merge window's repositories, whose envelopes route also records for the
	// window (recordWindowFields); StartIntakes sets it, and empty records none.
	windowRepos []string
	// windowCI is the process's reader of the listener's CI record bucket, from which the merge
	// window's journal takes a check run's completed_at (RecordWindowEvents); StartIntakes sets it
	// beside windowRepos.
	windowCI CIRecords
	// cancels is the merge-group cancel's entries (DISPATCH_MERGE_GROUP_CANCELS), whose
	// repositories' merge group events route records for the cancel (recordMergeGroupCancel);
	// StartIntakes sets it, and empty records none.
	cancels []cancel.Entry
	// pushes is what a push of a branch is handed to (handlePushEnvelope): the architecture
	// importer in the server, which StartIntakes sets. nil hands pushes nowhere. A field, and not
	// a parameter of newIntake, so a test that needs pushes sets it on the intake it builds.
	pushes PushImports
	// settings is the delivery settings every message is routed by, shared with the job intake
	// (StartIntakes).
	settings *SettingsCache
	// attributor attributes each pull request an envelope reports and keys its head row.
	attributor *Attributor
	// headCommits is the commit messages the head writes read, by pull request, which an `edited`
	// envelope at the same head and base takes in place of a read of GitHub
	// (recordPullRequestHead).
	headCommits headCommitMessages
	// ciResults is the reader of CI-results runs a completed run of either CI-results workflow is
	// handed to (readCIResultsRun): newIntake builds it on the intake's pool and its App client,
	// and its page reads wait between their tries on the intake's clock (the tuning's), as every
	// reader below an intake does.
	ciResults *CIResults
	// records is the CI record watch this intake runs while it holds its durable's hold
	// (heldRecordWatch), which marks the issues of a pull request whose record a write changed with
	// no settlement (recordWatch): each take-over that binds the durable starts it.
	records heldRecordWatch
	// mergedHeadRecords is the reader of the listener's CI record a merged head's runs are kept
	// from (keepMergedHeadCI, newMergedHeadRecords); nil where newIntake was given no client,
	// which keeps none.
	mergedHeadRecords CIRecords
	// heldDurable is this intake's delivery from bus.DispatchDeliveryDurable under the durable's
	// hold: the subscription, StopDelivering and the take-over.
	heldDurable
}

// newIntake builds an Intake on natsClient, a connected client StartIntakes opens for it alone,
// holding its durable and taking it over under a hold and a lease it takes on leases, routing by
// settings, and attributing each pull request by attributor, timed by tuning (intakeTuning):
// production's values, which StartIntakes passes, or a test's. Each take-over first marks every
// issue with an open head owed (markOpenHeadsOwed), creates the durable with generation 2's config
// while the connection's grant refuses this build's (deliveryFallbackConfig), and once it has bound
// the durable starts the CI record watch on natsClient's connection under the hold it took
// (heldRecordWatch).
func newIntake(tuning *intakeTuning, natsClient *bus.Client, pool *store.Pool, leases DurableLeases, github *githubapp.Client, broker *events.Broker, settings *SettingsCache, attributor *Attributor) *Intake {
	in := &Intake{pool: pool, github: github, events: broker, settings: settings, attributor: attributor, ciResults: NewCIResults(pool, github)}
	in.ciResults.clock = tuning.clock
	// The key reads the window's repositories and the cancel's entries when each message arrives:
	// StartIntakes sets them once the intake is built, before any message can arrive.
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

// errPushNotHandedOver marks a push of a branch the importer answered an error for
// (handlePushEnvelope): its read of the sources failed, so it started no import. The envelope is
// the push's only record once GitHub saw its delivery succeed, and the importer's pass leaves a
// source a recent sync covers unread for an hour, so deliver hands such an envelope back for
// redelivery rather than acknowledge it, as it hands back one whose head row was not stored.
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

// route dispatches one envelope's payload by its kind field: a pull request to
// handlePullRequestEnvelope, a workflow run to routeWorkflowEnvelope, a push to
// handlePushEnvelope, a settlement of a pull request's checks to handleChecksEnvelope, and no
// other kind to a handler of the delivery timeline. It is the whole filter but the durable's:
// the durable is handed every GitHub notification on the bus but the copies of CI deliveries
// (githubIntakeSubjects), CI settlements and comments among them, and an envelope with no payload,
// which a NATS user granted the lane can still put there (the listener's publish route refuses
// GitHub's lane by name). The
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
// does not move the Delivery page's event freshness. A settlement is none either: its handler marks
// the issues holding the pull request, with or without settings, and route answers it not handled,
// with the handler's error. A payload that is not a JSON object, and a kind that is not a string,
// are errMalformedPayload.
//
// Every envelope is then handed to the merge window (recordWindowFields), which records a pull
// request's, a push's, a review's, a checks settlement's and a merge group's facts for its
// repositories (windowRepos), with the approval check of the intake's Attributor
// (WithApprovalCheck), whose run a settlement may ask the window's reconcile to read, and ignores
// every other kind and repository. It comes after the handler, so the head row the window reads
// is this event's. None of its facts is a delivery fact, so a review, a settlement and a merge
// group are answered not handled. Most window write failures are logged without changing the
// answer, and the reconcile repairs them. A failed base invalidation (errWindowBasePushNotRecorded)
// is handed back because a reconcile read cannot recover it. The intake journals GitHub events
// after writing their facts (RecordWindowEvents), so a pass the journal wakes can read them.
// The journal takes the previous base branch (windowFormerBase) and, for a queue move, GitHub's
// event time from the intake's App client. A journal write or read that fails is logged, and
// nothing writes its rows again.
//
// A merge group of a repository of the merge-group cancel's (cancels) is then recorded for the
// cancel (recordMergeGroupCancel), under the envelope's dedupe key and delivery GUID, which is why
// route takes the envelope and not its payload alone. That record is no delivery fact either, and
// a record that fails is route's error, errMergeGroupNotRecorded, which deliver hands back. A
// workflow run of a workflow the cancel's entries name, on a merge queue branch, is recorded for
// the cancel too (recordMergeGroupCancelRun), after the run's own handler: a record that fails is
// logged and changes neither answer, since a run with no row costs the cancel at most its cancel of
// that run, and that run is then left to CI.
//
// A GitHub authority event (contracts.IsGitHubAuthorityKind: a repository's lifecycle or
// visibility, an installation's removal or suspension, an authorization's revocation) is handed to
// applyGitHubAuthority alone, before the merge window, and answered not handled: it is no
// delivery fact. Its application that fails is route's error, errGitHubAuthorityNotApplied, which
// deliver hands back with no count cap, logging it at ERROR past the head write's cap (deliver
// says why).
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

// handlePushEnvelope takes a push of a branch: it leaves unread each open head row whose close or
// merge the push says may never have reached Dispatch (Attributor.LeaveClosedHeadsUnread), and
// hands the push to the importer (PushImports): the payload's repo, and its ref without
// `refs/heads/`. A push of any other ref, a tag's above all, is handed nowhere, and the importer
// is skipped where none is wired (in.pushes is nil). It reads no setting and writes nothing of the
// delivery timeline. A failure of the head rows' write is logged and costs the push nothing more:
// the row then waits for the pull request's next event (ListStalePullRequestHeads). The importer's
// failure is errPushNotHandedOver, which deliver hands back for redelivery.
//
// ctx is the message's own context (deliver), which derives from the delivery's handling context,
// made from context.Background (heldDurable.subscribe), and nothing between holds a connection of
// the pool on it, so the importer's read of its sources through the pool is not refused as a
// second connection (poolguard.ErrNestedAcquire).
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

// recordDeployed writes the issue.deployed of every pull request the envelope just handled may have
// shipped or completed (RecordDeployedEvents). A failure is logged and does not fail the envelope,
// which is acknowledged as every handled envelope is: the reconcile records at the end of every
// pass too, so a row this call could not write gets its event within five minutes.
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

// routeWorkflowEnvelope hands the reader of CI-results runs (readCIResultsRun), which reads no
// delivery setting, a completed run of either CI-results workflow of a repository a project
// defaults to, and hands every other workflow run to handleWorkflowEnvelope as the run kind its
// file is configured as. The runs the delivery timeline records are the deploy repository's own:
// another repository's run of a file with the same path is not one of them, and routing it would
// fetch a run this slice never stores. A run of a file neither setting names is not fetched
// either, and with no settings (nil) no run is. A CI-results run writes no fact of the delivery
// timeline, so it ends with no deployed pass.
func (in *Intake) routeWorkflowEnvelope(ctx context.Context, settings *DeliverySettings, payload map[string]string) (bool, error) {
	if taken, err := in.readCIResultsRun(ctx, payload); taken {
		return false, err
	}
	if settings == nil || payload["repo"] != settings.DeployRepo {
		return false, nil
	}
	switch payload["path"] {
	case settings.DeployWorkflowPath:
		return in.handleWorkflowEnvelope(ctx, *settings, DeliveryRunKindDeploy, payload)
	case settings.PRChecksWorkflowPath:
		// A pr_checks run records no deploy (RecordProductionDeploys reads deploy runs alone), so
		// storing one can ship nothing: the envelope ends with no deployed pass.
		_, err := in.handleWorkflowEnvelope(ctx, *settings, DeliveryRunKindPRChecks, payload)
		return false, err
	default:
		return false, nil
	}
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

// githubIntakeSubjects excludes raw CI copies and cipher's Event Streams, the kinds a reader
// gets only by naming them. Dispatch reads neither; its settlements and webhook deliveries have
// their own kinds. The subscription callback uses intakeKey to acknowledge unhandled subjects
// without decoding them, including when the durable uses its generation 2 wildcard fallback.
//
// The durable uses multi-filter consumers. The server version requirement is natsversion's
// (natsversion.FixedReleases).
var githubIntakeSubjects = contracts.GithubFiltersWithoutNamedOnly(contracts.GithubTopicPrefix + "*.*")

// intakeMessageTimeout bounds how long one envelope's own handling may take -- its GitHub calls
// (a pull request plus its commit pages, or a workflow run plus its jobs pages, each with this
// package's own bounded page retries) and its Postgres writes. A handler that runs past it is
// cancelled and logged, and acked for every failure but one: the five-minute reconcile is this
// package's catch-up mechanism, so one slow envelope must not hold the consumer. The one
// failure it does not cover is a deadline that falls on a pull request's head write, or on
// either of the reads before it, which leaves a head row no pass can offer (ErrHeadNotStored);
// that envelope is handed back instead, for the bounded number of redeliveries deliver allows.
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
// (bus.DispatchDeliveryDurable, one push consumer over githubIntakeSubjects), unless the deployed
// durable carries a higher generation (takeOverConfig). The server holds a backlog undelivered
// until a subscriber attaches, so a restart with events waiting loses none of them and none of
// them count against MaxAckPending in the meantime.
//
// It asks for new messages only (DeliverNewPolicy), which a take-over that creates the durable
// with no start recorded turns into an explicit start at the stream's next sequence (takeOver;
// takeOverStart says why the start is explicit): the first bind of a deployment that never had the
// durable must not hand the intake the stream's whole retained history, 72 hours of every GitHub
// event Envoy relays, none of which it ever processed. Its consumer generation is the job durable's
// too (jobConsumerConfig).
//
// A change to this config takes a new consumerConfigGeneration and a new row in
// TestTheConsumerConfigEqualsItsGenerationsPinnedRow. Its AckWait and MaxAckPending are tuning's,
// production's values outside tests.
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

// deliveryFallbackGeneration is the generation of the delivery durable's fallback config
// (deliveryFallbackConfig): generation 2, the last whose create names its filter in its subject.
const deliveryFallbackGeneration = 2

// deliveryFallbackConfig is config, the delivery durable's config a take-over would create it
// with, as generation 2 shipped it: one filter subject over all of GitHub's lane,
// notifications.github.>, in place of githubIntakeSubjects, stamped generation 2. A take-over
// creates the durable with it while the connection's grant refuses config (heldDurable.fallback),
// as a grant from before generation 3 does: it admits only a create that names its filter in its
// subject, and a consumer of several filter subjects is created on a subject naming none
// (natsgrant.Dispatch). Under it the durable hears the kinds a reader gets only by naming them too,
// the copies of CI deliveries and GitHub's Event Streams events, which the intake acknowledges
// unread (intakeKey wants no ci or stream subject), as it did at generation 2, and a reader of the
// durable's filters sees that it takes them. A build of generation 2 keeps such a
// durable as its own.
func deliveryFallbackConfig(config natsgo.ConsumerConfig) natsgo.ConsumerConfig {
	config.FilterSubject = contracts.GithubTopicPrefix + ">"
	config.FilterSubjects = nil
	config.Metadata = map[string]string{consumerGenerationKey: strconv.Itoa(deliveryFallbackGeneration)}
	return config
}

// consumerConfigGeneration is the generation of the intakes' consumer configs
// (deliveryConsumerConfig, jobConsumerConfig), stamped on each durable as its
// consumerGenerationKey metadata. A take-over that finds a durable of a higher generation
// creates it again, or keeps it, with the deployed config rather than this build's
// (takeOverConfig), so while two builds run, the older one never reverts what the newer one set.
const consumerConfigGeneration = 3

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
// retry, and a route error (a failed GitHub call, or that deadline passing) is caught up by the
// next reconcile pass rather than by NATS redelivery -- see the package doc comment. Some route
// errors are not, and are the cases below. The deadline is what makes the ack wait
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
// The messages below are also handed back, for as many deliveries as the bound allows,
// when their writes fail. One is a pull request's envelope whose head row could
// not be stored at all (ErrHeadNotStored, handlePullRequestEnvelope): no reconcile pass catches
// that up, because the passes read only the rows a write left unread (ListStalePullRequestHeads),
// so an acknowledged envelope loses that pull request's head, or the move of it, until its next
// event, and with it every `before_merge` result measured against it. The write claims the
// envelope's delivery in its own transaction before it writes anything (claimEffect,
// effectPullRequestHead), so a redelivery of an envelope whose write had in fact landed writes
// nothing, and one whose write did not land writes it whole. The next is a settlement of a pull
// request's checks whose issues could not be marked owed (errCheckStatesNotMarked,
// handleChecksEnvelope): no table stores an open head's CI run, so no other write marks the issues
// when a run concludes, and an acknowledged settlement leaves the state of a check CI proves as it
// was while its run went on, until some other write of the issue marks it. A redelivery of a
// settlement whose mark had in fact landed marks the issues a second time, which costs one settle
// that publishes nothing. Each is handed back with a delay (intakeDelivery.handBackOwn), and handed
// back now rather than at the stop: this message wants redelivering to this same process, which
// still holds the durable's hold and still routes that key to the one goroutine it is on. The
// delay is what keeps a failure that repeats from spinning: the write is the same write each time,
// so asking again within the second would buy nothing. The same delay and the same bound serve
// both (headWriteRedeliverAfter, headWriteMaxDeliveries): a mark is one statement, as a head write
// is.
//
// A push of a branch the importer could not take (errPushNotHandedOver, handlePushEnvelope) is
// handed back the same way, under the same bound: the importer's pass leaves a source a recent
// sync covers unread for an hour, so an acknowledged push would leave its source's model behind
// the branch for that hour. The importer recorded nothing for the push, and a redelivery runs the
// push's check of lost closes again (Attributor.LeaveClosedHeadsUnread).
//
// A failed mark of a base branch rewrite, creation or deletion (errWindowBasePushNotRecorded)
// is handed back under the same bound. A reconcile read cannot tell that a list became stale
// while the pull request's head and base branch name stayed the same.
//
// A merge, or a settlement of a merged head, whose final head's CI runs the intake could not keep
// (errMergedHeadCINotKept, keepMergedHeadCI) is handed back the same way, under the same bound:
// once the listener's record of the head expires nothing else holds those runs. A redelivery of a
// merge finds its head write claimed, so the head write writes and reads nothing for it
// (recordPullRequestHead); the merge's completion of a delivery row, for an author in the delivery
// population, then pages the pull request's commits itself, once, where the first delivery's head
// write would have handed it the messages. A redelivery of a settlement marks its issues again.
// Either then folds the record into the kept runs again, which writes nothing they hold already
// (RecordMergedHeadCI). The keep runs before the merge's completion, so a merge acknowledged at the
// bound writes no delivery row; the reconcile's merged-PR search writes it later
// (Reconcile.reconcileMergedPullRequests).
//
// A merge group event of a repository the merge-group cancel acts on whose record could not be
// written (errMergeGroupNotRecorded, recordMergeGroupCancel) is handed back the same way, under the
// same bound, and logged with its delivery GUID: nothing else records it, so an acknowledged
// envelope loses its group's cancel. A redelivery of an envelope whose record had in fact landed
// finds the event: it leaves an open event, and one decided cancelled or kept, as it stands, and
// opens again one decided failed or handed_off (cancel.RecordEvent).
//
// That hand-back is this process's own answer: handBackOwn admits it only while the hold
// covers the delivery subject and before stopping. If a stop starts between the checks,
// mayHandBack requires that NATS took the drain on a live link and that the bus reads the
// connection as up (natsConnected, bus.ConnectionUp).
// A withheld message remains outstanding for take-over, which keeps the durable or creates it at its ack floor.
// Outside stop the publish is attempted; a reconnecting link between attempts refuses it
// without buffering, logs at INFO and leaves it for intakeTuning.ackWait. A reconnect attempt
// holding nats.go's lock can delay the publish until the attempt ends.
//
// It is handed back a bounded number of times and then acknowledged, with an Error naming the
// envelope and the deliveries it spent (headWriteMaxDeliveries): a message handed back with a
// delay stays in the consumer's ack-pending set for the whole of that delay, so a write that
// fails the same way every time would hold one of the four in-flight slots
// (intakeMaxAckPending) for ever. The count is the server's own, read off the message
// (Msg.Metadata, NumDelivered), so it is the count of this envelope's deliveries and not of
// this process's attempts at it. A message carrying no such metadata is not a JetStream
// message, so no count can cap it; it is handed back rather than acknowledged, since the
// whole argument of this path is that nothing else makes that write, and a hand-back the ack
// wait bounds is the safer of the two answers.
//
// A failed GitHub authority application (errGitHubAuthorityNotApplied) retries after the same delay
// without a count cap. Acknowledging it would lose the event and let a stale PUBLIC decision serve a
// repository made private for up to its 24-hour visibility lifetime. This risk justifies keeping
// the in-flight slot that the head-write cap normally releases. Four events that never apply can
// therefore stop the intake. Each hand-back logs at WARN through headWriteMaxDeliveries, then at
// ERROR with the server's delivery count, subject, delivery GUID and error, stating that the event
// still holds an in-flight slot (logGitHubAuthorityHandBack). Delivery deduplication is part of the
// transaction, so retrying an application that committed cannot advance generations twice.
//
// handling is read from the delivery, which is also what says whether that hand-back may be
// made, and nothing else calls deliver.
func (in *Intake) deliver(d *intakeDelivery, message intakeMessage) {
	msg, handling := message.msg, d.handling
	// notStored requests a delayed hand-back for writes with the retry bound (notStoredHandBack),
	// including a base branch invalidation (errWindowBasePushNotRecorded).
	// Authority failures follow the uncapped WARN/ERROR rule above. Every other path acknowledges.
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
			"dispatch delivery: the CI runs of a merged pull request's final head could not be kept in the deliveries allowed; acknowledging the envelope, whose head's kept runs lack its record until a later settlement of the head folds it in, and whose merge's delivery row waits for the reconcile's merged-PR search",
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

// notStoredHandBack reports whether deliver hands msg back, an envelope whose write failed with
// err (ErrHeadNotStored, errMergeGroupNotRecorded, errCheckStatesNotMarked, errPushNotHandedOver,
// errMergedHeadCINotKept, errWindowBasePushNotRecorded). It returns false after the delivery bound
// (headWriteMaxDeliveries), logging ERROR, and true before then, logging WARN. In both lines,
// fields follow the subject.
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

// logGitHubAuthorityHandBack logs an uncapped authority retry using deliver's WARN/ERROR rule.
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

// headWriteRedeliverAfter is how long NATS waits before handing back an envelope whose pull
// request's head row, or whose merge group event's record for the merge-group cancel, could not be
// stored (deliver). It is not zero because the write that
// failed is the same write each time: a plain Nak would have the server redeliver at once, and
// a database that is refusing writes would then spin the consumer against it as fast as the
// round trip allows.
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

// headWriteMaxDeliveries is how many deliveries one envelope whose head row, or merge group
// record, could not be stored gets before deliver acknowledges it and logs the loss. A merge
// group record is held to the same cap for the same reasons; the reasoning below is the head
// row's, which it was measured for. Without it there is no bound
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
// that is every delivery the intake allows a head write, a merge group record, or a settlement's
// mark, to fail in (allowed, its headWriteMaxDeliveries), writing a metadata read that fails to
// logger, the intake's.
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

// errCheckStatesNotMarked marks a settlement of a pull request's checks whose issues could not be
// marked owed (handleChecksEnvelope). No table stores an open head's CI run, so a run that
// concluded changes no row a trigger marks, and the settlement's mark is the only write that tells
// the check states settler to read the record again: deliver hands such an envelope back for
// redelivery rather than acknowledge it, as it hands back one whose head row was not stored.
var errCheckStatesNotMarked = errors.New("the check states of the issues holding the settled pull request were not marked owed")

// handleChecksEnvelope processes one `kind:"checks"` envelope: the settlement the listener's CI
// summary loop publishes once every check run of a commit of a pull request has finished
// (cistore). It marks the check states owed of every issue that holds the pull request open --
// the issue its head row is attributed to, and each issue whose link names it --
// (check_states_owe_pull_request), in a statement of its own, whose commit wakes the check states
// settler, which reads the listener's record of each head again and publishes each state that
// changed. The settlement's own fields decide nothing past the pull request it names, since any
// caller of the listener's publish route can put an envelope here, and a mark only asks for a
// computation Dispatch makes from the record.
//
// The pull request is named by the repository the envelope names, and
// check_states_owe_pull_request reads the one row of the pull request that wins across the case
// spellings of that repository: a pull request whose winning row is not open, or that no issue
// holds, has no state to change, and nothing is marked. A parent's pull request read through that
// repository (read_via), whose row is keyed under the parent while the fork's runs of its head
// name it under the fork, is marked too (settledPullRequestOwed). A failure of the mark is
// errCheckStatesNotMarked, which deliver hands back; a number that does not parse is not, since
// every delivery of the envelope carries it.
//
// Where Dispatch holds the pull request merged at the settled commit, its final head, the
// settlement then folds the listener's record of that head into the runs Dispatch keeps of it
// (keepMergedHeadCI, RecordMergedHeadCI). That catches a run that finished before the merge whose
// webhook or settlement arrived after it, and a run that ends, or is rerun, after the merge while
// the bucket still holds the head's record: GitHub names only open pull requests on a check run,
// so such a delivery names none, and the listener writes it onto every record it holds of that
// commit (contracts.GithubCIUnattributed, cistore's RecordHeld), which re-arms the record and
// settles it again. Once the record has left the bucket, such a run reaches no record and no
// settlement. The fold keeps the higher-ranked of two copies of a run, so a repeat writes nothing,
// and the keep claims no effect of the delivery. A failure to keep them is errMergedHeadCINotKept,
// which deliver hands back as well. It reads no setting, so it marks and keeps with no settings
// saved as well, and it makes no call to GitHub.
func (in *Intake) handleChecksEnvelope(ctx context.Context, payload map[string]string) error {
	number, err := strconv.Atoi(payload["number"])
	if err != nil {
		return fmt.Errorf("checks envelope: malformed number %q: %w", payload["number"], err)
	}
	repo := payload["repo"]
	if _, err := in.pool.Exec(ctx, settledPullRequestOwed, repo, number); err != nil {
		return fmt.Errorf("%w: %s#%d: %w", errCheckStatesNotMarked, repo, number, err)
	}
	return in.keepMergedHeadCI(ctx, repo, number, payload["sha"], mergedHeadSourceSettlement)
}

var settledPullRequestOwed = recordedPullRequestOwed("true")

// markOpenHeadsOwed marks owed the check states of every issue that holds an open pull request,
// attributed (its head row's issue) or linked (a link of the issue names it, in any case of its
// repository's name), once each: the backfill migration's set
// (20261206090025_check_states_backfill). Each take-over of the delivery durable runs it before it
// changes the durable (heldDurable.beforeTakeOver), and the CI record watch at each attach, after
// its watch has started (recordWatch.watch). Either covers the writes of the CI record no watch
// and no intake of this process read: a settlement a holder before acknowledged with no mark, as a
// build before these marks does, and a write of the record made while no watch ran. Its cost is
// one settle of each such issue; a settle that finds a state unchanged publishes nothing.
//
// It walks the open heads in key order, openHeadsSlice of them to a statement (markOpenHeadsSlice),
// so no statement grows with the census: one statement over every open head and every link read
// each link through a regular expression and took about 2 s at 10,000 open heads and 100,000
// links. A head written behind the walk marks its own issues (check_states_owe_pull_request).
func markOpenHeadsOwed(ctx context.Context, pool *store.Pool) error {
	return markOpenHeadsOwedBy(ctx, pool, openHeadsSlice)
}

// openHeadsSlice is how many open heads one statement of markOpenHeadsOwed reads, with the links
// that name them, through indexes. A slice of 50 touches at most about 800 pages, its marks
// included: under 0.6 s even where each is a cold read at the 0.687 ms the transaction recipe
// charges one (TestEachSliceOfTheOpenHeadsMarkStaysWithinItsBound).
const openHeadsSlice = 50

// markOpenHeadsOwedBy is markOpenHeadsOwed with slice open heads to a statement. Each statement
// marks only the issues no slice before it marked, so the walk marks each issue once, as one
// statement over every head would.
func markOpenHeadsOwedBy(ctx context.Context, pool *store.Pool, slice int) error {
	afterRepo, afterNumber := "", 0
	marked := []string{}
	for {
		var lastRepo string
		var lastNumber int
		var issues []string
		err := pool.QueryRow(ctx, markOpenHeadsSlice, afterRepo, afterNumber, slice, marked).Scan(&lastRepo, &lastNumber, &issues)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mark the check states of the issues holding open pull requests past %s#%d owed: %w", afterRepo, afterNumber, err)
		}
		marked = append(marked, issues...)
		afterRepo, afterNumber = lastRepo, lastNumber
	}
}

// markOpenHeadsSlice marks owed, in issue key order, the issues that hold the open heads past
// ($1, $2) in key order, $3 of them at most, attributed or linked, except those in $4, and answers
// the last of those heads and the issues it marked; it answers no row past the last open head. A
// link names a head where its address in lower case is the head's (issue_external_links_url_lower)
// and it reads as a pull request's address (pullRequestURLPattern), which is the backfill's match:
// that address's repository is the head's in lower case (check_states_repo_spellings) and its
// number the head's.
const markOpenHeadsSlice = `
	with slice as (
	  select h.repo, h.number, h.issue_key from pull_request_heads h
	  where h.state = 'open' and (h.repo, h.number) > ($1::text, $2::integer)
	  order by h.repo, h.number
	  limit $3
	),
	owed as (
	  select s.issue_key from slice s where s.issue_key is not null
	  union
	  select l.issue_key
	  from slice s
	  join issue_external_links l on lower(l.url) = 'https://github.com/' || lower(s.repo) || '/pull/' || s.number
	  where (regexp_match(l.url, '` + pullRequestURLPattern + `'))[2] not in ('.', '..')
	),
	marked as (
	  select o.issue_key, check_states_owe(o.issue_key)
	  from owed o
	  where not exists (select 1 from unnest($4::text[]) earlier (issue_key) where earlier.issue_key = o.issue_key)
	  order by o.issue_key
	)
	select final_head.repo, final_head.number, coalesce((select array_agg(m.issue_key order by m.issue_key) from marked m), '{}')
	from (select repo, number from slice order by repo desc, number desc limit 1) final_head`

// handlePullRequestEnvelope processes one `kind:"pr"` envelope. Every action — opened,
// synchronize, reopened, edited and closed — records the pull request's head first
// (recordPullRequestHead, pull_request_heads.go), for any author and any repository, since a
// check result is measured against that head. A `synchronize` also records the head its push
// replaced, and a `reopened` starts a new open lifetime of the pull request (envelopeHeadMove).
// A head write that could not be made at all is handed back (delivery.ErrHeadNotStored): nothing
// else repairs a head row that write did not reach, since the reconcile's passes read only the
// rows a write left unread, and the write claims the envelope's delivery in its own transaction
// before it writes anything (claimEffect, effectPullRequestHead), so the redelivery writes the head
// whole where the failed attempt wrote nothing, and nothing where that attempt had in fact landed.
// That covers the write itself and the read of Postgres before it, the attribution.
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
// committed, in a transaction of its own, and before the settings guard, so it keeps with no
// settings saved as well. It claims no effect of the delivery: it folds the record into what is kept
// (RecordMergedHeadCI), so a redelivery writes nothing kept already. A failure to keep them is
// errMergedHeadCINotKept, which deliver hands back under the head write's bound; the redelivery
// finds the head write claimed, so it writes and reads nothing for the head (recordPullRequestHead).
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
	if payload["action"] == "closed" {
		if err := in.keepMergedHeadCI(ctx, repoFull, number, payload["head_sha"], mergedHeadSourceMerge); err != nil {
			return false, err
		}
	}
	if settings == nil || payload["action"] != "closed" || payload["merged"] != "true" {
		return false, nil
	}
	author := payload["author"]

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

	fetched, fetchErr := FetchPullRequest(ctx, in.clock, in.github, owner, repo, number)
	if fetchErr != nil {
		// The population/task-label decision needs the fetch (labels aren't in the webhook
		// payload); without it we cannot tell whether this PR belongs in the population at all,
		// so nothing is written here. The reconcile's merged-PR search will find and complete
		// this PR on its own within five minutes.
		return false, fmt.Errorf("complete merged PR %s#%d: %w", repoFull, number, fetchErr)
	}
	if fetched.MergedAt == nil {
		return false, fmt.Errorf("merged-PR envelope for %s#%d, but GitHub reports it unmerged", repoFull, number)
	}

	raw := RawPullRequest{Repo: repoFull, Number: number, Title: fetched.Title, Author: fetched.Author, Labels: fetched.Labels, MergedAt: *fetched.MergedAt}
	isPopulation, err := IsPopulationPR(raw, *settings, liveIntakeWindow())
	if err != nil {
		// IsTaskPR's "neither label" error: a deploy-repo PR GitHub's own classifier workflow has
		// not labelled yet. Surfaced, not guessed; the reconcile retries this PR's label on its
		// next pass.
		return false, fmt.Errorf("classify %s#%d: %w", repoFull, number, err)
	}
	if !isPopulation {
		return false, DeletePullRequest(ctx, in.pool, repoFull, number)
	}

	if err := in.attributor.completePullRequest(ctx, in.clock, in.pool, in.github, owner, repo, repoFull, number, fetched, messages); err != nil {
		return false, err
	}
	return true, nil
}

// envelopeHeadMove is what a `pull_request` envelope's payload says of how the pull request
// reached the head it carries, for its head write (PullRequestHead.Before, Reopened): before is
// the head a `synchronize` push replaced, the envelope's `before`, which the listener copies from
// the webhook on that action alone (contracts' githubPayload); and reopened is whether the action
// is `reopened`. Every other action says neither, and so does a `synchronize` whose `before` is no
// whole commit, or GitHub's zero commit, which names no head.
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
// would record its sessions and commit-message keys short for good. The row stays as it was
// (still partial, for reconcile's own caller; unwritten, for intake's, whose merged-PR search then
// finds it), so the next pass retries the whole completion. A rate limit comes back as the
// *githubapp.RateLimitError, which stops reconcile's batch.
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
// field (head SHA, timing, conclusion, URL, PR number) comes from FetchWorkflowRun's own answer,
// never trusted from the envelope directly -- an Envoy /v1 bearer (any agent session) can publish
// an arbitrary envelope naming any repo/run_id/conclusion/timing, and this is the one place a
// forged value could otherwise rewrite a real run's stored facts. A run row is written whatever
// its current state (so an in-progress run appears before it concludes, per CONTRACT.md); jobs
// are fetched and written only once GitHub reports the run concluded. It reports whether it stored
// the run, with or without its jobs.
func (in *Intake) handleWorkflowEnvelope(ctx context.Context, settings DeliverySettings, kind DeliveryRunKind, payload map[string]string) (wrote bool, err error) {
	if payload["kind"] != "workflow" {
		return false, nil
	}
	repoFull := payload["repo"]
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, err
	}
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return false, fmt.Errorf("workflow envelope: malformed run_id %q: %w", payload["run_id"], err)
	}

	fetched, err := FetchWorkflowRun(ctx, in.clock, in.github, owner, repo, runID)
	if err != nil {
		return false, fmt.Errorf("verify run %d against GitHub: %w", runID, err)
	}

	if err := UpsertRun(ctx, in.pool, StoredRun(repoFull, kind, fetched)); err != nil {
		return false, fmt.Errorf("upsert run %d: %w", runID, err)
	}

	if fetched.CompletedAt == nil {
		return true, nil
	}
	fetchedJobs, err := ListWorkflowRunJobs(ctx, in.clock, in.github, owner, repo, runID)
	if err != nil {
		// The run row is already written; the reconcile's own run listing fetches this run's
		// jobs too and will complete them.
		return true, fmt.Errorf("fetch jobs of run %d: %w", runID, err)
	}
	jobs := RunJobs(repoFull, runID, fetchedJobs, settings.Production())
	return true, UpsertRunJobs(ctx, in.pool, repoFull, runID, fetched.RunAttempt, jobs, JobsComplete(jobs))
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
// A page is read whole and only its messages are decoded.
const commitPageLimit = 16 << 20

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
