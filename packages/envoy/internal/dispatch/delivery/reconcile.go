// Reconcile refreshes the stored pull request heads and does the work of the events that the intake
// kept. The webhook redelivery sweep recovers missed deliveries.
package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReconcileInterval bounds the wait between delivery reconcile passes.
const ReconcileInterval = 5 * time.Minute

// PullRequestCloses is the close of stale pull requests (package prclose), which a pass runs after its head refresh.
type PullRequestCloses interface {
	ClosePass(ctx context.Context, now time.Time) error
}

// Reconcile wires the reconcile ticker (five minutes unless TickEvery shortens it) to the
// database, the GitHub App client and the event broker. A worker without an App can replay kept events through its reader,
// or replay only the pull request heads it can store without one.
type Reconcile struct {
	pool            *store.Pool
	github          *githubapp.Client
	withoutApp      *githubapp.Client
	replayPulls     bool
	pullReplayAfter owedPullPosition
	events          *events.Broker
	attributor      *Attributor
	branches        *Branches
	prCloses        PullRequestCloses
	ciRepair        *cievents.RepairStep
	testHooks       reconcileHooks
	appCoverage     ProjectAppCoverage
	interval        time.Duration
	gitHubReads     githubreads.Recorder
	pushes          ArchitectureImports
	outcomes        *EventOutcomes
	clock           reconcileClock
	parentReadEvery time.Duration
	buildCommit     string
	log             *slog.Logger
	readsEveryWord  bool
	jobConsumer     *jobConsumerRemoval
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
func (r *Reconcile) ImportPushes(p ArchitectureImports) *Reconcile {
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

func (r *Reconcile) idle() bool {
	return !r.HasApp() && r.withoutApp == nil && !r.replayPulls
}

func (r *Reconcile) Run(ctx context.Context, leases duty.Leases) {
	switch {
	case r.idle():
		slog.Info("dispatch delivery: no GitHub App key — the reconcile is idle")
	case r.replayPulls && r.withoutApp == nil && !r.HasApp():
		slog.Info("dispatch delivery: the reconcile replays kept pull request events without a GitHub reader")
	case !r.HasApp():
		slog.Info("dispatch delivery: no GitHub App key — the reconcile only does the work of the kept events")
	}
	duty.RunJittered(ctx, r.tickInterval(), r.idle, func(ctx context.Context, due time.Time) { r.leasedPass(ctx, leases, due) })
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
	defer func() {
		if err := r.reconcileRepositoryIdentities(ctx); err != nil {
			slog.Error("dispatch delivery: resolve stored repository identities", "error", err)
			githubreads.NoteFailuref(ctx, "resolve stored repository identities: %w", err)
		}
	}()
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
	replayErr := r.replayOwedDeliveries(ctx, now)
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

func (r *Reconcile) pruneDeliveries(ctx context.Context, now time.Time) {
	if _, err := PruneAppliedDeliveries(ctx, r.pool, now.Add(-AppliedDeliveriesKept)); err != nil {
		slog.Error("dispatch delivery: prune the applied deliveries", "error", err)
	}
	if _, err := duty.ExecFenced(ctx, r.pool, `delete from delivery_owed_envelopes where kind = 'workflow'`); err != nil {
		r.logger().Error("dispatch delivery: clear the owed workflow runs", "error", err)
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
		if err := r.expireOwedDeliveries(ctx, now.Add(-owedEnvelopeLifetime)); err != nil {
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
	if err := r.replayOwedDeliveries(ctx, now); err != nil {
		slog.Error("dispatch delivery: replay owed deliveries", "error", err)
	}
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

const reconcileHeadConcurrency = 8

func (r *Reconcile) reconcilePullRequestHeads(ctx context.Context, now time.Time) error {
	if err := (&store.Store{Pool: r.pool}).SettleItemClaimMarks(ctx, ""); err != nil {
		r.logger().Warn("dispatch delivery: settle pull request item marks before the heads are read", "error", err)
	}
	wordsErr := r.reconcileObservedItemClaims(ctx, now)
	if wordsErr != nil {
		wordsErr = fmt.Errorf("read observed pull request words: %w", wordsErr)
	}
	stale, err := StalePullRequestHeads(ctx, r.pool, PullRequestHeadBatch, now, now.Add(-r.tickInterval()/2))
	if err != nil {
		return errors.Join(wordsErr, err)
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
		slog.Warn("dispatch delivery: re-read a pull request head", "repo", head.Repo, "number", head.Number, "error", err)
		githubreads.NoteFailuref(ctx, "re-read the head of %s PR #%d: %w", head.Repo, head.Number, err)
		return nil
	}
	if err := boundedFanOut(ctx, reconcileHeadConcurrency, stale, refresh); err != nil {
		return errors.Join(wordsErr, fmt.Errorf("rate-limited re-reading pull request heads: %w", err))
	}
	return wordsErr
}
