// Reconcile (LEGION-567): the five-minute GitHub-App pass that backfills 28 days on first run and
// catches whatever intake's NATS consumer missed, through the same upserts intake uses -- so
// "reconcile catches a missed event" is provable as "reconcile and intake write through the same
// store functions", never two implementations that can drift. Shares its jittered-ticker loop
// with architecture.Run via duty.RunJittered (idle without GitHub App credentials, same shape as
// architecture.Importer and Intake).
package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReconcileInterval is the longest reconcile waits after a pass before it re-imports GitHub facts
// again: each wait is more than 0.9 of it and at most it (duty.RunJittered). The Delivery page's
// freshness row promises a missed event appears "by the next five-minute reconcile".
const ReconcileInterval = 5 * time.Minute

// BackfillWindow is how far back the first reconcile pass imports, per the issue's "28-day
// backfill on first run".
const BackfillWindow = 28 * 24 * time.Hour

// reconcileOverlap extends every pass but the first back past its own last run, so a merge or run
// GitHub's search/listing index was still catching up on at the previous pass's boundary is not
// permanently missed. The shared upsert makes re-reading anything in the overlap a no-op, not a
// duplicate.
const reconcileOverlap = time.Hour

// PullRequestCloses is the close of stale pull requests (package prclose), which a pass runs after its head refresh.
type PullRequestCloses interface {
	ClosePass(ctx context.Context, now time.Time) error
}

// Reconcile wires the reconcile ticker (five minutes unless TickEvery shortens it) to the
// database, the GitHub App client and the event broker the issue.deployed events go through
// (RecordDeployedEvents). A nil GitHub client (no App credentials) leaves it idle, exactly like
// architecture.Importer and Intake.
type Reconcile struct {
	pool       *store.Pool
	github     *githubapp.Client
	events     *events.Broker
	attributor *Attributor
	// branches answers whether a deploy's commit holds a merge, from commit_holds or GitHub
	// (reconcileDeployAttribution).
	branches *Branches
	prCloses PullRequestCloses
	atStart  bool
	interval time.Duration
	// gitHubReads is what RecordGitHubReads set: each leased pass's attempt at reading GitHub
	// goes through it, and nil records nothing.
	gitHubReads githubreads.Recorder
	// clock is what a pass reads its moment from (runOnce, and Run's first pass at its start),
	// the moment the pass stamps on its success (RecordReconcileSuccess) and on each head row it
	// refreshes or marks checked, and every window it reads ends at, and what every GitHub page
	// read of a pass waits on between its tries (readGitHubPage): clock.Real, which NewReconcile
	// gives it, and a test's clocktest.Fake, set before the pass, which names the pass's moment and
	// on which a page GitHub answered its own timeout is asked again only once the test moves the
	// fake past the wait before it.
	clock reconcileClock
	// parentReadEvery is what ReadParentPullRequestsEvery set, zero for ParentPullRequestReadEvery.
	parentReadEvery time.Duration
	// buildCommit is the commit this process serves (ServesBuild), "" for an unstamped build: the
	// move of the parent pull requests runs only while every live process serves it
	// (processes.EveryLiveServes, moveParentPullRequests).
	buildCommit string
	// log is where the pass writes each recovered_by_search line (logRecovered) and where the parent
	// pull requests step writes its lines: slog.Default where nil, as NewReconcile leaves it, and a
	// test's logger where it reads those lines (logger).
	log *slog.Logger
}

// reconcileClock is the part of a clock a reconcile pass reads: its moment (Now), and the waits of
// its page reads (pageClock). A narrowing of clock.Clock.
type reconcileClock interface {
	pageClock
	Now() time.Time
}

// NewReconcile builds a Reconcile, which attributes pull requests and keys their head rows with
// attributor, the process's Attributor, and whose passes read their moment, and whose page reads
// wait between their tries, on the real clock.
func NewReconcile(pool *store.Pool, github *githubapp.Client, broker *events.Broker, attributor *Attributor) *Reconcile {
	return &Reconcile{pool: pool, github: github, events: broker, attributor: attributor, branches: &Branches{}, clock: clock.Real()}
}

// ClosePullRequests sets the close step. A nil closer leaves the step off.
func (r *Reconcile) ClosePullRequests(c PullRequestCloses) *Reconcile {
	r.prCloses = c
	return r
}

// ServesBuild names the commit this process serves, which the move of the parent pull requests
// waits for every live process to serve (processes.EveryLiveServes). An unstamped build names ""
// (or never calls it), which is one build with every other unstamped process and not with a
// stamped one.
func (r *Reconcile) ServesBuild(commit string) *Reconcile {
	r.buildCommit = commit
	return r
}

// FirstPassAtStart makes Run run one pass as it starts, before its jittered ticks, for an
// end-to-end test that must see a pass inside its window (DISPATCH_TEST_RECONCILE_AT_START, under
// the test hooks). The pass takes the lease for the period its start falls in, as any tick's does:
// a bucket of duty.LeasePeriod of the tick interval, aligned to the epoch. The first jittered tick
// comes within one tick interval of the start, so it can land in that bucket and find it served.
// A deployment never sets it: the jitter is what keeps a restart from stampeding GitHub.
func (r *Reconcile) FirstPassAtStart() *Reconcile {
	r.atStart = true
	return r
}

// TickEvery makes Run tick on interval rather than ReconcileInterval, for an end-to-end test
// whose window is seconds rather than minutes (DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL, under
// the test hooks). A non-positive interval leaves the default in place. A deployment never sets
// it: five minutes is what the Delivery page's freshness row promises.
func (r *Reconcile) TickEvery(interval time.Duration) *Reconcile {
	r.interval = interval
	return r
}

// RecordGitHubReads makes each leased pass record its attempt at reading GitHub through record,
// as the newest attempt of githubreads.DeliveryReconcile, which GET /healthz answers: whether a
// GitHub read of the pass failed, and the first failure. Without it a pass records nothing.
func (r *Reconcile) RecordGitHubReads(record githubreads.Recorder) *Reconcile {
	r.gitHubReads = record
	return r
}

// tickInterval is the longest the loop waits between two ticks, ReconcileInterval unless TickEvery
// shortened it: each wait is more than 0.9 of it and at most it (duty.RunJittered). The lease
// period one pass takes is duty.LeasePeriod of it, shorter than any of those waits, so a lone
// loop's tick is never refused as a period its own last pass served. A period of the tick interval
// itself would refuse a tick that came less than an interval after the one before whenever both
// fell in one bucket. And the period must follow the tick interval: duty.Exclusive refuses a pass
// whose period another pass already served, so a loop ticking every second under five-minute lease
// periods would run one pass and then be refused for five minutes.
func (r *Reconcile) tickInterval() time.Duration {
	if r.interval > 0 {
		return r.interval
	}
	return ReconcileInterval
}

// HasApp reports whether the GitHub App credentials needed to do any work are configured.
func (r *Reconcile) HasApp() bool {
	return r != nil && r.github != nil
}

// deliveryReconcileLease names the lease one reconcile pass runs under. Every pass searches and
// lists GitHub against one installation's rate limit - a backfill is tens of thousands of
// requests - so N processes reconciling is N times those calls for one result.
const deliveryReconcileLease = "delivery-reconcile"

