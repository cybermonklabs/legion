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
	pool            *store.Pool
	github          *githubapp.Client
	events          *events.Broker
	attributor      *Attributor
	branches        *Branches
	prCloses        PullRequestCloses
	atStart         bool
	interval        time.Duration
	gitHubReads     githubreads.Recorder
	clock           reconcileClock
	parentReadEvery time.Duration
	buildCommit     string
	log             *slog.Logger
}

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

func (r *Reconcile) leasedPass(ctx context.Context, leases duty.Leases, due time.Time) {
	duty.Exclusive(ctx, nil, leases, deliveryReconcileLease, due, duty.LeasePeriod(r.tickInterval()), r.runOnce)
}

func (r *Reconcile) runOnce(ctx context.Context) {
	caller := ctx
	ctx, attempt := githubreads.Begin(ctx, githubreads.DeliveryReconcile)
	defer githubreads.Finish(caller, attempt, r.gitHubReads, nil)
	now := r.clock.Now()
	headErr := r.reconcilePullRequestHeads(ctx, now)
	parentErr := r.ReadParentPullRequests(ctx, now)
	if _, err := PruneAppliedDeliveries(ctx, r.pool, now.Add(-AppliedDeliveriesKept)); err != nil {
		slog.Error("dispatch delivery: prune the applied deliveries", "error", err)
	}
	var closeErr error
	if r.prCloses != nil {
		closeErr = r.prCloses.ClosePass(ctx, now)
	}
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

	if _, err := r.github.DeliveryPermissions(ctx, owner, repo); err != nil {
		logEarlyFailures()
		slog.Error("dispatch delivery: GitHub App permission check", "error", err)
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
	recordRead := func(step string, err error) {
		if err != nil {
			githubreads.NoteFailuref(ctx, "%s: %w", step, err)
		}
		record(step, err)
	}

	recordRead("reconcile merged pull requests", r.reconcileMergedPullRequests(ctx, settings, searchScope, now))
	recordRead("reconcile partial pull requests", r.reconcilePartialPullRequests(ctx))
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
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
	// The runs backfills log and resume their own failures and never reach record(): a rate limit
	// one meets must not hold last_reconcile_at or set last_error while every regular step
	// succeeded. Each walks at most backfillWindowsPerPass hours a pass. The created_at backfill
	// reads deploy runs alone, since only the reads of deploy runs (a window's apply runs and their
	// bound, firstShipCompletion) read a run's creation.
=======
	slog.Info("dispatch delivery: reconcile workflow run jobs", "jobs_read", jobs.read, "jobs_skipped", jobs.skipped)
	// The runs backfills log and resume their own failures and never reach record(): a rate limit
	// one meets must not hold last_reconcile_at or set last_error while every regular step
	// succeeded. Each walks at most backfillWindowsPerPass hours a pass. The created_at backfill
	// reads deploy runs alone, since only the reads of deploy runs (a window's apply runs and their
	// bound, firstShipCompletion) read a run's creation.
>>>>>>> f18118e6
	r.backfillRuns(ctx, backfillStep(DeliveryRunKindDeploy), owner, repo, settings.DeployRepo, settings.DeployWorkflowPath, DeliveryRunKindDeploy, production, now)
	if settings.PRChecksWorkflowPath != settings.DeployWorkflowPath {
		r.backfillRuns(ctx, backfillStep(DeliveryRunKindPRChecks), owner, repo, settings.DeployRepo, settings.PRChecksWorkflowPath, DeliveryRunKindPRChecks, production, now)
	}
	r.backfillRuns(ctx, createdAtBackfillStep, owner, repo, settings.DeployRepo, settings.DeployWorkflowPath, DeliveryRunKindDeploy, production, now)
	recordRead("read attribution inputs of stored pull requests", r.reconcileAttributionInputs(ctx))
	if changed, err := r.attributor.AttributePullRequests(ctx, r.pool, r.events, AttributionResolveBatch); err != nil {
		record("attribute stored pull requests", err)
	} else if changed > 0 {
		slog.Info("dispatch delivery: attributed stored pull requests", "changed", changed)
	}
	if _, err := RecordProductionDeploys(ctx, r.pool, r.events, settings); err != nil {
		record("record production deploys", err)
	}
	recordRead("attribute merged pull requests to deploys", r.reconcileDeployAttribution(ctx))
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
	if _, err := PruneChanges(ctx, r.pool); err != nil {
		slog.Error("dispatch: delivery prune changes failed", "error", err)
	}
}

const maxLastErrorLength = 4000

func (r *Reconcile) fail(ctx context.Context, cause error) {
	message := cause.Error()
	if len(message) > maxLastErrorLength {
		message = message[:maxLastErrorLength] + fmt.Sprintf(" ... (truncated from %d bytes)", len(message))
	}
	if err := RecordReconcileError(ctx, r.pool, message); err != nil {
		slog.Error("dispatch delivery: record reconcile error", "error", err)
	}
}

func searchProgressScope(settings DeliverySettings) string {
	return fmt.Sprintf("authors=%s excluded=%s deploy=%s",
		strings.Join(settings.PopulationAuthors, ","), strings.Join(settings.ExcludedRepos, ","), settings.DeployRepo)
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// runsProgressScope names what a run listing's recorded progress was measured against.
=======
// runsProgressScope names what a run listing's recorded progress was measured against: the
// workflow. The backfills (backfillRuns) record theirs under it alone, as every release does, so
// a deploy or a turn of the older replica's release during the roll resumes them. A pass that read
// replaced settings can still leave a backfill row (StartBackfillProgress inserts one after
// PutSettings deleted it), whose runs hold jobs stored under the old rule; the regular step reaches
// them, since its progress names the rule (runsStepScope) and so starts again over the backfill
// window after a change.
>>>>>>> f18118e6
func runsProgressScope(repoFull, workflowPath string) string {
	return repoFull + " " + workflowPath
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// stepSince is where one step's window starts: the 28-day backfill when the step has no usable
// progress, else where it last imported through, minus reconcileOverlap so a merge or run
// GitHub's index was still catching up on at that boundary is re-read rather than permanently
// missed. Never earlier than the backfill window: a step whose progress is older than that (a
// server down for a month) catches up to the window the timeline actually shows rather than
// re-reading history nothing displays.
=======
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
>>>>>>> f18118e6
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

func mergedPullRequestsStep(installationID int64) string {
	return mergedPullRequestsStepPrefix + strconv.FormatInt(installationID, 10)
}

const mergedPullRequestsStepPrefix = "merged_pull_requests/installation/"

func (r *Reconcile) reconcileMergedPullRequests(ctx context.Context, settings DeliverySettings, scope string, until time.Time) error {
	var mu sync.Mutex
	var failures []error
	blocked := map[int64]bool{}

	since := func(installationID int64) (time.Time, error) {
		return r.stepSince(ctx, mergedPullRequestsStep(installationID), scope, until)
	}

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

func (r *Reconcile) searchResultRepo(pr FetchedPullRequest) (string, error) {
	const prefix = "https://github.com/"
	if len(pr.URL) <= len(prefix) || pr.URL[:len(prefix)] != prefix {
		return "", fmt.Errorf("pull request URL %q does not start with %s", pr.URL, prefix)
	}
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
		Partial: true,
	}); err != nil {
		return err
	}
	if !stored {
		r.logRecoveredPullRequest(repoFull, pr.Number, *pr.MergedAt, now)
	}
	return nil
}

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

const reconcilePartialConcurrency = 8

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
		githubreads.NoteFailuref(ctx, "re-read the head of %s PR #%d: %w", head.Repo, head.Number, err)
		return nil
	}
	if err := boundedFanOut(ctx, reconcilePartialConcurrency, stale, refresh); err != nil {
		return fmt.Errorf("rate-limited re-reading pull request heads: %w", err)
	}
	return nil
}

