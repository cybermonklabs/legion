// Reconcile refreshes stored delivery facts and imports pull-request check runs whose webhooks
// are not relayed. The webhook redelivery sweep recovers missed merge and deploy-run deliveries.
package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReconcileInterval bounds the wait between delivery reconcile passes.
const ReconcileInterval = 5 * time.Minute

// BackfillWindow bounds the history a pull-request checks listing imports.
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
	pool              *store.Pool
	github            *githubapp.Client
	events            *events.Broker
	attributor        *Attributor
	branches          *Branches
	prCloses          PullRequestCloses
	ciRepair          *cievents.RepairStep
	atStart           bool
	interval          time.Duration
	ciResults         *CIResultsRepair
	PassTimeout       time.Duration
	PassDeadline      clock.Deadline
	gitHubReads       githubreads.Recorder
	mergedHeadRecords CIRecords
	clock             reconcileClock
	parentReadEvery   time.Duration
	buildCommit       string
	warnedRuns        map[warnedProductionRun]struct{}
	log               *slog.Logger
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

// ReadMergedHeadCI supplies the listener's CI records for replaying saved merge deliveries.
// Without a reader, reconcile leaves those deliveries for a server that has one.
func (r *Reconcile) ReadMergedHeadCI(records CIRecords) *Reconcile {
	r.mergedHeadRecords = records
	return r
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

func (r *Reconcile) logger() *slog.Logger {
	if r.log != nil {
		return r.log
	}
	return slog.Default()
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
// it.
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
	duty.ExclusiveFenced(ctx, nil, leases, deliveryReconcileLease, due, duty.LeasePeriod(r.tickInterval()), r.runOnce)
}

func (r *Reconcile) runOnce(ctx context.Context) {
	caller := ctx
	ctx, attempt := githubreads.Begin(ctx, githubreads.DeliveryReconcile)
	ctx = withWholeReads(ctx)
	defer githubreads.Finish(caller, attempt, r.gitHubReads, nil)
	now := r.clock.Now()
	headErr := r.reconcilePullRequestHeads(ctx, now)
	parentErr := r.ReadParentPullRequests(ctx, now)
	if _, err := PruneAppliedDeliveries(ctx, r.pool, now.Add(-AppliedDeliveriesKept)); err != nil {
		slog.Error("dispatch delivery: prune the applied deliveries", "error", err)
	}
	if err := expireOwedDeliveries(ctx, r.pool, now.Add(-BackfillWindow), slog.Default()); err != nil {
		slog.Error("dispatch delivery: expire owed deliveries", "error", err)
	}
	var closeErr error
	if r.prCloses != nil {
		closeErr = r.prCloses.ClosePass(ctx, now)
	}
	r.repairCIResults(ctx, now)
	r.runCIRepair(caller)
	var replayErr error
	logEarlyFailures := func() {
		for _, step := range [...]struct {
			name string
			err  error
		}{
			{"reconcile pull request heads", headErr},
			{"reconcile parent pull requests", parentErr},
			{"close pull requests", closeErr},
			{"replay owed deliveries", replayErr},
		} {
			if step.err != nil {
				slog.Error("dispatch delivery: "+step.name, "error", step.err)
				githubreads.NoteFailuref(ctx, "%s: %w", step.name, step.err)
			}
		}
	}
	settings, err := GetSettings(ctx, r.pool)
	if err != nil {
		if errors.Is(err, ErrNoSettings) {
			_, replayErr = r.replayOwedDeliveries(ctx, nil, now, false, nil)
		}
		logEarlyFailures()
		if errors.Is(err, ErrNoSettings) {
			slog.Info("dispatch delivery: delivery is not configured — its steps are idle and the pull request head pass has run")
			return
		}
		slog.Error("dispatch delivery: read settings for reconcile", "error", err)
		return
	}
	kept, replayErr := r.replayOwedDeliveries(ctx, &settings, now, false, nil)
	owner, repo, err := refs.SplitGitHubRepo(settings.DeployRepo)
	if err != nil {
		replayErr = errors.Join(replayErr, r.oweAgain(ctx, kept...))
		logEarlyFailures()
		slog.Error("dispatch delivery: deploy_repo setting", "error", err)
		r.fail(ctx, err)
		return
	}

	if _, err := r.github.DeliveryPermissions(ctx, owner, repo); err != nil {
		replayErr = errors.Join(replayErr, r.oweAgain(ctx, kept...))
		logEarlyFailures()
		slog.Error("dispatch delivery: GitHub App permission check", "error", err)
		githubreads.NoteFailure(ctx, err)
		r.fail(ctx, err)
		return
	}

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

	recordRead("reconcile partial pull requests", r.reconcilePartialPullRequests(ctx))
	recordRead("reconcile pull request heads", headErr)
	recordRead("reconcile parent pull requests", parentErr)
	recordRead("close pull requests", closeErr)
	recordRead("reconcile PR-checks workflow runs", r.reconcileChecksWorkflow(ctx, owner, repo, settings, now))
	r.backfillChecksRuns(ctx, owner, repo, settings, now)
	recordRead("read attribution inputs of stored pull requests", r.reconcileAttributionInputs(ctx))
	if changed, err := r.attributor.AttributePullRequests(ctx, r.pool, r.events, AttributionResolveBatch); err != nil {
		record("attribute stored pull requests", err)
	} else if changed > 0 {
		slog.Info("dispatch delivery: attributed stored pull requests", "changed", changed)
	}
	_, timelineErr := r.replayOwedDeliveries(ctx, &settings, now, true, kept)
	recordRead("replay owed deliveries", errors.Join(replayErr, timelineErr))
	if _, err := RecordProductionDeploys(ctx, r.pool, r.events, settings); err != nil {
		record("record production deploys", err)
	}
	record("warn of deploy runs that count as no deploy", r.warnOfRunsThatCountAsNoDeploy(ctx, settings, now))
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

func runsProgressScope(repoFull, workflowPath string) string {
	return repoFull + " " + workflowPath
}

func runsStepScope(repoFull, workflowPath string, production Production) string {
	applyStep := "none"
	if production.ApplyStep != nil {
		applyStep = strconv.Quote(*production.ApplyStep)
	}
	return fmt.Sprintf("%s production=%q apply=%s", runsProgressScope(repoFull, workflowPath), production.JobNames, applyStep)
}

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

func (r *Reconcile) runsStepSince(ctx context.Context, kind DeliveryRunKind, repoFull, workflowPath, scope string, now time.Time) (time.Time, error) {
	through, err := ReconcileProgressThrough(ctx, r.pool, checksRunsStep, scope)
	if err != nil {
		return time.Time{}, fmt.Errorf("read %s progress: %w", checksRunsStep, err)
	}
	if through.IsZero() {
		if through, err = previousRunsProgress(ctx, r.pool, kind, repoFull, runsProgressScope(repoFull, workflowPath), now); err != nil {
			return time.Time{}, fmt.Errorf("read %s progress: %w", previousRunsStep(kind), err)
		}
	}
	return sinceThrough(through, now), nil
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
	if err := boundedFanOut(ctx, reconcilePartialConcurrency, rowsByPullRequest(partials), r.completePartialPullRequests); err != nil {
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

const maxAttributionCalls = 1 + maxCommitPages + 1

const attributionBackfillRows = attributionBackfillCalls / 2

var errBackfillBudgetSpent = errors.New("the pass's call budget cannot cover the rest of the pull request's history")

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

func (b *callBudget) tryReserve(n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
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
	err = boundedFanOut(ctx, reconcilePartialConcurrency, rowsByPullRequest(unread), func(ctx context.Context, rows []DeliveryPullRequest) error {
		return r.readAttributionInputs(ctx, rows, budget)
	})
	if len(unread) > 0 {
		slog.Info("dispatch delivery: read attribution inputs", "listed", len(unread), "calls", budget.spent)
	}
	if err != nil {
		return fmt.Errorf("rate-limited reading attribution inputs: %w", err)
	}
	return nil
}

func rowsByPullRequest(prs []DeliveryPullRequest) [][]DeliveryPullRequest {
	groups := make([][]DeliveryPullRequest, 0, len(prs))
	at := make(map[pullRequestKey]int, len(prs))
	for i := range prs {
		key := wholeReadKey(prs[i].Repo, prs[i].Number)
		if group, found := at[key]; found {
			groups[group] = append(groups[group], prs[i])
			continue
		}
		at[key] = len(groups)
		groups = append(groups, prs[i:i+1:i+1])
	}
	return groups
}

func (r *Reconcile) readAttributionInputs(ctx context.Context, rows []DeliveryPullRequest, budget *callBudget) error {
	pr := rows[0]
	owner, repo, err := refs.SplitGitHubRepo(pr.Repo)
	if err != nil {
		slog.Warn("dispatch delivery: read attribution inputs", "repo", pr.Repo, "number", pr.Number, "error", err)
		return nil
	}
	if failed := wholeReadOf(ctx, pr.Repo, pr.Number).deferral(); failed != nil {
		r.leaveAttributionInputs(ctx, rows, failed)
		return nil
	}
	readBefore := !slices.ContainsFunc(rows, func(row DeliveryPullRequest) bool { return row.Attribution == nil })
	reserved := maxAttributionCalls
	if !budget.reserve(reserved) {
		return nil
	}
	facts, headRepo, calls, keysOnly, err := r.attributor.fetchAttributionFacts(ctx, r.clock, r.logger(), r.github, r.pool, r.events, owner, repo, pr.Repo, pr.Number, readBefore,
		func(pagesLeft int) error {
			if !budget.tryReserve(pagesLeft) {
				return errBackfillBudgetSpent
			}
			reserved += pagesLeft
			return nil
		})
	budget.settle(reserved, calls)
	if err != nil {
		if limited, ok := githubapp.AsRateLimit(err); ok {
			slog.Warn("dispatch delivery: stopped reading attribution inputs: rate limit", "repo", pr.Repo, "number", pr.Number, "error", err)
			return limited
		}
		if errors.Is(err, errBackfillBudgetSpent) || errors.Is(err, errWholeReadNotApplied) || historyRefusedForGood(err) {
			r.leaveAttributionInputs(ctx, rows, err)
			if historyRefusedForGood(err) {
				if refusalErr := r.attributor.applyHistoryRefusal(ctx, r.pool, r.events, pr.Repo, pr.Number); refusalErr != nil {
					slog.Warn("dispatch delivery: store the refusal of a pull request's whole history", "repo", pr.Repo, "number", pr.Number, "error", refusalErr)
				}
			}
			return nil
		}
		if errors.Is(err, ErrPullRequestNotFound) || errors.Is(err, githubapp.ErrNoInstallation) {
			for _, row := range rows {
				r.storeGoneAttributionInputs(ctx, row, err)
			}
			return nil
		}
		slog.Warn("dispatch delivery: read attribution inputs", "repo", pr.Repo, "number", pr.Number, "error", err)
		githubreads.NoteFailuref(ctx, "read attribution inputs of %s PR #%d: %w", pr.Repo, pr.Number, err)
		return nil
	}
	inputs := attributionInputsFrom(facts)
	inputs.HeadRepo = &headRepo
	sessions := nonNil(sessionTrailers(facts.CommitMessages))
	if keysOnly {
		sessions = nil
	}
	for _, row := range rows {
		if err := StoreAttributionInputs(ctx, r.pool, row.Repo, row.Number, row.UpdatedAt, inputs, sessions); err != nil {
			slog.Warn("dispatch delivery: store attribution inputs", "repo", row.Repo, "number", row.Number, "error", err)
		}
	}
	if mark := facts.wholeKeys; mark != nil {
		if err := markWholeKeys(ctx, r.pool, pr.Repo, pr.Number, *mark, inputs.CommitKeys, inputs.CommitTrailerKeys); err != nil {
			slog.Warn("dispatch delivery: mark the whole history's commit keys", "repo", pr.Repo, "number", pr.Number, "error", err)
		}
	}
	return nil
}

func (r *Reconcile) leaveAttributionInputs(ctx context.Context, rows []DeliveryPullRequest, cause error) {
	if !historyRefusedForGood(cause) {
		slog.Info("dispatch delivery: a pull request's history is left for a later pass", "repo", rows[0].Repo, "number", rows[0].Number, "error", cause)
		return
	}
	slog.Info("dispatch delivery: a pull request's whole history is refused for good; its read backs off", "repo", rows[0].Repo, "number", rows[0].Number, "error", cause)
	for _, pr := range rows {
		if err := backOffAttributionRead(ctx, r.pool, pr.Repo, pr.Number, pr.UpdatedAt); err != nil {
			slog.Warn("dispatch delivery: back off the attribution read of a pull request", "repo", pr.Repo, "number", pr.Number, "error", err)
		}
	}
}

func (r *Reconcile) storeGoneAttributionInputs(ctx context.Context, pr DeliveryPullRequest, cause error) {
	if pr.Attribution == nil {
		if err := MarkPullRequestUnfetchable(ctx, r.pool, pr.Repo, pr.Number, cause.Error()); err != nil {
			slog.Warn("dispatch delivery: mark pull request unfetchable", "repo", pr.Repo, "number", pr.Number, "error", err)
		}
		return
	}
	inputs := *pr.Attribution
	if inputs.HeadRepo == nil {
		headRepo, err := goneHeadRepository(ctx, r.pool, pr.Repo, pr.Number)
		if err != nil {
			slog.Warn("dispatch delivery: read the head row of a gone pull request", "repo", pr.Repo, "number", pr.Number, "error", err)
			return
		}
		inputs.HeadRepo = &headRepo
	}
	if err := StoreGoneAttributionInputs(ctx, r.pool, pr.Repo, pr.Number, pr.UpdatedAt, inputs, pr.Sessions); err != nil {
		slog.Warn("dispatch delivery: store back the attribution inputs of a gone pull request", "repo", pr.Repo, "number", pr.Number, "error", err)
	}
}

func (r *Reconcile) completePartialPullRequests(ctx context.Context, rows []DeliveryPullRequest) error {
	pr := rows[0]
	owner, repo, err := refs.SplitGitHubRepo(pr.Repo)
	if err != nil {
		slog.Warn("dispatch delivery: partial pull request", "repo", pr.Repo, "number", pr.Number, "error", err)
		return nil
	}
	if failed := wholeReadOf(ctx, pr.Repo, pr.Number).deferral(); failed != nil {
		r.leavePartialPullRequests(ctx, rows, failed)
		return nil
	}
	fetched, err := FetchPullRequest(ctx, r.clock, r.github, owner, repo, pr.Number)
	if err != nil {
		if limited, ok := githubapp.AsRateLimit(err); ok {
			slog.Warn("dispatch delivery: stopped completing partial pull request: rate limit", "repo", pr.Repo, "number", pr.Number, "error", err)
			return limited
		}
		if errors.Is(err, ErrPullRequestNotFound) || errors.Is(err, githubapp.ErrNoInstallation) {
			for _, row := range rows {
				if markErr := MarkPullRequestUnfetchable(ctx, r.pool, row.Repo, row.Number, err.Error()); markErr != nil {
					slog.Warn("dispatch delivery: mark pull request unfetchable", "repo", row.Repo, "number", row.Number, "error", markErr)
				}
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
	messages, err := r.attributor.completionHistory(ctx, r.clock, r.logger(), r.pool, r.events, r.github, owner, repo, pr.Repo, pr.Number, fetched, nil)
	if err != nil {
		return r.partialCompletionFailed(ctx, rows, err)
	}
	for i, row := range rows {
		if _, err := r.attributor.storeCompletion(ctx, r.pool, row.Repo, row.Number, fetched, messages, nil); err != nil {
			if stop := r.partialCompletionFailed(ctx, rows[i:i+1], err); stop != nil {
				return stop
			}
		}
	}
	return nil
}

func (r *Reconcile) partialCompletionFailed(ctx context.Context, rows []DeliveryPullRequest, err error) error {
	if limited, ok := githubapp.AsRateLimit(err); ok {
		slog.Warn("dispatch delivery: stopped completing partial pull requests: rate limit", "repo", rows[0].Repo, "number", rows[0].Number, "error", err)
		return limited
	}
	if historyRefusedForGood(err) {
		r.leavePartialPullRequests(ctx, rows, err)
		return nil
	}
	slog.Warn("dispatch delivery: complete partial pull request; it stays partial for the next pass", "repo", rows[0].Repo, "number", rows[0].Number, "error", err)
	githubreads.NoteFailuref(ctx, "complete partial pull request %s #%d: %w", rows[0].Repo, rows[0].Number, err)
	return nil
}

func (r *Reconcile) leavePartialPullRequests(ctx context.Context, rows []DeliveryPullRequest, cause error) {
	if !historyRefusedForGood(cause) {
		slog.Info("dispatch delivery: a partial pull request's history is left for a later pass", "repo", rows[0].Repo, "number", rows[0].Number, "error", cause)
		return
	}
	slog.Info("dispatch delivery: a partial pull request's whole history is refused for good; it is marked unfetchable", "repo", rows[0].Repo, "number", rows[0].Number, "error", cause)
	for _, pr := range rows {
		if err := MarkPullRequestUnfetchable(ctx, r.pool, pr.Repo, pr.Number, cause.Error()); err != nil {
			slog.Warn("dispatch delivery: mark pull request unfetchable", "repo", pr.Repo, "number", pr.Number, "error", err)
		}
	}
}

const runsWindow = 100

const checksRunsStep = "runs/pr_checks/production"

func previousRunsStep(kind DeliveryRunKind) string {
	return "runs/" + string(kind)
}

type jobReads struct {
	read, skipped int
}

func (r *Reconcile) reconcileChecksWorkflow(ctx context.Context, owner, repo string, settings DeliverySettings, until time.Time) error {
	repoFull, workflowPath := settings.DeployRepo, settings.PRChecksWorkflowPath
	if sameWorkflow(workflowPath, settings.DeployWorkflowPath) {
		return nil
	}
	var reads jobReads
	defer func() {
		slog.Info("dispatch delivery: reconcile workflow run jobs", "jobs_read", reads.read, "jobs_skipped", reads.skipped)
	}()
	production := settings.Production()
	scope := runsStepScope(repoFull, workflowPath, production)
	since, err := r.runsStepSince(ctx, DeliveryRunKindPRChecks, repoFull, workflowPath, scope, until)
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
			return fmt.Errorf("list PR-checks runs whose jobs the pass skips: %w", err)
		}
		windowFailed := false
		for _, run := range runs {
			attempted++
			err := r.storeListedCheckRun(ctx, owner, repo, repoFull, production, run, skipJobs, &reads)
			if err == nil {
				continue
			}
			slog.Warn("dispatch delivery: reconcile run", "repo", repoFull, "run_id", run.RunID, "error", err)
			failures = append(failures, fmt.Sprintf("run %d: %s", run.RunID, err))
			windowFailed = true
			if limited, ok := githubapp.AsRateLimit(err); ok {
				blocked = true
				return fmt.Errorf("%d of %d PR-checks runs attempted before a rate limit stopped the rest: %s: %w",
					len(failures), attempted, strings.Join(failures, "; "), limited)
			}
		}
		if windowFailed {
			blocked = true
		}
		if blocked {
			return nil
		}
		if err := RecordReconcileProgress(ctx, r.pool, checksRunsStep, scope, windowUntil); err != nil {
			blocked = true
			failures = append(failures, fmt.Sprintf("record PR-checks progress: %s", err))
		}
		return nil
	}

	if listErr := ListWorkflowRuns(githubapp.Unconditional(ctx), r.clock, r.github, owner, repo, workflowPath, since, until, runsWindow, githubapp.WorkflowRunsPageSize, nil, visit); listErr != nil {
		return fmt.Errorf("list PR-checks workflow runs: %w", listErr)
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d of %d PR-checks runs failed: %s", len(failures), attempted, strings.Join(failures, "; "))
	}
	return nil
}

func (r *Reconcile) storeListedCheckRun(ctx context.Context, owner, repo, repoFull string, production Production, run FetchedRun, skipJobs map[int64]bool, reads *jobReads) error {
	if err := UpsertRun(ctx, r.pool, StoredRun(repoFull, DeliveryRunKindPRChecks, run)); err != nil {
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
	if superseded, err := runSuperseded(ctx, r.pool, repoFull, run.RunID, run.RunAttempt); err != nil || superseded {
		return err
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