// Run repairs missing delivery facts at ReconcileInterval using duty.RunJittered. The first
// scheduled tick is jittered within one interval even when FirstPassAtStart adds an immediate
// pass before the loop. TickEvery can override the interval for a test. A server without App
// credentials logs once and stops.
//
// Each pass takes deliveryReconcileLease with duty.LeasePeriod of the effective interval.
// It refreshes only unread or old-attribution head rows (ListStalePullRequestHeads), and never a
// row with a read_via, which the parent pull requests step reads instead, under its own caller
// kind. After the head pass the parent pull requests step runs (ReadParentPullRequests), whatever
// the settings say: it reads each open pull request of a fork's parent that Dispatch learned from
// the fork's commit and keeps under the parent (pull_request_heads.read_via), once its last read
// is an hour old (ParentPullRequestReadEvery), at most 50 a pass, with the fork's installation
// token, since no event of the parent reaches Dispatch; one whose read failed is stamped and read
// again an hour on. It also reads, once, each merged such row that no read has stamped, which a
// read-through leaves where its attribution was incomplete; a merged row a read has stamped, and a
// closed one, is never read again, so a raised attribution rule judges no such merged row again.
// Before it reads, and only while every live process serves this build
// (processes.EveryLiveServes, which takes an unstamped build's empty commit as one build with
// every other unstamped process), it moves to the parent's key each row the release before keyed
// under the fork, whose url names a pull request of the repository GitHub names as the fork's
// parent and whose head a read with the fork's token shows lives in the fork; a row that names
// another repository and is no parent's (another fork's pull request, a transfer, a rename to a
// repository the App is not installed on) stays where it is, named once a process at WARN, and a
// move that fails is logged at WARN and noted on the pass's attempt, holds back no other row, and
// does not fail the pass. Its calls count under the caller kind parent_pull_requests, and it logs
// one `dispatch delivery: parent pull requests pass` line where it moved or read anything.
// DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY replaces the hour for an end-to-end test, and a
// deployment never sets it (ReadParentPullRequestsEvery). Then it calls the optional stale-PR
// closer (PullRequestCloses.ClosePass) under the same lease. None of the three steps needs
// delivery settings or the deploy repository permission check. The remaining deployment-timeline
// work needs both (runOnce).
func (r *Reconcile) Run(ctx context.Context, leases duty.Leases) {
	if r.atStart && r.HasApp() {
		r.leasedPass(ctx, leases, r.clock.Now())
	}
	duty.RunJittered(ctx, r.tickInterval(), func() bool {
		if r.HasApp() {
			return false
		}
		slog.Info("dispatch delivery: no GitHub App key — the reconcile is idle")
		return true
	}, func(ctx context.Context, due time.Time) { r.leasedPass(ctx, leases, due) })
}

// leasedPass runs one reconcile pass under the lease, for the tick due at due. Its period is
// duty.LeasePeriod of the interval this loop ticks on (tickInterval).
func (r *Reconcile) leasedPass(ctx context.Context, leases duty.Leases, due time.Time) {
	duty.Exclusive(ctx, nil, leases, deliveryReconcileLease, due, duty.LeasePeriod(r.tickInterval()), r.runOnce)
}