const attributionBackfillCalls = 120

const maxAttributionCalls = 1 + maxCommitPages

const attributionBackfillRows = attributionBackfillCalls / 2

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

func (b *callBudget) settle(reserved, used int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left += reserved - used
	b.reserved -= reserved
	b.spent += used
	b.changed.Broadcast()
}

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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// runsWindow bounds how many runs one window of a run listing hands to reconcileWorkflow's
// visitor, and so how much work a failed pass redoes. Unlike a search window, every completed
// run in it costs its own jobs request, so 100 runs is about ten listing pages plus a hundred
// jobs requests -- a couple of minutes -- where GitHub's own 1,000-result cap would be most of
// an hour and a rate limit part way through would throw all of it away.
=======
// runsWindow bounds how many runs one window of a run listing hands to reconcileWorkflow's
// visitor, and so how much work a failed pass redoes. Unlike a search window, a completed run in
// it whose jobs the pass has not stored costs its own jobs request, so 100 runs read for the first
// time are about ten listing pages plus a hundred jobs requests -- a couple of minutes -- where
// GitHub's own 1,000-result cap would be most of an hour and a rate limit part way through would
// throw all of it away.
>>>>>>> f18118e6
const runsWindow = 100

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// runsStep names one workflow kind's run-listing progress.
=======
// runsStep names one workflow kind's regular run-listing progress, under runsStepScope. Releases
// whose scope holds no production rule keep theirs as previousRunsStep, under the workflow alone;
// delivery_reconcile_progress keeps one row per step, so a shared name would let two releases
// replace each other's row at each turn of a roll and list the backfill window again.
>>>>>>> f18118e6
func runsStep(kind DeliveryRunKind) string {
	return previousRunsStep(kind) + "/production"
}

