// Reconcile refreshes stored delivery facts and imports pull-request check runs whose webhooks
// are not relayed. The webhook redelivery sweep recovers missed merge and deploy-run deliveries.
package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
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
// (RecordDeployedEvents). A worker without an App can replay kept events through its reader,
// or replay only the pull request heads it can store without one.
type Reconcile struct {
	pool             *store.Pool
	github           *githubapp.Client
	withoutApp       *githubapp.Client
	replayPulls      bool
	pullReplayAfter  owedPullPosition
	events           *events.Broker
	attributor       *Attributor
	branches         *Branches
	prCloses         PullRequestCloses
	ciRepair         *cievents.RepairStep
	ciRepairLimit    time.Duration
	appCoverage      ProjectAppCoverage
	interval         time.Duration
	gitHubReads      githubreads.Recorder
	pushes           PushImports
	outcomes         *EventOutcomes
	clock            reconcileClock
	parentReadEvery  time.Duration
	parentStatesOwed bool
	buildCommit      string
	warnedRuns       map[warnedProductionRun]struct{}
	log              *slog.Logger
	jobConsumer      *jobConsumerRemoval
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

// ReadWithoutApp gives a Reconcile that has no App the reader with which the intake applies events.
// Each pass then does the work of the kept events, deletes what is too old, and reads nothing else
// from GitHub.
func (r *Reconcile) ReadWithoutApp(reader *githubapp.Client) *Reconcile {
	r.withoutApp = reader
	return r
}

// ReplayPullRequestsWithoutReader runs the kept pull request pass for a worker with a pull request intake.
func (r *Reconcile) ReplayPullRequestsWithoutReader(enabled bool) *Reconcile {
	r.replayPulls = enabled
	return r
}

// ImportPushes supplies the architecture importer for replaying a kept push.
func (r *Reconcile) ImportPushes(p PushImports) *Reconcile {
	r.pushes = p
	return r
}

// CountOutcomes sets the counter of the kept events that a pass gives up or finds too old. It is the
// intake's own, because a second one on the registry would print each series twice.
func (r *Reconcile) CountOutcomes(o *EventOutcomes) *Reconcile {
	r.outcomes = o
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

// TickEvery makes Run tick on interval rather than ReconcileInterval. A non-positive interval
// leaves the default in place. cmd/dispatch calls it at each start: with zero in a deployment, and
// in dispatchd-test with DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL, for an end-to-end test whose
// window is seconds rather than minutes.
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

// HasApp reports whether a GitHub App key is configured.
func (r *Reconcile) HasApp() bool {
	return r != nil && r.github != nil
}

const deliveryReconcileLease = "delivery-reconcile"

const PullReplayLease = "delivery-pull-replay"

func (r *Reconcile) pullReplayOnly() bool {
	return r.replayPulls && r.withoutApp == nil && !r.HasApp()
}

func (r *Reconcile) Run(ctx context.Context, leases duty.Leases) {
	idle := !r.HasApp() && r.withoutApp == nil && !r.replayPulls
	switch {
	case idle:
		slog.Info("dispatch delivery: no GitHub App key — the reconcile is idle")
	case r.replayPulls && r.withoutApp == nil && !r.HasApp():
		slog.Info("dispatch delivery: the reconcile replays kept pull request events without a GitHub reader")
	case !r.HasApp():
		slog.Info("dispatch delivery: no GitHub App key — the reconcile only does the work of the kept events")
	}
	duty.RunJittered(ctx, r.tickInterval(), func() bool { return idle }, func(ctx context.Context, due time.Time) { r.leasedPass(ctx, leases, due) })
}

func (r *Reconcile) leasedPass(ctx context.Context, leases duty.Leases, due time.Time) {
	name := deliveryReconcileLease
	if r.pullReplayOnly() {
		name = PullReplayLease
	}
	duty.ExclusiveFenced(ctx, nil, leases, name, due, duty.LeasePeriod(r.tickInterval()), r.runOnce)
}

func (r *Reconcile) runOnce(ctx context.Context) {
	ctx = store.WithBackgroundPass(ctx)
	if !r.HasApp() {
		r.passWithoutApp(ctx, r.clock.Now())
		return
	}
	caller := ctx
	ctx, attempt := githubreads.Begin(ctx, githubreads.DeliveryReconcile)
	defer githubreads.Finish(caller, attempt, r.gitHubReads, nil)
	now := r.clock.Now()
	headErr := r.reconcilePullRequestHeads(ctx, now)
	parentErr := r.ReadParentPullRequests(ctx, now)
	r.pruneDeliveries(ctx, now)
	var closeErr error
	if r.prCloses != nil {
		closeErr = r.prCloses.ClosePass(ctx, now)
	}
	r.runCIRepair(caller)
	r.retireJobConsumer(ctx)
	r.pruneReceipts(ctx, now)
	coverageCtx, cancelCoverage := context.WithTimeout(githubrate.WithCaller(ctx, AppCoverageCaller), time.Minute)
	r.appCoverage.Check(coverageCtx, now, r.pool, r.github, r.logger(), "dispatch delivery")
	cancelCoverage()
	r.pruneChangeLog(ctx)
	_, replayErr := r.replayOwedDeliveries(ctx, nil, kindsThatUse(settingsUnused), now, false, nil)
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
	waiting, headsErr := r.replayOwedDeliveries(ctx, nil, kindsThatUse(settingsForTimeline), now, !errors.Is(err, ErrNoSettings), nil)
	replayErr = errors.Join(replayErr, headsErr)
	endEarly := func(cause error) {
		replayErr = errors.Join(replayErr, r.oweTimelines(ctx, cause, waiting))
		logEarlyFailures()
	}
	if err != nil {
		endEarly(err)
		if errors.Is(err, ErrNoSettings) {
			slog.Info("dispatch delivery: delivery is not configured — its steps are idle and the pull request head pass has run")
			return
		}
		slog.Error("dispatch delivery: read settings for reconcile", "error", err)
		return
	}
	owner, repo, err := refs.SplitGitHubRepo(settings.DeployRepo)
	if err != nil {
		endEarly(err)
		slog.Error("dispatch delivery: deploy_repo setting", "error", err)
		r.fail(ctx, err)
		return
	}

	if _, err := r.github.DeliveryPermissions(ctx, owner, repo); err != nil {
		endEarly(err)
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
	_, timelineErr := r.replayOwedDeliveries(ctx, &settings, kindsThatUse(settingsForTimeline, settingsRequired), now, false, waiting)
	recordRead("replay owed deliveries", errors.Join(replayErr, timelineErr))
	if _, err := RecordProductionDeploys(ctx, r.pool, r.events, settings); err != nil {
		record("record production deploys", err)
	}
	record("warn of deploy runs that count as no deploy", r.warnOfRunsThatCountAsNoDeploy(ctx, settings, now))
	recordRead("attribute merged pull requests to deploys", r.reconcileDeployAttribution(ctx))
	recordRead("move attributions to earlier deploys", r.reconcileDeployAttributionRepair(ctx))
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
}

func (r *Reconcile) pruneDeliveries(ctx context.Context, now time.Time) {
	if _, err := PruneAppliedDeliveries(ctx, r.pool, now.Add(-AppliedDeliveriesKept)); err != nil {
		slog.Error("dispatch delivery: prune the applied deliveries", "error", err)
	}
	if err := r.expireOwedDeliveries(ctx, now.Add(-owedEnvelopeLifetime)); err != nil {
		r.logger().Error("dispatch delivery: expire owed deliveries", "error", err)
	}
}

func (r *Reconcile) pruneReceipts(ctx context.Context, now time.Time) {
	if _, err := cievents.DiscardSettledReceipts(ctx, r.pool, now.Add(contracts.GitHubCIReceiptTTL-AppliedDeliveriesKept)); err != nil {
		slog.Error("dispatch delivery: discard the settled CI receipts", "error", err)
	}
}

func (r *Reconcile) pruneChangeLog(ctx context.Context) {
	if _, err := PruneChanges(ctx, r.pool); err != nil {
		slog.Error("dispatch delivery: prune the change log", "error", err)
	}
}

func (r *Reconcile) passWithoutApp(ctx context.Context, now time.Time) {
	ctx = githubrate.WithCaller(ctx, string(githubreads.DeliveryReconcile))
	if r.withoutApp == nil {
		if !r.replayPulls {
			return
		}
		if _, err := duty.ExecFenced(ctx, r.pool, `
			delete from applied_deliveries a
			where a.effect = $1 and a.applied_at < $2 and not exists (
				select from delivery_owed_envelopes o where o.delivery_guid = a.delivery_id
			)`, effectPullRequestEvent, now.Add(-AppliedDeliveriesKept)); err != nil {
			r.logger().Error("dispatch delivery: prune applied pull request events", "error", err)
		}
		if err := r.expireOwedDeliveries(ctx, now.Add(-BackfillWindow)); err != nil {
			r.logger().Error("dispatch delivery: expire owed pull request events", "error", err)
		}
		if err := r.replayOwedPullHeads(ctx, now); err != nil {
			r.logger().Error("dispatch delivery: replay owed pull request heads", "error", err)
		}
		return
	}
	r.pruneDeliveries(ctx, now)
	r.retireJobConsumer(ctx)
	r.pruneReceipts(ctx, now)
	r.pruneChangeLog(ctx)
	_, replayErr := r.replayOwedDeliveries(ctx, nil, kindsThatUse(settingsUnused), now, false, nil)
	settings, err := GetSettings(ctx, r.pool)
	switch {
	case err == nil:
		_, err = r.replayOwedDeliveries(ctx, &settings, kindsThatUse(settingsForTimeline, settingsRequired), now, false, nil)
		_, deploysErr := RecordProductionDeploys(ctx, r.pool, r.events, settings)
		_, deployedErr := RecordDeployedEvents(ctx, r.pool, settings, r.events)
		err = errors.Join(err, deploysErr, deployedErr)
	case errors.Is(err, ErrNoSettings):
		_, err = r.replayOwedDeliveries(ctx, nil, kindsThatUse(settingsForTimeline), now, false, nil)
	default:
		waiting, headsErr := r.replayOwedDeliveries(ctx, nil, kindsThatUse(settingsForTimeline), now, true, nil)
		err = errors.Join(err, headsErr, r.oweTimelines(ctx, err, waiting))
	}
	if err := errors.Join(replayErr, err); err != nil {
		slog.Error("dispatch delivery: replay owed deliveries", "error", err)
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
	now := r.clock.Now()
	partials, err := ListPartialPullRequests(ctx, r.pool, now)
	if err != nil {
		return fmt.Errorf("list partial pull requests: %w", err)
	}
	complete := func(ctx context.Context, pr DeliveryPullRequest) error {
		return r.completePartialPullRequest(ctx, pr, now)
	}
	if err := boundedFanOut(ctx, reconcilePartialConcurrency, partials, complete); err != nil {
		return fmt.Errorf("rate-limited completing partial pull requests: %w", err)
	}
	return nil
}

// RuleRaiseCallsPerPass is the most GitHub requests one reconcile pass sends reading the rows a
// raised AttributionRuleVersion offers (ListStalePullRequestHeads' rule half). Each attempted
// page counts before it is sent. It bounds a pass, not a clock: each pass runs for one 4.5-minute
// due bucket (duty.LeasePeriod of ReconcileInterval), so the passes due in one UTC clock hour, 14
// buckets, send at most 14 x 60 = 840 requests, and those due in any 60 minutes, 15 buckets, at
// most 900, across every installation, where each bucket is served once. A pass cut short by
// shutdown or by a later holder of the lease, or whose pass record does not commit, leaves its
// bucket unserved, and another pass may serve it (duty.ExclusiveFenced); a pass's requests may also
// fall after the hour its bucket is due in.
const RuleRaiseCallsPerPass = 60

// headRefreshCalls is the most pages one refresh of a head row asks for (readPullRequestHead):
// the pull request, the copy of it the row's url names (readOwnRepository), and its commit list and
// the comparison of its base and head (CommitMessageReads.readAt), each at most maxCommitPages
// pages. Each row of the rule half reserves it before its first request (callBudget.meter); a try
// past the reservation takes a request from the rest of the budget, and a row whose next request
// the budget cannot hold stops there, unwritten, for the next pass.
const headRefreshCalls = 2 + 2*maxCommitPages

// reconcilePullRequestHeads is the head pass: it stamps the rule-raise rows their stored inputs
// settle (settleSameRepositoryHeads), refreshes every row a write left unread and every task pull
// base and repository proof offer (listStaleHeadHalves' direct offers), and then refreshes the
// rule half one row at a time under the pass's budget of RuleRaiseCallsPerPass requests.
// A row whose reservation or whose next request the budget cannot hold stays unwritten under
// its old rule for the next pass. One row at a time, the pass's first row has the
// whole budget, more than the githubPageAttempts tries of each of its pages; rows read side by side
// could each hold a share too small to finish, and each be cut off, so that no row is read. It logs
// the rule half's rows listed, settled from stored inputs, read and deferred, and the requests sent.
func (r *Reconcile) reconcilePullRequestHeads(ctx context.Context, now time.Time) error {
	settled, err := settleSameRepositoryHeads(ctx, r.pool)
	if err != nil {
		return err
	}
	direct, rejudged, err := listStaleHeadHalves(ctx, r.pool, PullRequestHeadBatch, now, now.Add(-r.tickInterval()/2))
	if err != nil {
		return err
	}
	refresh := func(ctx context.Context, head PullRequestHead) error {
		var err error
		if head.taskBaseDue {
			_, err = r.readTaskPullBase(ctx, head, now, r.tickInterval(), false)
		} else if head.PullRepositoryID > 0 {
			err = r.refreshBoundPullRepository(ctx, head, now)
		} else {
			var read headRefresh
			read, err = r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, nil, head.Repo, head.Number, now, headReadMode{})
			if err == nil && read.refused {
				err = settleRefusedAnswer(ctx, r.pool, read.head.PullRequestHead, now)
			}
		}
		if err == nil {
			return nil
		}
		if limited, ok := githubapp.AsRateLimit(err); ok {
			return limited
		}
		if errors.Is(err, errCallBudgetSpent) {
			return err
		}
		slog.Warn("dispatch delivery: re-read a pull request head", "repo", head.Repo, "number", head.Number, "error", err)
		githubreads.NoteFailuref(ctx, "re-read the head of %s PR #%d: %w", head.Repo, head.Number, err)
		return nil
	}
	if err := boundedFanOut(ctx, reconcilePartialConcurrency, direct, refresh); err != nil {
		return fmt.Errorf("rate-limited re-reading pull request heads: %w", err)
	}
	budget := newCallBudget(RuleRaiseCallsPerPass)
	var read, deferred atomic.Int64
	err = boundedFanOut(ctx, 1, rejudged, func(ctx context.Context, head PullRequestHead) error {
		meter := budget.meter(headRefreshCalls)
		if meter == nil {
			deferred.Add(1)
			return nil
		}
		err := refresh(withCallMeter(ctx, meter), head)
		meter.settle()
		if errors.Is(err, errCallBudgetSpent) {
			deferred.Add(1)
			return nil
		}
		read.Add(1)
		return err
	})
	if settled > 0 || len(rejudged) > 0 {
		slog.Info("dispatch delivery: re-judged pull request heads under a raised rule",
			"listed", len(rejudged), "settled", settled, "read", read.Load(), "deferred", deferred.Load(), "calls", budget.spent)
	}
	if err != nil {
		return fmt.Errorf("rate-limited re-reading pull request heads under a raised rule: %w", err)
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

// callMeter is one read's share of a callBudget: the requests reserved for it, and a request past
// them taken from the budget's rest while any is left (charge).
type callMeter struct {
	budget         *callBudget
	reserved, sent int
}

// meter reserves n requests of b for one read, or answers nil where b cannot hold them.
func (b *callBudget) meter(n int) *callMeter {
	if !b.reserve(n) {
		return nil
	}
	return &callMeter{budget: b, reserved: n}
}

// charge takes one request for m before it is sent, from m's reservation or else from the
// budget's rest; it reports false, and takes nothing, where neither holds one.
func (m *callMeter) charge() bool {
	b := m.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	if m.sent == m.reserved {
		if b.left == 0 {
			return false
		}
		b.left--
		b.reserved++
		m.reserved++
	}
	m.sent++
	return true
}

// settle gives the budget back what m reserved and did not send; a nil meter settles nothing.
func (m *callMeter) settle() {
	if m == nil {
		return
	}
	m.budget.mu.Lock()
	reserved, sent := m.reserved, m.sent
	m.budget.mu.Unlock()
	m.budget.settle(reserved, sent)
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
	held, err := storedHeadOf(ctx, r.pool, pr.Repo, pr.Number)
	if err != nil {
		slog.Warn("dispatch delivery: read the stored head before refreshing attribution inputs", "repo", pr.Repo, "number", pr.Number, "error", err)
		return nil
	}
	if !budget.reserve(maxAttributionCalls) {
		return nil
	}
	facts, payload, calls, err := fetchAttributionFacts(ctx, r.clock, r.github, owner, repo, pr.Repo, pr.Number, held.pullID)
	budget.settle(maxAttributionCalls, calls)
	if err == nil {
		inputs := attributionInputsFrom(facts)
		inputs.HeadRepo = new(headRepositoryOf(payload, pr.Repo))
		err = StoreAttributionInputs(ctx, r.pool, pr.Repo, pr.Number, pr.UpdatedAt, inputs,
			sessionTrailers(facts.CommitMessages), payloadIdentity(pr.Repo, held, payload))
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrPullRequestNotFound) {
			slog.Warn("dispatch delivery: store attribution inputs", "repo", pr.Repo, "number", pr.Number, "error", err)
			return nil
		}
	}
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
			if errors.Is(err, errAnotherPullRequest) {
				if storeErr := storeReplacedAttributionInputs(ctx, r.pool, pr.Repo, pr.Number, pr.UpdatedAt, inputs, pr.Title, pr.Sessions); storeErr != nil {
					slog.Warn("dispatch delivery: store back the attribution inputs of a pull request whose number GitHub serves to another", "repo", pr.Repo, "number", pr.Number, "error", storeErr)
				}
			} else if storeErr := StoreGoneAttributionInputs(ctx, r.pool, pr.Repo, pr.Number, pr.UpdatedAt, inputs, pr.Sessions); storeErr != nil {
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

func (r *Reconcile) completePartialPullRequest(ctx context.Context, pr DeliveryPullRequest, now time.Time) error {
	owner, repo, err := refs.SplitGitHubRepo(pr.Repo)
	if err != nil {
		slog.Warn("dispatch delivery: partial pull request", "repo", pr.Repo, "number", pr.Number, "error", err)
		return nil
	}
	fetched, err := fetchCompletingPullRequest(ctx, r.clock, r.pool, r.github, owner, repo, pr.Repo, pr.Number)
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
		r.backOffPartial(ctx, pr, now)
		return nil
	}
	if fetched.MergedAt == nil {
		r.backOffPartial(ctx, pr, now)
		return nil
	}
	if _, err := r.attributor.completePullRequest(ctx, r.clock, r.pool, r.github, owner, repo, pr.Repo, pr.Number, fetched, nil, nil, r.events); err != nil {
		if limited, ok := githubapp.AsRateLimit(err); ok {
			slog.Warn("dispatch delivery: stopped completing partial pull requests: rate limit", "repo", pr.Repo, "number", pr.Number, "error", err)
			return limited
		}
		slog.Warn("dispatch delivery: complete partial pull request; it stays partial, read again after a back-off", "repo", pr.Repo, "number", pr.Number, "error", err)
		githubreads.NoteFailuref(ctx, "complete partial pull request %s #%d: %w", pr.Repo, pr.Number, err)
		r.backOffPartial(ctx, pr, now)
	}
	return nil
}

func (r *Reconcile) backOffPartial(ctx context.Context, pr DeliveryPullRequest, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	if err := backOffPartialPullRequest(ctx, r.pool, pr.Repo, pr.Number, now); err != nil {
		slog.Warn("dispatch delivery: back off a partial pull request", "repo", pr.Repo, "number", pr.Number, "error", err)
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