// runOnce refreshes pull request heads, then reads the parent pull requests
// (ReadParentPullRequests), then runs the close step if enabled. Where delivery is configured, it
// also checks permissions (so a missing Actions or Pull-requests read grant is named, never
// confused with a transient failure), searches for merged pull requests, reads the deploy and
// PR-checks workflows' runs and jobs, and completes any partial rows.
// Each windowed step keeps its own progress (delivery_reconcile_progress), so a step that
// fails part way through resumes where it stopped
// rather than restarting its whole window: a 28-day backfill of a busy deploy repository is tens
// of thousands of GitHub requests, well past one installation's hourly rate limit, so no single
// pass can finish one and a pass that forgets what it did could never converge. last_reconcile_at
// advances ONLY when every step that ran succeeded; any failure (a missing permission, a rate
// limit, any other GitHub or store error) is recorded by name in last_error instead, and the
// previous last_reconcile_at is left untouched -- so the freshness row can never report a healthy
// timestamp for a pass that silently did nothing.
//
// The head pass (reconcilePullRequestHeads) runs first and whatever the settings say.
// pull_request_heads is not delivery's own table: it is what a recorded check result's commit
// is compared with (api/results_comparison.go), and that reader is served in every deployment,
// delivery configured or not, so a deployment with no delivery settings refreshes its heads
// and a result recorded at a head a later push replaced stands at no basis there too. It is
// outside the deploy repository's permission check for the same reason: that check asks about
// the deploy repository's Actions and Pull-requests grants, while the head pass reads each
// row's own repository with that row's own token. The parent pull requests step
// (ReadParentPullRequests) follows it, whatever the settings say, for the same reason: it moves
// the rows of a fork's parent's pull requests to the parent's key and reads each open one on its
// timer, the one read such a row ever gets.
//
// The close step reads those same rows, so it runs after the refresh whatever the settings say.
// The close logs a missing pull_requests: write grant each pass without failing the pass.
// A person must grant that permission. Waiting for the grant is not a failed read and does not
// leave last_reconcile_at or the Delivery page's freshness row stale.
//
// Every other step stays gated on the settings and on that check, in that order: the merged
// pull-request search, the partial rows, both workflows' runs, the runs backfills, the
// attribution of stored pull requests and RecordDeployedEvents all read a setting (the
// population, the deploy repository, its workflow paths) or run against the deploy repository's
// own grants.
//
// The intake's NATS consumer follows the same split: it binds its durable and writes every
// `pull_request` envelope's head row whatever the settings say, and hands its delivery-timeline
// work to the settings (Intake.Run, route). Its first bind starts at the stream's next sequence,
// so turning the intake on hands it none of the stream's 72-hour retained history
// (heldDurable.takeOver, takeOverStart).
//
// It is the pass the lease runs (leasedPass), so it is one attempt at reading GitHub
// (githubreads), recorded through RecordGitHubReads' recorder when it ends: the GitHub client
// notes on it each request and each failure no caller takes as data, and the pass notes each part
// of its read it gives up on an answer the client leaves to it: the permission check, a step that
// reads GitHub and fails (recordRead), and a row of such a step it logs and skips
// (reconcilePullRequestHeads, attributeHead, completePartialPullRequest, readAttributionInputs).
// An answer a step takes as data is no failure, and neither are the steps that read no GitHub nor
// the runs backfills, which never fail the pass (the client still notes what they meet). It is
// recorded on the context the lease handed the pass, so a pass this process's shutdown cut short
// records nothing. Begin also names the read as the caller kind its calls to GitHub are counted
// under, for the rate reading.
func (r *Reconcile) runOnce(ctx context.Context) {
	caller := ctx
	ctx, attempt := githubreads.Begin(ctx, githubreads.DeliveryReconcile)
	defer githubreads.Finish(caller, attempt, r.gitHubReads, nil)
	now := r.clock.Now()
	headErr := r.reconcilePullRequestHeads(ctx, now)
	parentErr := r.ReadParentPullRequests(ctx, now)
	// The intake records the effects of each delivery it applies whether or not delivery is
	// configured (a pull request's head among them), so their prune runs beside the head pass,
	// ahead of every step the settings gate. A failure is logged, and the next pass prunes again.
	if _, err := PruneAppliedDeliveries(ctx, r.pool, now.Add(-AppliedDeliveriesKept)); err != nil {
		slog.Error("dispatch delivery: prune the applied deliveries", "error", err)
	}
	var closeErr error
	if r.prCloses != nil {
		closeErr = r.prCloses.ClosePass(ctx, now)
	}
	// Before record exists, the head refresh, the parent pull requests step and the close step
	// cannot add their failures to last_error. If GetSettings fails, there is no readable
	// delivery_settings row. If the deploy_repo split or permission check fails, r.fail records the
	// failure that ended the pass. In either case, log the three steps' failures and note them on
	// the GitHub-read attempt, as recordRead does.
	logEarlyFailures := func() {
		for _, step := range [...]struct {
			name string
			err  error
		}{
			{"reconcile pull request heads", headErr},
			{"reconcile parent pull requests", parentErr},
			{"close pull requests", closeErr},
		} {
			if step.err != nil {
				slog.Error("dispatch delivery: "+step.name, "error", step.err)
				githubreads.NoteFailuref(ctx, "%s: %w", step.name, step.err)
			}
		}
	}
	settings, err := GetSettings(ctx, r.pool)
	if err != nil {
		logEarlyFailures()
		if errors.Is(err, ErrNoSettings) {
			slog.Info("dispatch delivery: delivery is not configured — its steps are idle and the pull request head pass has run")
			return
		}
		slog.Error("dispatch delivery: read settings for reconcile", "error", err)
		return
	}
	production := settings.Production()
	owner, repo, err := refs.SplitGitHubRepo(settings.DeployRepo)
	if err != nil {
		logEarlyFailures()
		slog.Error("dispatch delivery: deploy_repo setting", "error", err)
		r.fail(ctx, err)
		return
	}

	// Checked first among the steps the settings gate and named distinctly from every other
	// failure below: a missing Actions or Pull-requests permission would otherwise fail every
	// GitHub call those steps make in exactly the same shape as a transient 5xx, which this
	// slice's acceptance bar (LEGION-567) requires surfacing loudly and by name, not folding into
	// a generic fetch failure.
	if _, err := r.github.DeliveryPermissions(ctx, owner, repo); err != nil {
		logEarlyFailures()
		slog.Error("dispatch delivery: GitHub App permission check", "error", err)
		// The App not installed on the deploy repository, or lacking a grant, is an answer the
		// client leaves to its caller, and it ends every step below: the pass notes it.
		githubreads.NoteFailure(ctx, err)
		r.fail(ctx, err)
		return
	}

	searchScope := searchProgressScope(settings)

	var failures []string
	record := func(step string, err error) {
		if err == nil {
			return
		}
		slog.Error("dispatch delivery: "+step, "error", err)
		failures = append(failures, fmt.Sprintf("%s: %s", step, err))
	}
	// recordRead is record for a step that reads GitHub: its failure gives up part of the pass's
	// read, which the pass's attempt notes as well, whatever failed inside the step (a database
	// error inside a step that reads GitHub ends that read too). The two steps that read no
	// GitHub, the attribution of stored pull requests and the issue.deployed events, go through
	// record alone.
	recordRead := func(step string, err error) {
		if err != nil {
			githubreads.NoteFailuref(ctx, "%s: %w", step, err)
		}
		record(step, err)
	}

	recordRead("reconcile merged pull requests", r.reconcileMergedPullRequests(ctx, settings, searchScope, now))
	recordRead("reconcile partial pull requests", r.reconcilePartialPullRequests(ctx))
	// The head refresh, the parent pull requests step and any close step ran before the settings
	// were read. Record their failures here so last_error names the steps in this list's order.
	recordRead("reconcile pull request heads", headErr)
	recordRead("reconcile parent pull requests", parentErr)
	recordRead("close pull requests", closeErr)
	// jobs counts both workflow steps' jobs reads, which the pass logs once below, so the log shows
	// how many jobs requests a pass made and how many the stored jobs spared it.
	var jobs jobReads
	recordRead("reconcile deploy workflow runs", r.reconcileWorkflow(ctx, owner, repo, settings.DeployRepo, settings.DeployWorkflowPath, DeliveryRunKindDeploy, production, now, &jobs))
	if settings.PRChecksWorkflowPath != settings.DeployWorkflowPath {
		recordRead("reconcile PR-checks workflow runs", r.reconcileWorkflow(ctx, owner, repo, settings.DeployRepo, settings.PRChecksWorkflowPath, DeliveryRunKindPRChecks, production, now, &jobs))
	}
	slog.Info("dispatch delivery: reconcile workflow run jobs", "jobs_read", jobs.read, "jobs_skipped", jobs.skipped)
	// The runs backfills log and resume their own failures and never reach record(): a rate limit
	// one meets must not hold last_reconcile_at or set last_error while every regular step
	// succeeded. Each walks at most backfillWindowsPerPass hours a pass. The created_at backfill
	// reads deploy runs alone, since only the reads of deploy runs (a window's apply runs and their
	// bound, firstShipCompletion) read a run's creation.
	r.backfillRuns(ctx, backfillStep(DeliveryRunKindDeploy), owner, repo, settings.DeployRepo, settings.DeployWorkflowPath, DeliveryRunKindDeploy, production, now)
	if settings.PRChecksWorkflowPath != settings.DeployWorkflowPath {
		r.backfillRuns(ctx, backfillStep(DeliveryRunKindPRChecks), owner, repo, settings.DeployRepo, settings.PRChecksWorkflowPath, DeliveryRunKindPRChecks, production, now)
	}
	r.backfillRuns(ctx, createdAtBackfillStep, owner, repo, settings.DeployRepo, settings.DeployWorkflowPath, DeliveryRunKindDeploy, production, now)
	// The attribution backfill runs last, within its own call budget: it is the one step whose
	// work can wait a pass, so the timeline's own facts take the rate limit first.
	recordRead("read attribution inputs of stored pull requests", r.reconcileAttributionInputs(ctx))
	if changed, err := r.attributor.AttributePullRequests(ctx, r.pool, r.events, AttributionResolveBatch); err != nil {
		record("attribute stored pull requests", err)
	} else if changed > 0 {
		slog.Info("dispatch delivery: attributed stored pull requests", "changed", changed)
	}
	// The production deploys this pass's runs reached, then the attribution of merged pull
	// requests to the deploys whose commits hold their merges, within its own allowance of calls,
	// so a deploy recorded here can be attributed in the same pass.
	if _, err := RecordProductionDeploys(ctx, r.pool, r.events, settings); err != nil {
		record("record production deploys", err)
	}
	recordRead("attribute merged pull requests to deploys", r.reconcileDeployAttribution(ctx))
	// Last, over everything this pass stored and what intake stored since the previous one: the
	// issue.deployed of every pull request whose deploy is now attributed. Its failure is the
	// pass's, so last_error names it, and the rows it did not reach wait for the next pass.
	if written, err := RecordDeployedEvents(ctx, r.pool, settings, r.events); err != nil {
		record("record issue.deployed events", err)
	} else if written > 0 {
		slog.Info("dispatch delivery: recorded issue.deployed", "events", written, "by", "reconcile")
	}

	if len(failures) > 0 {
		r.fail(ctx, errors.New(strings.Join(failures, "; ")))
		return
	}
	if err := RecordReconcileSuccess(ctx, r.pool, now); err != nil {
		slog.Error("dispatch delivery: record reconcile success", "error", err)
	}
	// The change log keeps a day (ChangeRetention): a page away longer reads its window once. A
	// failed prune leaves the rows for the next pass and fails nothing else.
	if _, err := PruneChanges(ctx, r.pool); err != nil {
		slog.Error("dispatch: delivery prune changes failed", "error", err)
	}
}

// maxLastErrorLength bounds what fail() writes to delivery_settings.last_error: a reconcile pass
// with many failing items (every rate-limited run in a reconcileWorkflow pass before Rev's
// probe-driven stop-at-first-rate-limit fix, 197 of 200 requests, each contributing its own
// error text) could otherwise grow this column without bound. Generous enough to still name
// several distinct failures, not just one.
const maxLastErrorLength = 4000