// previousRunsStep is the name under which a release whose regular runs step's scope holds no
// production rule keeps that step's progress.
func previousRunsStep(kind DeliveryRunKind) string {
	return "runs/" + string(kind)
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
func completedRunIDs(runs []FetchedRun) []int64 {
	ids := make([]int64, 0, len(runs))
	for _, run := range runs {
		if run.CompletedAt != nil {
			ids = append(ids, run.RunID)
		}
	}
	return ids
||||||| 31582146
// completedRunIDs is the ids of runs that have concluded: the only runs whose jobs a pass lists,
// so the only ones its skip-set queries need to ask about.
func completedRunIDs(runs []FetchedRun) []int64 {
	ids := make([]int64, 0, len(runs))
	for _, run := range runs {
		if run.CompletedAt != nil {
			ids = append(ids, run.RunID)
		}
	}
	return ids
=======
// jobReads counts, across the workflow steps of one pass, the completed runs whose jobs the pass
// read from GitHub (read: each call of ListWorkflowRunJobs, a failed one too) and the completed
// runs it read no jobs of because ListRunIDsSkippingJobs named them (skipped). runOnce logs both
// once a pass. The runs backfills hand reconcileRun a nil *jobReads, which counts nothing: their
// reads are not part of that line.
type jobReads struct {
	read, skipped int
>>>>>>> f18118e6
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
func (r *Reconcile) reconcileWorkflow(ctx context.Context, owner, repo, repoFull, workflowPath string, kind DeliveryRunKind, production Production, until time.Time) error {
	step, scope := runsStep(kind), runsProgressScope(repoFull, workflowPath)
	since, err := r.stepSince(ctx, step, scope, until)
||||||| 31582146
// reconcileWorkflow walks kind's workflow runs created since this step's own recorded progress,
// in windows, and upserts each run plus (for a concluded run) its jobs. Each completed window
// records the step's progress, but only while every window before it in this pass succeeded: a
// run whose jobs this pass could not fetch must be reachable again on a later pass, so progress
// stops at the window holding it while every later window is still imported.
//
// Returns a combined error naming every run reconcileRun failed on, rather than only logging
// it: a rate-limited or otherwise-failed per-run fetch (most often the jobs listing, since the
// runs listing above it already succeeded) must not let this pass report itself healthy.
// Reads which of a window's completed runs already carry a jobs-unfetchable mark in one bulk
// query (ListUnfetchableRunIDs) per window, instead of reconcileRun running its own
// RunJobsUnfetchable point query once per completed run on every pass -- the overwhelming
// majority of runs were never marked, and this package already bulk-fetches this way one
// function away (ListPartialPullRequests feeding reconcilePartialPullRequests).
func (r *Reconcile) reconcileWorkflow(ctx context.Context, owner, repo, repoFull, workflowPath string, kind DeliveryRunKind, production Production, until time.Time) error {
	step, scope := runsStep(kind), runsProgressScope(repoFull, workflowPath)
	since, err := r.stepSince(ctx, step, scope, until)
=======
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
>>>>>>> f18118e6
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

	if listErr := ListWorkflowRuns(ctx, r.clock, r.github, owner, repo, workflowPath, since, until, runsWindow, nil, visit); listErr != nil {
		return fmt.Errorf("list %s workflow runs: %w", kind, listErr)
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d of %d %s runs failed: %s", len(failures), attempted, kind, strings.Join(failures, "; "))
	}
	return nil
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
func (r *Reconcile) reconcileRun(ctx context.Context, owner, repo, repoFull string, kind DeliveryRunKind, production Production, run FetchedRun, jobsUnfetchable map[int64]bool) error {
||||||| 31582146
// reconcileRun upserts one run -- GitHub's workflow-runs listing already carries the head
// commit's timestamp (head_commit.timestamp, read into FetchedRun.HeadCommitAt by
// github_runs.go's fetchedRunFromItem), unlike the live webhook envelope intake.go handles, which
// re-verifies the whole run against GitHub rather than trusting the envelope -- and, once it has
// concluded, its jobs. A run whose jobs listing already carries a jobs-unfetchable mark
// (jobsUnfetchable, reconcileWorkflow's own bulk ListUnfetchableRunIDs read, from an earlier
// pass's permanent 404) is skipped rather than re-fetched: the same treatment
// completePartialPullRequest gives an already-unfetchable pull request.
func (r *Reconcile) reconcileRun(ctx context.Context, owner, repo, repoFull string, kind DeliveryRunKind, production Production, run FetchedRun, jobsUnfetchable map[int64]bool) error {
=======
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
>>>>>>> f18118e6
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

func mapRunConclusionPtr(raw *string) *DeliveryRunConclusion {
	if raw == nil {
		return nil
	}
	return mapRunConclusion(*raw)
}