// fail records a reconcile pass's failure reason in delivery_settings.last_error without
// advancing last_reconcile_at (RecordReconcileError's own contract).
func (r *Reconcile) fail(ctx context.Context, cause error) {
	message := cause.Error()
	if len(message) > maxLastErrorLength {
		message = message[:maxLastErrorLength] + fmt.Sprintf(" ... (truncated from %d bytes)", len(message))
	}
	if err := RecordReconcileError(ctx, r.pool, message); err != nil {
		slog.Error("dispatch delivery: record reconcile error", "error", err)
	}
}

// searchProgressScope names what the merged-PR search's recorded progress was measured against:
// a change to the population, the exclusions or the deploy repository (which decides how a
// result is classified) makes a window imported under the old settings say nothing about the new
// ones, so the step backfills afresh rather than resuming it.
func searchProgressScope(settings DeliverySettings) string {
	return fmt.Sprintf("authors=%s excluded=%s deploy=%s",
		strings.Join(settings.PopulationAuthors, ","), strings.Join(settings.ExcludedRepos, ","), settings.DeployRepo)
}

// runsProgressScope names what a run listing's recorded progress was measured against: the
// workflow. The backfills (backfillRuns) record theirs under it alone, as every release does, so
// a deploy or a turn of the older replica's release during the roll resumes them. A pass that read
// replaced settings can still leave a backfill row (StartBackfillProgress inserts one after
// PutSettings deleted it), whose runs hold jobs stored under the old rule; the regular step reaches
// them, since its progress names the rule (runsStepScope) and so starts again over the backfill
// window after a change.
func runsProgressScope(repoFull, workflowPath string) string {
	return repoFull + " " + workflowPath
}

// runsStepScope is the regular runs step's scope: the workflow, and the production job names and
// apply step its runs' jobs were stored under (RunJobs). PutSettings deletes every progress row,
// but a pass that read the settings before a change still records progress after each window;
// under the old rule's scope that progress says nothing to a pass under the new rule, which lists
// the whole backfill window again and so reaches the runs that pass stored under the old rule
// (ListRunIDsSkippingJobs reads their jobs again).
func runsStepScope(repoFull, workflowPath string, production Production) string {
	applyStep := "none"
	if production.ApplyStep != nil {
		applyStep = strconv.Quote(*production.ApplyStep)
	}
	return fmt.Sprintf("%s production=%q apply=%s", runsProgressScope(repoFull, workflowPath), production.JobNames, applyStep)
}

// stepSince is where one step's window starts: the 28-day backfill when the step has no usable
// progress, else where it last imported through, minus reconcileOverlap so a merge or run
// GitHub's index was still catching up on at that boundary is re-read rather than permanently
// missed. Never earlier than the backfill window: a step whose progress is older than that (a
// server down for a month) catches up to the window the timeline actually shows rather than
// re-reading history nothing displays.
func (r *Reconcile) stepSince(ctx context.Context, step, scope string, now time.Time) (time.Time, error) {
	through, err := ReconcileProgressThrough(ctx, r.pool, step, scope)
	if err != nil {
		return time.Time{}, fmt.Errorf("read %s progress: %w", step, err)
	}
	return sinceThrough(through, now), nil
}

// sinceThrough is where a step whose progress stands at through, zero where it has none, starts
// its window at now (stepSince).
func sinceThrough(through, now time.Time) time.Time {
	floor := now.Add(-BackfillWindow)
	if through.IsZero() {
		return floor
	}
	if since := through.Add(-reconcileOverlap); since.After(floor) {
		return since
	}
	return floor
}

// runsStepSince is stepSince for kind's regular runs step. Where the step has no progress of its
// own under scope, as at its first pass after the deploy that names it, it starts from the
// progress the previous release keeps for the step where that progress can stand for the
// production rule in force (previousRunsProgress), rather than from the backfill window, whose
// listing reads the jobs of every completed run in it once more.
func (r *Reconcile) runsStepSince(ctx context.Context, kind DeliveryRunKind, repoFull, workflowPath, scope string, now time.Time) (time.Time, error) {
	step := runsStep(kind)
	through, err := ReconcileProgressThrough(ctx, r.pool, step, scope)
	if err != nil {
		return time.Time{}, fmt.Errorf("read %s progress: %w", step, err)
	}
	if through.IsZero() {
		if through, err = previousRunsProgress(ctx, r.pool, kind, repoFull, runsProgressScope(repoFull, workflowPath), now); err != nil {
			return time.Time{}, fmt.Errorf("read %s progress: %w", previousRunsStep(kind), err)
		}
	}
	return sinceThrough(through, now), nil
}

// mergedPullRequestsStep names one installation's merged-PR search progress. Per installation
// rather than one step for the whole search: the installations are searched concurrently and
// fail independently, so one that cannot be searched must not make every other one redo what it
// already imported.
func mergedPullRequestsStep(installationID int64) string {
	return mergedPullRequestsStepPrefix + strconv.FormatInt(installationID, 10)
}

// mergedPullRequestsStepPrefix is what every installation's merged-PR step name starts with, and
// so the one place that names the family: PruneMergedPullRequestProgress selects the family with
// starts_with rather than LIKE, since the prefix's own underscores are LIKE wildcards.
const mergedPullRequestsStepPrefix = "merged_pull_requests/installation/"

// reconcileMergedPullRequests searches every population pull request merged since each
// installation's own recorded progress across every installation the App has (LEGION-294's
// population spans any repository the three authors merge into, not just the deploy
// repository), classifies each with the labels the search result already carries, and upserts
// the ones that belong -- complete, except for MergeCommitSHA, Additions, Deletions and
// FirstCommitAt, which the search response never carries.
//
// Each completed search window records that installation's progress, but only while every
// window before it in this pass succeeded: a pull request this pass could not classify (a
// deploy-repo PR GitHub's own classifier workflow has not labelled yet, IsTaskPR's "neither
// label") must be reachable again on a later pass, so progress stops at the window holding it
// while every later window is still imported. The search's own error and every per-PR
// classify/upsert failure are errors.Joined into one returned error -- not stringified into a
// plain errors.New, so a *githubapp.RateLimitError among them still answers errors.As for a
// caller that needs to tell it apart from an ordinary failure, the same reason
// reconcileWorkflow's own per-run aggregation keeps its typed error with %w.
func (r *Reconcile) reconcileMergedPullRequests(ctx context.Context, settings DeliverySettings, scope string, until time.Time) error {
	var mu sync.Mutex
	var failures []error
	blocked := map[int64]bool{}

	since := func(installationID int64) (time.Time, error) {
		return r.stepSince(ctx, mergedPullRequestsStep(installationID), scope, until)
	}

	// The listing this search already makes is the only answer to which installations still
	// exist, so the rows of the ones that no longer do are dropped here rather than by a sweep
	// of its own.
	listed := func(installations []githubapp.Installation) {
		keep := make([]int64, 0, len(installations))
		for _, installation := range installations {
			keep = append(keep, installation.ID)
		}
		if err := PruneMergedPullRequestProgress(ctx, r.pool, keep); err != nil {
			mu.Lock()
			failures = append(failures, fmt.Errorf("prune installation progress: %w", err))
			mu.Unlock()
		}
	}

	visit := func(installation githubapp.Installation, windowUntil time.Time, prs []FetchedPullRequest) error {
		var windowFailures []error
		for _, pr := range prs {
			if pr.MergedAt == nil {
				continue
			}
			repoFull, err := r.searchResultRepo(pr)
			if err != nil {
				slog.Warn("dispatch delivery: merged-PR search result", "number", pr.Number, "error", err)
				windowFailures = append(windowFailures, fmt.Errorf("pull request #%d: %w", pr.Number, err))
				continue
			}
			if err := r.reconcilePullRequest(ctx, settings, repoFull, pr, until); err != nil {
				slog.Warn("dispatch delivery: reconcile pull request", "repo", repoFull, "number", pr.Number, "error", err)
				windowFailures = append(windowFailures, fmt.Errorf("%s#%d: %w", repoFull, pr.Number, err))
			}
		}
		mu.Lock()
		defer mu.Unlock()
		failures = append(failures, windowFailures...)
		if len(windowFailures) > 0 {
			blocked[installation.ID] = true
		}
		if blocked[installation.ID] {
			return nil
		}
		if err := RecordReconcileProgress(ctx, r.pool, mergedPullRequestsStep(installation.ID), scope, windowUntil); err != nil {
			failures = append(failures, fmt.Errorf("record installation %d progress: %w", installation.ID, err))
			blocked[installation.ID] = true
		}
		return nil
	}

	if err := SearchMergedPullRequestsAcrossInstallation(ctx, r.clock, r.github, settings.PopulationAuthors, since, until, listed, visit); err != nil {
		mu.Lock()
		failures = append(failures, fmt.Errorf("search merged pull requests: %w", err))
		mu.Unlock()
	}
	return errors.Join(failures...)
}

// searchResultRepo recovers "owner/repo" from a search result's HTML URL
// (https://github.com/<owner>/<repo>/pull/<n>): GitHub's search-issues response does not carry a
// separate repository field, only the issue/PR's own URL. It cuts the URL itself rather than
// through refs.SplitGitHubRepo, whose name rule refuses the "repo/pull/N" the URL's tail is; the
// name it answers meets that rule again where any read splits it into a GitHub path.
func (r *Reconcile) searchResultRepo(pr FetchedPullRequest) (string, error) {
	const prefix = "https://github.com/"
	if len(pr.URL) <= len(prefix) || pr.URL[:len(prefix)] != prefix {
		return "", fmt.Errorf("pull request URL %q does not start with %s", pr.URL, prefix)
	}
	// The tail is "owner/repo/pull/N"; keep only the owner and repo segments.
	owner, repoTail, _ := strings.Cut(pr.URL[len(prefix):], "/")
	repoName, _, found := strings.Cut(repoTail, "/")
	if owner == "" || repoName == "" {
		return "", fmt.Errorf("pull request URL %q: no owner/repo", pr.URL)
	}
	if !found {
		return "", fmt.Errorf("pull request URL %q: no /pull/ segment", pr.URL)
	}
	return owner + "/" + repoName, nil
}

// reconcilePullRequest classifies and upserts one merged pull request the search found, the same
// decision handlePullRequestEnvelope makes: population membership from author (already true,
// since the search itself filtered on it)/repository/task-label, then the row. A deploy-repo PR
// the label rule cannot classify yet (IsTaskPR's "neither label" error) is logged and left for a
// later pass, exactly as intake does. now is the pass's moment (runOnce, on r.clock): the window
// the classification reads ends an hour past it. A pull request of the population that no row
// held before the upsert is one whose delivery never stored it, and is logged
// (logRecoveredPullRequest).
func (r *Reconcile) reconcilePullRequest(ctx context.Context, settings DeliverySettings, repoFull string, pr FetchedPullRequest, now time.Time) error {
	raw := RawPullRequest{Repo: repoFull, Number: pr.Number, Title: pr.Title, Author: pr.Author, Labels: pr.Labels, MergedAt: *pr.MergedAt}
	isPopulation, err := IsPopulationPR(raw, settings, TimeWindow{Start: time.Unix(0, 0), End: now.Add(time.Hour)})
	if err != nil {
		return fmt.Errorf("classify: %w", err)
	}
	if !isPopulation {
		return DeletePullRequest(ctx, r.pool, repoFull, pr.Number)
	}
	stored, err := pullRequestStored(ctx, r.pool, repoFull, pr.Number)
	if err != nil {
		return fmt.Errorf("read whether it is stored: %w", err)
	}
	if err := UpsertPullRequest(ctx, r.pool, DeliveryPullRequest{
		Repo: repoFull, Number: pr.Number, Title: pr.Title, URL: pr.URL, Author: pr.Author,
		CreatedAt: &pr.CreatedAt, MergedAt: pr.MergedAt, Rework: IsRework(pr.Title),
		Partial: true, // the search response never carries MergeCommitSHA/Additions/Deletions/FirstCommitAt
	}); err != nil {
		return err
	}
	if !stored {
		r.logRecoveredPullRequest(repoFull, pr.Number, *pr.MergedAt, now)
	}
	return nil
}

// boundedFanOut runs fn(ctx, item) for every item in items, up to concurrency goroutines at
// once, via errgroup.WithContext(ctx) + SetLimit: the first goroutine to return a non-nil error
// cancels the shared context, and the loop checks it before starting each further item, so
// nothing new launches once that happens. An item already in flight when that happens is not
// necessarily spared either: it shares the cancelled context, so its own in-flight HTTP request
// (there is no cheap way to cancel one already sent otherwise) can itself be aborted before
// GitHub ever answers it -- it does not reliably run to completion the way an item started
// before the cancellation and already past its own HTTP call does. fn decides for itself which
// errors are the batch's own stop signal (returned) versus one item's own problem (logged and
// swallowed inside fn, nil returned) -- this helper only runs the fan-out, never interprets fn's
// result. reconcilePartialPullRequests and SearchMergedPullRequestsAcrossInstallation's own
// searchOneInstallation loop each hand-rolled this identical
// errgroup.WithContext+SetLimit+groupCtx.Err()-before-each-Go shape separately before this
// helper existed.
func boundedFanOut[T any](ctx context.Context, concurrency int, items []T, fn func(ctx context.Context, item T) error) error {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(concurrency)
	for _, item := range items {
		if groupCtx.Err() != nil {
			break
		}
		item := item
		group.Go(func() error {
			return fn(groupCtx, item)
		})
	}
	return group.Wait()
}

// reconcilePartialConcurrency bounds how many partial pull requests reconcilePartialPullRequests
// completes at once. Each one makes two sequential GitHub calls (FetchPullRequest, then
// fetchSessionTrailers once merged); run one at a time, a 3,500-PR backfill (CONTRACT.md's own
// measured population size) serializes thousands of round trips end to end. GitHub documents only
// a 100-concurrent-request secondary-rate-limit ceiling and advises against running many requests
// concurrently at all, not a specific safe number below it -- 8 is this package's own
// conservative, arbitrary choice, picked to meaningfully parallelize a backfill without treating
// a single reconcile pass as free to hammer the API as hard as GitHub's documented ceiling
// allows; the rate-limit-aware stop in reconcilePartialPullRequests is what actually protects
// against running too hot, not this number.
const reconcilePartialConcurrency = 8

// reconcilePartialPullRequests completes every stored partial row (written by intake when its
// completing fetch failed, or by this reconcile's own merged-PR search, which never carries the
// completing fields) with a single-pull-request fetch, via boundedFanOut
// (SetLimit(reconcilePartialConcurrency)) -- see boundedFanOut's own doc comment for the shared
// fan-out/cancellation mechanics. Each partial row is a distinct (repo, number) key, so
// concurrent upserts never race each other. completePartialPullRequest below returns non-nil
// only for a *githubapp.RateLimitError, which stops the batch and is boundedFanOut's own
// returned error here, so the pass is reported failed and last_reconcile_at does not advance
// past rows this pass never got to -- the next pass's overlap re-reads them rather than losing
// them for good. Any other per-row error (a 404, a deleted repository, a malformed answer) is
// still only logged and skipped inside completePartialPullRequest, never returned: it is that
// one row's own problem, not a reason to stop the rest of the batch.
func (r *Reconcile) reconcilePartialPullRequests(ctx context.Context) error {
	partials, err := ListPartialPullRequests(ctx, r.pool)
	if err != nil {
		return fmt.Errorf("list partial pull requests: %w", err)
	}
	if err := boundedFanOut(ctx, reconcilePartialConcurrency, partials, r.completePartialPullRequest); err != nil {
		return fmt.Errorf("rate-limited completing partial pull requests: %w", err)
	}
	return nil
}

// reconcilePullRequestHeads reads the pull request heads ListStalePullRequestHeads hands it, at
// most PullRequestHeadBatch of them a pass: the rows a write left unread (UpsertPullRequestHead
// lists those writes) and the rows a rule older than this build's judged, once per rule version
// (AttributionRuleVersion). ListStalePullRequestHeads states what reaches a row without this pass
// and the pass's limits. A row this pass moves from one issue to another records that move on both
// issues, through the broker handed to the refresh (UpsertPullRequestHead). A rate limit stops the
// batch and fails the pass, as every other GitHub step's does; any other per-row failure is logged
// and leaves the row for the next pass.
func (r *Reconcile) reconcilePullRequestHeads(ctx context.Context, now time.Time) error {
	stale, err := ListStalePullRequestHeads(ctx, r.pool, PullRequestHeadBatch)
	if err != nil {
		return err
	}
	refresh := func(ctx context.Context, head PullRequestHead) error {
		_, err := r.attributor.refreshPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, head.Repo, head.Number, now, false)
		if err == nil {
			return nil
		}
		if limited, ok := githubapp.AsRateLimit(err); ok {
			return limited
		}
		slog.Warn("dispatch delivery: re-read a pull request head", "repo", head.Repo, "number", head.Number, "error", err)
		// A head this pass gives up, whatever failed: the pass's attempt notes it (githubreads).
		// The answers the refresh takes as data (a pull request GitHub no longer has, a
		// repository the App cannot read) stamped the row and came back nil, and a rate limit
		// stops the batch above, which runOnce notes as the step's failure.
		githubreads.NoteFailuref(ctx, "re-read the head of %s PR #%d: %w", head.Repo, head.Number, err)
		return nil
	}
	if err := boundedFanOut(ctx, reconcilePartialConcurrency, stale, refresh); err != nil {
		return fmt.Errorf("rate-limited re-reading pull request heads: %w", err)
	}
	return nil
}

// attributionBackfillCalls bounds the GitHub calls reconcileAttributionInputs makes in one pass. A
// row costs one call for the pull request and one per page of 100 commits
// (fetchAttributionFacts): two for a pull request under 100 commits, at most maxAttributionCalls.
// At twelve passes an hour that is at most 1,440 calls an hour, under a third of an
// installation's 5,000, and the rest of each pass (the merged-PR search, partial rows, the
// workflow runs and their jobs) keeps the remainder. How many passes a backlog takes depends on
// its pull requests' commit counts: about 58 rows a pass while nearly all are under 100 commits
// (~4,000 rows in about 70 passes, six hours), down to 20 a pass when every one needs all
// maxCommitPages pages (about 207 passes, 17 hours).
const attributionBackfillCalls = 120

// maxAttributionCalls is the most one row's attribution read can cost: the pull request and every
// commits page fetchCommitMessagesWithToken reads (maxCommitPages, intake.go).
const maxAttributionCalls = 1 + maxCommitPages

// attributionBackfillRows is how many unread rows a pass lists for the backfill: what the call
// budget reads when every row is under 100 commits (two calls each). A row with more costs more,
// so a pass then reads fewer of them and leaves the rest listed for the next; the budget, not
// this count, bounds the calls.
const attributionBackfillRows = attributionBackfillCalls / 2

// callBudget is one pass's allowance of GitHub calls, shared by concurrent reads. A read reserves
// the most it can cost before it starts and gives back what it did not use, waiting while other
// reads hold reservations, so the calls made never exceed the allowance however the reads
// interleave, and a read gives up only once the allowance is spent.
//
// golang.org/x/sync/semaphore.Weighted (routes/router.go) does not fit: its weight is held and
// handed back whole, while a call made here is spent for good, so the allowance only shrinks. Once
// fewer calls remain than a read reserves, Acquire(ctx, n) waits for a Release that never comes,
// until the pass's context ends, and TryAcquire(n) gives up even while another read still holds a
// reservation it is about to hand partly back. callBudget waits in that case only while some
// reservation is out, and gives up the moment none is.
type callBudget struct {
	mu       sync.Mutex
	changed  *sync.Cond
	left     int
	reserved int
	spent    int
}

func newCallBudget(calls int) *callBudget {
	budget := &callBudget{left: calls}
	budget.changed = sync.NewCond(&budget.mu)
	return budget
}

// reserve takes n calls from the allowance, waiting for reads in flight to give theirs back, or
// answers false when the allowance cannot cover n.
func (b *callBudget) reserve(n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.left < n && b.reserved > 0 {
		b.changed.Wait()
	}
	if b.left < n {
		return false
	}
	b.left -= n
	b.reserved += n
	return true
}

// settle records that a read which reserved `reserved` calls made `used`, and gives the rest back.
func (b *callBudget) settle(reserved, used int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left += reserved - used
	b.reserved -= reserved
	b.spent += used
	b.changed.Broadcast()
}

// reconcileAttributionInputs reads the attribution inputs of the complete rows the backfill reads
// (attributionInputsUnread states which: inputs, trailer keys or head repository never read, or
// inputs an edit made stale), newest first (ListUnreadAttributionPullRequests), within
// attributionBackfillCalls, and stores them. It leaves the row's issue as it is: the walk of the
// stored rows, which runs after it in the same pass and takes the rows it left unchecked first,
// judges the new inputs and records any move they make (AttributePullRequests). A store an edit
// overtook applies nothing, and the row is read again at a later pass (StoreAttributionInputs). A
// rate limit stops the batch and fails the pass, as for partial rows; a row the budget does not
// reach waits for a later pass.
func (r *Reconcile) reconcileAttributionInputs(ctx context.Context) error {
	unread, err := ListUnreadAttributionPullRequests(ctx, r.pool, attributionBackfillRows)
	if err != nil {
		return fmt.Errorf("list pull requests with unread attribution inputs: %w", err)
	}
	budget := newCallBudget(attributionBackfillCalls)
	err = boundedFanOut(ctx, reconcilePartialConcurrency, unread, func(ctx context.Context, pr DeliveryPullRequest) error {
		return r.readAttributionInputs(ctx, pr, budget)
	})
	if len(unread) > 0 {
		slog.Info("dispatch delivery: read attribution inputs", "listed", len(unread), "calls", budget.spent)
	}
	if err != nil {
		return fmt.Errorf("rate-limited reading attribution inputs: %w", err)
	}
	return nil
}

// readAttributionInputs is reconcileAttributionInputs' per-row body, run as its own boundedFanOut
// goroutine: it reads only what the attribution needs (fetchAttributionFacts), since the row
// already holds every other fact, and only when budget still covers the most that read can cost.
// Like completePartialPullRequest, it returns non-nil only for a *githubapp.RateLimitError, and it
// logs and skips any other failure, leaving the row listed for a later pass. Where GitHub answers
// the pull request or its repository gone, a row whose inputs were never read is marked
// unfetchable (MarkPullRequestUnfetchable), as completePartialPullRequest marks one, and a row
// with stored inputs stores them back, which keeps them and ends its read
// (StoreGoneAttributionInputs), with a head repository where none is stored (goneHeadRepository):
// no read can name the head now, so the row takes no repository where its head row credits nobody
// and its own where that row credits an issue, or where it has no head row. Without a stored value
// the row would stay unread, and the backfill, newest merge first, would spend its calls on it at
// every pass for good. A row whose inputs are stale stores nothing: they are older than an edit or
// a newer read, and the issue that newer write gave stands until a read of GitHub answers again.
func (r *Reconcile) readAttributionInputs(ctx context.Context, pr DeliveryPullRequest, budget *callBudget) error {
	owner, repo, err := refs.SplitGitHubRepo(pr.Repo)
	if err != nil {
		slog.Warn("dispatch delivery: read attribution inputs", "repo", pr.Repo, "number", pr.Number, "error", err)
		return nil
	}
	if !budget.reserve(maxAttributionCalls) {
		return nil
	}
	facts, headRepo, calls, err := fetchAttributionFacts(ctx, r.clock, r.github, owner, repo, pr.Repo, pr.Number)
	budget.settle(maxAttributionCalls, calls)
	if err != nil {
		if limited, ok := githubapp.AsRateLimit(err); ok {
			slog.Warn("dispatch delivery: stopped reading attribution inputs: rate limit", "repo", pr.Repo, "number", pr.Number, "error", err)
			return limited
		}
		if errors.Is(err, ErrPullRequestNotFound) || errors.Is(err, githubapp.ErrNoInstallation) {
			// A row with stored inputs keeps them, and storing them back ends its read, unless they
			// are stale; a row whose inputs were never read has none to keep and is marked unfetchable.
			if pr.Attribution != nil {
				inputs := *pr.Attribution
				if inputs.HeadRepo == nil {
					headRepo, err := goneHeadRepository(ctx, r.pool, pr.Repo, pr.Number)
					if err != nil {
						slog.Warn("dispatch delivery: read the head row of a gone pull request", "repo", pr.Repo, "number", pr.Number, "error", err)
						return nil
					}
					inputs.HeadRepo = &headRepo
				}
				if storeErr := StoreGoneAttributionInputs(ctx, r.pool, pr.Repo, pr.Number, pr.UpdatedAt, inputs, pr.Sessions); storeErr != nil {
					slog.Warn("dispatch delivery: store back the attribution inputs of a gone pull request", "repo", pr.Repo, "number", pr.Number, "error", storeErr)
				}
				return nil
			}
			if markErr := MarkPullRequestUnfetchable(ctx, r.pool, pr.Repo, pr.Number, err.Error()); markErr != nil {
				slog.Warn("dispatch delivery: mark pull request unfetchable", "repo", pr.Repo, "number", pr.Number, "error", markErr)
			}
			return nil
		}
		slog.Warn("dispatch delivery: read attribution inputs", "repo", pr.Repo, "number", pr.Number, "error", err)
		// A row this pass gives up after the answers it takes as data: the pass's attempt notes
		// it (githubreads).
		githubreads.NoteFailuref(ctx, "read attribution inputs of %s PR #%d: %w", pr.Repo, pr.Number, err)
		return nil
	}
	inputs := attributionInputsFrom(facts)
	inputs.HeadRepo = &headRepo
	if err := StoreAttributionInputs(ctx, r.pool, pr.Repo, pr.Number, pr.UpdatedAt, inputs, sessionTrailers(facts.CommitMessages)); err != nil {
		slog.Warn("dispatch delivery: store attribution inputs", "repo", pr.Repo, "number", pr.Number, "error", err)
	}
	return nil
}

// completePartialPullRequest is reconcilePartialPullRequests' per-row body, run as its own
// boundedFanOut goroutine. Returns non-nil only for a *githubapp.RateLimitError (the signal that
// stops the batch, per reconcilePartialPullRequests' own doc comment, from either FetchPullRequest
// or completePullRequest's own session-trailer fetch); every other error is logged and swallowed
// here, since one row's own failure must not stop any other row's completion already in flight.
// A permanent 404/410 (ErrPullRequestNotFound) or a 404 resolving which installation covers the
// repository (githubapp.ErrNoInstallation -- the repository itself was deleted or renamed, which
// its own doc comment already names as exactly this case) both mark the row unfetchable instead
// of logging a transient-looking warning every pass forever.
func (r *Reconcile) completePartialPullRequest(ctx context.Context, pr DeliveryPullRequest) error {
	owner, repo, err := refs.SplitGitHubRepo(pr.Repo)
	if err != nil {
		slog.Warn("dispatch delivery: partial pull request", "repo", pr.Repo, "number", pr.Number, "error", err)
		return nil
	}
	fetched, err := FetchPullRequest(ctx, r.clock, r.github, owner, repo, pr.Number)
	if err != nil {
		if limited, ok := githubapp.AsRateLimit(err); ok {
			slog.Warn("dispatch delivery: stopped completing partial pull request: rate limit", "repo", pr.Repo, "number", pr.Number, "error", err)
			return limited
		}
		if errors.Is(err, ErrPullRequestNotFound) || errors.Is(err, githubapp.ErrNoInstallation) {
			if markErr := MarkPullRequestUnfetchable(ctx, r.pool, pr.Repo, pr.Number, err.Error()); markErr != nil {
				slog.Warn("dispatch delivery: mark pull request unfetchable", "repo", pr.Repo, "number", pr.Number, "error", markErr)
			}
			return nil
		}
		slog.Warn("dispatch delivery: complete partial pull request", "repo", pr.Repo, "number", pr.Number, "error", err)
		// A row this pass gives up after the answers it takes as data: the pass's attempt notes
		// it (githubreads), a 403 GitHub refuses the pull request with included, since GitHub
		// refuses it again every pass.
		githubreads.NoteFailuref(ctx, "complete partial pull request %s #%d: %w", pr.Repo, pr.Number, err)
		return nil
	}
	if fetched.MergedAt == nil {
		return nil
	}
	if err := r.attributor.completePullRequest(ctx, r.clock, r.pool, r.github, owner, repo, pr.Repo, pr.Number, fetched, nil); err != nil {
		if limited, ok := githubapp.AsRateLimit(err); ok {
			slog.Warn("dispatch delivery: stopped completing partial pull requests: rate limit", "repo", pr.Repo, "number", pr.Number, "error", err)
			return limited
		}
		slog.Warn("dispatch delivery: complete partial pull request; it stays partial for the next pass", "repo", pr.Repo, "number", pr.Number, "error", err)
		githubreads.NoteFailuref(ctx, "complete partial pull request %s #%d: %w", pr.Repo, pr.Number, err)
	}
	return nil
}

// runsWindow bounds how many runs one window of a run listing hands to reconcileWorkflow's
// visitor, and so how much work a failed pass redoes. Unlike a search window, a completed run in
// it whose jobs the pass has not stored costs its own jobs request, so 100 runs read for the first
// time are about ten listing pages plus a hundred jobs requests -- a couple of minutes -- where
// GitHub's own 1,000-result cap would be most of an hour and a rate limit part way through would
// throw all of it away.
const runsWindow = 100

// runsStep names one workflow kind's regular run-listing progress, under runsStepScope. Releases
// whose scope holds no production rule keep theirs as previousRunsStep, under the workflow alone;
// delivery_reconcile_progress keeps one row per step, so a shared name would let two releases
// replace each other's row at each turn of a roll and list the backfill window again.
func runsStep(kind DeliveryRunKind) string {
	return previousRunsStep(kind) + "/production"
}

// previousRunsStep is the name under which a release whose regular runs step's scope holds no
// production rule keeps that step's progress.
func previousRunsStep(kind DeliveryRunKind) string {
	return "runs/" + string(kind)
}

// jobReads counts, across the workflow steps of one pass, the completed runs whose jobs the pass
// read from GitHub (read: each call of ListWorkflowRunJobs, a failed one too) and the completed
// runs it read no jobs of because ListRunIDsSkippingJobs named them (skipped). runOnce logs both
// once a pass. The runs backfills hand reconcileRun a nil *jobReads, which counts nothing: their
// reads are not part of that line.
type jobReads struct {
	read, skipped int
}

// reconcileWorkflow walks kind's workflow runs created since this step's own recorded progress,
// in windows, and upserts each run plus (for a concluded run whose stored jobs may be missing
// some) its jobs. Each completed window records the step's progress, but only while every window
// before it in this pass succeeded: a run whose jobs this pass could not fetch must be reachable
// again on a later pass, so progress stops at the window holding it while every later window is
// still imported.
//
// Returns a combined error naming every run reconcileRun failed on, rather than only logging
// it: a rate-limited or otherwise-failed per-run fetch (most often the jobs listing, since the
// runs listing above it already succeeded) must not let this pass report itself healthy.
//
// Reads which of a window's completed runs it reads no jobs of in one bulk query per window
// (ListRunIDsSkippingJobs, which the runs backfills read too; its doc states which runs it names),
// before it stores the window's runs. One query a window, rather than a point query per completed
// run on every pass, is the shape this package already uses one function away
// (ListPartialPullRequests feeding reconcilePartialPullRequests). reads counts each completed run
// as read or skipped (jobReads).
func (r *Reconcile) reconcileWorkflow(ctx context.Context, owner, repo, repoFull, workflowPath string, kind DeliveryRunKind, production Production, until time.Time, reads *jobReads) error {
	step, scope := runsStep(kind), runsStepScope(repoFull, workflowPath, production)
	since, err := r.runsStepSince(ctx, kind, repoFull, workflowPath, scope, until)
	if err != nil {
		return err
	}

	var failures []string
	attempted := 0
	blocked := false

	visit := func(windowUntil time.Time, runs []FetchedRun) error {
		skipJobs, err := ListRunIDsSkippingJobs(ctx, r.pool, repoFull, runs)
		if err != nil {
			blocked = true
			return fmt.Errorf("list %s runs whose jobs the pass skips: %w", kind, err)
		}
		// The deploy-run listing judges what its writes recovered (logRecoveredRuns), from the
		// window's rows as they were before it wrote them, including on a rate limit's early return.
		var before map[int64]storedRunState
		var written []FetchedRun
		if kind == DeliveryRunKindDeploy {
			if before, err = readStoredRunStates(ctx, r.pool, repoFull, fetchedRunIDs(runs)); err != nil {
				blocked = true
				return fmt.Errorf("read the stored %s runs: %w", kind, err)
			}
			defer func() { r.logRecoveredRuns(ctx, repoFull, written, before, until) }()
		}
		windowFailed := false
		for i, run := range runs {
			attempted++
			if kind == DeliveryRunKindDeploy {
				written = runs[:i+1]
			}
			err := r.reconcileRun(ctx, owner, repo, repoFull, kind, production, run, skipJobs, reads)
			if err == nil {
				continue
			}
			slog.Warn("dispatch delivery: reconcile run", "repo", repoFull, "run_id", run.RunID, "error", err)
			failures = append(failures, fmt.Sprintf("run %d: %s", run.RunID, err))
			windowFailed = true
			// A rate limit is a global condition on this installation token's budget, not one
			// run's own problem: Rev's probe showed the un-fixed loop sending 197 of 200
			// requests after the first rate-limited one, each adding its own failure text to
			// last_error (57 KB by the end). Stop the whole walk here instead, preserving the
			// typed error so a caller checking errors.As for it still can, unlike every other
			// per-run failure joined into one string.
			if limited, ok := githubapp.AsRateLimit(err); ok {
				blocked = true
				return fmt.Errorf("%d of %d %s runs attempted before a rate limit stopped the rest: %s: %w",
					len(failures), attempted, kind, strings.Join(failures, "; "), limited)
			}
		}
		if windowFailed {
			blocked = true
		}
		if blocked {
			return nil
		}
		if err := RecordReconcileProgress(ctx, r.pool, step, scope, windowUntil); err != nil {
			blocked = true
			failures = append(failures, fmt.Sprintf("record %s progress: %s", kind, err))
		}
		return nil
	}

	// The listing reads unconditionally (githubapp.Unconditional): its created window ends at
	// until, this pass's own moment, so no later pass sends its URL again, and a kept answer would
	// only push out answers that do repeat. visit reads each run's jobs under ctx, conditional still.
	if listErr := ListWorkflowRuns(githubapp.Unconditional(ctx), r.clock, r.github, owner, repo, workflowPath, since, until, runsWindow, nil, visit); listErr != nil {
		return fmt.Errorf("list %s workflow runs: %w", kind, listErr)
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d of %d %s runs failed: %s", len(failures), attempted, kind, strings.Join(failures, "; "))
	}
	return nil
}

// reconcileRun upserts one run -- GitHub's workflow-runs listing already carries the head
// commit's timestamp (head_commit.timestamp, read into FetchedRun.HeadCommitAt by
// github_runs.go's fetchedRunFromItem), unlike the live webhook envelope intake.go handles, which
// re-verifies the whole run against GitHub rather than trusting the envelope -- and, once it has
// concluded, its jobs, unless skipJobs names the run. skipJobs is its caller's bulk
// ListRunIDsSkippingJobs read (reconcileWorkflow's, or backfillWindow's), whose doc states which
// runs it names; a run it names for an earlier pass's permanent 404 gets the same treatment
// completePartialPullRequest gives an already-unfetchable pull request. The listing is stored as
// one made after the listed attempt ended, whole or not (listedAfterEnd), since the run listing
// showed it ended before the jobs were listed. A non-nil reads counts the concluded run as read or
// skipped (jobReads).
func (r *Reconcile) reconcileRun(ctx context.Context, owner, repo, repoFull string, kind DeliveryRunKind, production Production, run FetchedRun, skipJobs map[int64]bool, reads *jobReads) error {
	if err := UpsertRun(ctx, r.pool, StoredRun(repoFull, kind, run)); err != nil {
		return fmt.Errorf("upsert run: %w", err)
	}
	if run.CompletedAt == nil {
		return nil
	}
	if skipJobs[run.RunID] {
		if reads != nil {
			reads.skipped++
		}
		return nil
	}
	if reads != nil {
		reads.read++
	}
	fetchedJobs, whole, err := ListWorkflowRunJobs(ctx, r.clock, r.github, owner, repo, run.RunID)
	if err != nil {
		if errors.Is(err, ErrRunNotFound) || errors.Is(err, githubapp.ErrNoInstallation) {
			if markErr := MarkRunJobsUnfetchable(ctx, r.pool, repoFull, run.RunID, err.Error()); markErr != nil {
				slog.Warn("dispatch delivery: mark run jobs unfetchable", "repo", repoFull, "run_id", run.RunID, "error", markErr)
			}
			return nil
		}
		return fmt.Errorf("list jobs: %w", err)
	}
	jobs := RunJobs(repoFull, run.RunID, fetchedJobs, production)
	return UpsertRunJobs(ctx, r.pool, repoFull, run.RunID, run.RunAttempt, jobs, listedAfterEnd(run.RunAttempt, whole))
}

// mapRunConclusionPtr is mapRunConclusion of FetchedRun.Conclusion's pointer, nil while a run is
// still in progress: the conclusion every fetched run stores (StoredRun).
func mapRunConclusionPtr(raw *string) *DeliveryRunConclusion {
	if raw == nil {
		return nil
	}
	return mapRunConclusion(*raw)
}
