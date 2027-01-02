package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WindowReconcileInterval is the ordinary repository reconcile's period.
const WindowReconcileInterval = 5 * time.Minute

const windowRulePages = 10

//carry:part window_pull_reads.go

const windowReplayHorizon = 72 * time.Hour

// WindowReconcile is the merge window's reconcile pass over the repositories of
// DISPATCH_MERGE_WINDOW_REPOS.
type WindowReconcile struct {
	windowHooks

	pool                *store.Pool
	github              *githubapp.Client
	ci                  cievents.Reader
	legacyCI            CIRecords
	repos               []string
	every               []string
	readiness           []string
	logger              *slog.Logger
	attributor          *Attributor
	broker              *events.Broker
	clock               clock.Clock
	rulesMu             sync.Mutex
	readinessWaitMu     sync.Mutex
	readinessWaitWarned map[string]time.Time
	readinessDueMu      sync.Mutex
	readinessDueAt      map[string]time.Time
	readinessComplete   map[string]bool
	rules               *BranchRulesReader
	events              WindowEventFeed
	verdictAppID        string
	refreshBranches     bool
	branchRefreshScope  string
}

// NewWindowReconcile builds the reconcile of repos, reading each head's checks from ci, Dispatch's
// CI record (cievents.StoreReader in the server). A nil logger is the default logger. Its
// attributor, until WithHeads gives it the process's own, is one of its own whose merge window is
// repos (Attributor.WithMergeWindow).
func NewWindowReconcile(pool *store.Pool, github *githubapp.Client, ci cievents.Reader, repos []string, logger *slog.Logger) *WindowReconcile {
	return &WindowReconcile{pool: pool, github: github, ci: ci, repos: slices.Clone(repos), logger: cmp.Or(logger, slog.Default()),
		attributor: NewAttributor().WithMergeWindow(repos), clock: clock.Real()}
}

// WithHeads has the reconcile write the head rows it writes (headRow) by the process's own
// attribution, with its merge window, and append their attribution events through broker.
func (r *WindowReconcile) WithHeads(attributor *Attributor, broker *events.Broker) *WindowReconcile {
	r.attributor, r.broker = attributor, broker
	return r
}

func (r *WindowReconcile) WithRepositoryBranchRefresh(repository string) *WindowReconcile {
	r.refreshBranches = true
	r.branchRefreshScope = repository
	return r
}

// WithVerdictApp has the reconcile's view of a head's checks keep the tester and architect runs of
// the App appID alone (DISPATCH_VERDICT_APP_ID), as contracts.ReviewerVerdictDecision says; "" keeps
// none of them.
func (r *WindowReconcile) WithVerdictApp(appID string) *WindowReconcile {
	r.verdictAppID = appID
	return r
}

func (r *WindowReconcile) WithLegacyCI(reader CIRecords) *WindowReconcile {
	r.legacyCI = reader
	return r
}

// WithEveryPullRequest records all open pull requests of the named repositories,
// where Legion can publish a verdict regardless of approval.
func (r *WindowReconcile) WithEveryPullRequest(repos []string) *WindowReconcile {
	r.every = slices.Clone(repos)
	return r
}

// WithGitHubReadiness records GitHub readiness for these repositories without changing
// which pull requests the evaluator admits.
func (r *WindowReconcile) WithGitHubReadiness(repos []string) *WindowReconcile {
	r.readiness = slices.Clone(repos)
	return r
}

// WithBranchRules has the reconcile's reads of a branch's rules, its readiness reads and its pass's
// read for its first check reads, read through rules, the reader that the window's decisions and
// the merge bot share, so all of them share its validators.
func (r *WindowReconcile) WithBranchRules(rules *BranchRulesReader) *WindowReconcile {
	r.rulesMu.Lock()
	r.rules = rules
	r.rulesMu.Unlock()
	return r
}

func (r *WindowReconcile) branchRules() *BranchRulesReader {
	r.rulesMu.Lock()
	defer r.rulesMu.Unlock()
	if r.rules == nil {
		r.rules = NewBranchRulesReader(r.github, r.clock)
	}
	return r.rules
}

type windowRepo struct{ full, owner, name string }

func (repo windowRepo) gitHubName() string { return repo.owner + "/" + repo.name }

func settingRepo(full string) (windowRepo, error) {
	owner, name, err := refs.SplitGitHubRepo(full)
	if err != nil {
		return windowRepo{}, err
	}
	return windowRepo{full: full, owner: owner, name: name}, nil
}

func (repo windowRepo) spelledAs(nameWithOwner string) (windowRepo, error) {
	owner, name, err := refs.SplitGitHubRepo(nameWithOwner)
	if err != nil {
		return windowRepo{}, fmt.Errorf("the repository's name could not be read: %w", err)
	}
	return windowRepo{full: repo.full, owner: owner, name: name}, nil
}

//carry:part window_pass_cost.go

const (
	windowReconcileLease = "merge-window-reconcile"
	windowPassTimeout    = 4 * time.Minute
	windowWakeGap        = 2 * time.Second
	windowHeadReads      = 20
	windowLinkRetryAfter = time.Minute
	windowBaseLag        = time.Minute
)

// Run runs the reconcile until ctx ends. The ordinary repair passes and refreshes share one
// woken loop (duty.RunWoken) and one lease. A nonzero interval, which only a test sets (the
// server's DISPATCH_TEST_LEASE_INTERVAL), sets both the repair-pass period and the minimum attempt
// gap on that loop, but no bound of a pass. Zero uses WindowReconcileInterval for the period and
// windowWakeGap for the gap: attempts on that loop start at least the gap apart. The schedule and
// retries use the reconcile's clock. The lease is duty.ExclusiveFenced's, and each write of a pass
// or a refresh is fenced by its generation (duty.BeginFenced), so a holder that lost the lease
// writes nothing once a later holder has taken it.
//
//   - A Sweep at start and every interval after, under duty.ExclusiveFenced with that
//     period, so one process serves each period: a repository's cold start where one is owed, and
//     otherwise its bounded repair (window_repair.go). A tick whose pass this process could not
//     run stays owed until a pass of its own runs or the period's record says another process
//     served it (duty.PeriodServed): the lease is shared with the refreshes, so a lease held
//     elsewhere may be a sibling's refresh, which serves no period. While a pass is owed this
//     process tries the pass again a gap later and makes no refresh, so no refresh of its own
//     consumes the period either.
//   - With readiness enabled and the event feed wired, splitReadinessWake gives each wake to
//     the ordinary loop and a separate bounded reader under repairLeases. It repairs observed
//     subjects without waiting for the ordinary census and never records repository coverage.
//   - With readiness enabled, readGitHubReadinessAtStart makes one complete read at start, tried
//     again after a failed read with waits that double from one second up to five minutes, and,
//     after a try that ran, sooner when a repository whose last read was complete is due again
//     (a try that the lease refused waits its whole wait), until every readiness repository holds
//     coverage. Then runGitHubReadinessSweep uses sweepLeases on its own schedule. A sweep reads
//     each readiness repository on its own, at the same time as the others: at start and on each
//     try again at once, and on the schedule once five minutes have passed since its last read
//     began. While the first read of another repository of the sweep has not ended, a repository
//     whose read has ended reads again on that same rule. The sweep ends when its last first read
//     ends: it cancels each second read still running, its completion stamp and a wait to ask
//     GitHub again included, and waits for them to stop. A second read that ends with an error
//     once the sweep has begun to end counts as cut short: its repository stays due as from the
//     read before it, and its error is not an error of the sweep, though its census log line
//     records it. So a slow first read holds neither the read nor the next read of another
//     repository, and a slow second read does not hold the sweep. The schedule's next sweep is at
//     the earliest due time, and a sweep that the lease refused, as a sibling held it or had
//     served the period, tries again at the start of the next five-minute period. Each process
//     keeps its own due times, so a process whose sweep follows a sibling's reads at once each
//     repository it has not read itself. Repositories of one owner share one installation's slot
//     for bulk GraphQL requests, one request in flight at a time across processes, and each read
//     paces itself after each answer on its own. Each read that comes to the end of its full read
//     renews repository coverage, also where each confirming list saw the open pull requests
//     move, though some of them stay unread: each open pull request it did not answer is made
//     unread, and the repair reads it again. A read of the sweep wakes the repair in the transaction
//     that stores what the repair owes, so a read that the sweep cuts short loses no wake.
func (r *WindowReconcile) Run(ctx context.Context, leases, repairLeases, sweepLeases duty.Leases, wake <-chan struct{}, interval time.Duration) {
	if r == nil || (len(r.repos) == 0 && !r.refreshBranches) {
		return
	}
	gap := interval
	if interval == 0 {
		interval, gap = WindowReconcileInterval, windowWakeGap
	}
	if len(r.readiness) != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		if r.events != nil && wake != nil {
			wake = r.splitReadinessWake(ctx, repairLeases, wake)
		}
		go func() {
			r.readGitHubReadinessAtStart(ctx, sweepLeases)
			r.runGitHubReadinessSweep(ctx, sweepLeases, r.nextReadinessRead())
		}()
	}
	var refreshAfterPass bool
	pass := func(ctx context.Context) {
		whole, err := r.Sweep(ctx)
		refreshAfterPass = err != nil || !whole
		if err != nil {
			r.logger.Error("dispatch: merge window reconcile", "error", err)
		}
		if r.refreshBranches && ctx.Err() == nil {
			if err := refreshRepositoryBranches(ctx, r.pool, r.broker, r.github, r.branchRefreshScope); err != nil && ctx.Err() == nil {
				r.logger.Warn("dispatch: refresh repository default branches", "error", err)
			}
		}
	}
	refresh := func(ctx context.Context) {
		if err := r.Refresh(ctx); err != nil {
			r.logger.Error("dispatch: merge window refresh", "error", err)
		}
	}
	due := r.clock.Now()
	var owed time.Time
	retry := func() time.Time {
		if again := r.clock.Now().Add(duty.Jittered(gap)); again.Before(due) {
			return again
		}
		return due
	}
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:   wake,
		MinGap: gap,
		Clock:  r.clock,
		Hooks:  r.passLoopHooks(),
		Pass: func(ctx context.Context) time.Time {
			if now := r.clock.Now(); !now.Before(due) {
				owed = due
				for !due.After(now) {
					due = due.Add(interval)
				}
			}
			if !owed.IsZero() {
				if duty.ExclusiveFenced(ctx, r.logger, leases, windowReconcileLease, owed, interval, pass) {
					owed = time.Time{}
					if refreshAfterPass {
						return retry()
					}
					return due
				}
				if served, err := duty.PeriodServed(ctx, r.pool, windowReconcileLease, owed, interval); err != nil || !served {
					if err != nil && ctx.Err() == nil {
						r.logger.Error("dispatch: merge window reconcile: read whether the period was served", "error", err)
					}
					return retry()
				}
				owed = time.Time{}
			}
			if duty.ExclusiveFenced(ctx, r.logger, leases, windowReconcileLease, time.Time{}, 0, refresh) {
				return due
			}
			return retry()
		},
	})
}

// Refresh first records each force push owed, when it starts, to one of its repositories
// (markOwedBaseMoves), which needs no GitHub read, so no failed read keeps it owed. It waits for
// locks as Sweep does, and a failure is logged and leaves the push owed. It then repairs queue
// state and issue links. Independent readers renew GitHub readiness after events and on the
// complete sweep's own schedule.
func (r *WindowReconcile) Refresh(ctx context.Context) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(store.WithBackgroundPass(ctx), mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	var errs []error
	var cost windowPassCost
	r.markOwedBaseMoves(ctx)
	for _, full := range r.repos {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var queueDue bool
		if err := r.pool.QueryRow(ctx, `
			select exists (select from pull_request_window_facts where repo = $1 and queue_request is not null)
				and not exists (select from pull_request_window_facts where repo = $1 and queue_retry_at > clock_timestamp())`,
			full).Scan(&queueDue); err != nil {
			errs = append(errs, fmt.Errorf("merge window refresh %s: %w", full, err))
			if ctx.Err() != nil {
				break
			}
			continue
		}
		errs = append(errs, r.refreshReads(cost.requests.Observe(ctx, repo.full), repo, queueDue, &cost)...)
		if ctx.Err() != nil {
			break
		}
	}
	r.logUnread(&cost)
	if requests := cost.requests.Counts(); len(requests) > 0 || cost.queries > 0 || cost.linkedHeadsRead > 0 {
		r.logger.Info("dispatch: merge window refresh", "failed", len(errs), "queries", cost.queries, "points", cost.points,
			"github_time", cost.github, "wait", cost.wait, "checks_unread", cost.checksUnread,
			"queue_entries_unread", cost.queueEntriesUnread, "heads_written", cost.headsWritten,
			"heads_repaired", cost.headsRepaired, "heads_read", cost.linkedHeadsRead, "missing_pull_aliases", cost.missingPullAliases,
			"requests", requests)
	}
	return errors.Join(errs...)
}

func (r *WindowReconcile) refreshReads(ctx context.Context, repo windowRepo, queueDue bool, cost *windowPassCost) []error {
	var errs []error
	failed := func(what string, err error) bool {
		errs = append(errs, fmt.Errorf("merge window %s %s: %w", what, repo.full, err))
		_, limited := githubapp.AsRateLimit(err)
		return limited || ctx.Err() != nil
	}
	if queueDue {
		if _, err := r.readQueue(ctx, repo, cost); err != nil && failed("queue", err) {
			return errs
		}
	}
	if err := r.readLinkedHeads(ctx, repo, cost, false); err != nil && failed("linked pull requests", err) {
		return errs
	}
	return errs
}

func (r *WindowReconcile) repositoriesByAttempt(ctx context.Context) ([]string, error) {
	rows, err := r.pool.Query(ctx, `
		select configured.repo
		from unnest($1::text[]) with ordinality as configured(repo, position)
		left join merge_window_reconcile_attempts attempts on attempts.repo = configured.repo
		order by attempts.first_at nulls first, configured.position`, r.repos)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (r *WindowReconcile) readRepository(ctx context.Context, full string, wantWhole bool, through *windowEventsThrough, cost *windowPassCost) (whole bool, err error) {
	stage := "repository setup"
	begin := r.clock.Now()
	var left []string
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", stage, err)
		}
		message := "dispatch: merge window repository repair"
		if whole {
			message = "dispatch: merge window repository read"
		}
		attrs := []any{"repo", full, "complete", err == nil, "stage", stage, "error", err, "wall", r.clock.Now().Sub(begin)}
		if !whole && err == nil {
			attrs = append(attrs, "left", append([]string{}, left...))
		}
		r.logger.Info(message, attrs...)
	}()
	whole = wantWhole
	repo, err := settingRepo(full)
	if err != nil {
		return whole, err
	}
	ctx = cost.requests.Observe(ctx, repo.full)
	var prior, storedBranch string
	var priorMovedAt *time.Time
	if err := r.pool.QueryRow(ctx, `select followed_commit, followed_branch, base_moved_at from merge_window_repositories where repo = $1`, full).Scan(&prior, &storedBranch, &priorMovedAt); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return whole, err
	}
	if err := markWindowOwedBaseMoves(ctx, r.pool, full); err != nil {
		r.logger.Warn("dispatch: merge window: owed base moves not applied before the GitHub reads; they stay owed, and the read tries again once those reads succeed",
			"repo", full, "error", err)
	}
	stage = "queue"
	queue, err := r.readQueue(ctx, repo, cost)
	if err != nil {
		return whole, err
	}
	if repo, err = repo.spelledAs(queue.nameWithOwner); err != nil {
		return whole, err
	}
	stage = "base moves"
	newest, newestMovedAt, err := r.newestCommit(ctx, full, queue.branch)
	if err != nil {
		return whole, err
	}
	renamed, known, knownMovedAt := storedBranch != "" && storedBranch != queue.branch, prior, priorMovedAt
	if renamed {
		known, knownMovedAt = newest, newestMovedAt
	}
	moved := renamed || prior != "" && queue.base != prior
	whole = whole || moved
	lagging, comparison := false, ""
	justMoved := func(at *time.Time) bool { return at != nil && at.After(queue.started.Add(-windowBaseLag)) }
	markLostMove := func() error {
		_, err := markWindowLostBaseMove(ctx, r.pool, full, queue.branch, storedBranch, prior, priorMovedAt)
		return err
	}
	if known != "" && queue.base != known {
		if comparison, err = r.compareWithBranch(ctx, full, queue.base, known); err != nil {
			return whole, err
		}
		late := comparison == "ahead" && justMoved(knownMovedAt)
		lagging = late && !renamed
		switch {
		case lagging:
			whole, moved = wantWhole, false
		case !late && comparison != "behind" && comparison != "identical":
			if err := markLostMove(); err != nil {
				return whole, err
			}
		}
	}
	if !lagging && queue.base != "" {
		aheadOf, wentBack := "", false
		if newest != "" && newest != queue.base {
			if newest != known {
				if comparison, err = r.compareWithBranch(ctx, full, queue.base, newest); err != nil {
					return whole, err
				}
				if comparison == "ahead" && !justMoved(newestMovedAt) {
					whole = true
					if err := markLostMove(); err != nil {
						return whole, err
					}
				}
			}
			wentBack = comparison == "ahead"
			if comparison == "behind" || comparison == "identical" {
				aheadOf = newest
			}
		}
		if err := duty.WriteFenced(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			_, err := recordBaseTip(ctx, tx, full, queue.branch, queue.base, aheadOf, wentBack, queue.started)
			return err
		}); err != nil {
			return whole, err
		}
	}
	if err := markWindowOwedBaseMoves(ctx, r.pool, full); err != nil {
		return whole, err
	}
	// The pass records no rules on this row: each decision reads the rules GitHub applies to the
	// default branch (mergewindow.Evaluator.ReadBranchRules) and records them there. The pass reads
	// them only for its first check reads, whose required_check_started_at needs the required
	// checks and their Apps at the moment of the read (withWindowCheckRules, windowCheckRulesOf).
	stage = "branch rules"
	rules, err := r.readRules(ctx, repo, queue.branch)
	if err != nil {
		return whole, err
	}
	ctx = withWindowCheckRules(ctx, windowCheckRules{repo: full, required: rules.Required, apps: rules.Checks.CheckApps})
	keep := func(err error) error {
		if moved {
			return err
		}
		return r.keepReadAtWhileCaughtUp(ctx, full, through, err)
	}
	stage = "linked heads"
	if err := r.readLinkedHeads(ctx, repo, cost, true); err != nil {
		return whole, keep(err)
	}
	if whole {
		if stage, err = r.completePullRequests(ctx, repo, cost); err != nil {
			return whole, keep(err)
		}
	} else {
		stage = "repairs"
		if left, err = r.repairPullRequests(ctx, repo, cost); err != nil {
			return whole, keep(err)
		}
	}
	complete := whole && !lagging
	whole = complete
	stage = "prune checks"
	if _, err := duty.ExecFenced(ctx, r.pool, `
		delete from pull_request_window_checks c
		where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval
			and not exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`,
		full, queue.started, windowReplayHorizon); err != nil {
		return whole, err
	}
	if _, err := duty.ExecFenced(ctx, r.pool, `
		delete from merge_window_repairs d where d.repo = $1
			and exists (select from pull_request_heads h where lower(h.repo) = lower(d.repo) and h.number = d.number and h.state <> 'open')`,
		full); err != nil {
		return whole, err
	}
	var readAt *time.Time
	switch {
	case complete:
		readAt = &queue.started
	case r.caughtUp(ctx, through):
		readAt = &through.at
	default:
		left = append(left, windowLeftEvents)
	}
	forced := 0
	if slices.Contains(left, windowLeftBound) || slices.Contains(left, windowLeftEvents) {
		forced = windowColdReadPeriods - 1
	}
	if _, err := duty.ExecFenced(ctx, r.pool, `
		delete from pull_request_event_window_checks c
		where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval
			and not exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`,
		full, queue.started, windowReplayHorizon); err != nil {
		return whole, err
	}
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_check_first_reads c
		where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval
			and not exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`,
		full, queue.started, windowReplayHorizon); err != nil {
		return whole, err
	}
	stage = "record repository"
	err = writeRepositoryBranch(ctx, r.pool, r.broker, full, queue.branch, queue.started, func(writeCtx context.Context, tx pgx.Tx) error {
		var turned bool
		// turned: this read changes whether the repository's merge window check is public, as the
		// project hold's privacy gate reads it (attributionPublicCheckHides): a row no read recorded
		// as private counts as public there, and a repository with no row as not a merge window one.
		err := tx.QueryRow(writeCtx, `select coalesce((select w.private is not true from merge_window_repositories w
			where lower(w.repo) = lower($1)), false) <> $2::boolean`, full, !queue.private).Scan(&turned)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(writeCtx, `
		insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at, reviews_read, private, complete_read_at)
		values ($1, $2, $3, '{}', coalesce($4, $7::timestamptz), false, $8, case when $6 then $7::timestamptz end)
		on conflict (repo) do update set followed_branch = excluded.followed_branch,
			followed_commit = case when not $10 and (merge_window_repositories.followed_commit = $5 and merge_window_repositories.base_moved_at is not distinct from $11::timestamptz
					or merge_window_repositories.followed_branch <> excluded.followed_branch)
				then excluded.followed_commit else merge_window_repositories.followed_commit end,
			code_owners_owed = merge_window_repositories.code_owners_owed or merge_window_repositories.followed_branch <> excluded.followed_branch,
			required_checks = case when merge_window_repositories.followed_branch = excluded.followed_branch
				then merge_window_repositories.required_checks else '{}' end,
			required_check_apps = case when merge_window_repositories.followed_branch = excluded.followed_branch
				then merge_window_repositories.required_check_apps end,
			merge_queue = case when merge_window_repositories.followed_branch = excluded.followed_branch
				then merge_window_repositories.merge_queue end,
			reviews_read = merge_window_repositories.reviews_read and merge_window_repositories.followed_branch = excluded.followed_branch,
			read_at = coalesce($4::timestamptz, merge_window_repositories.read_at), private = excluded.private,
			complete_read_at = coalesce(excluded.complete_read_at, merge_window_repositories.complete_read_at),
			repair_passes = case when $6 then 0 else greatest(merge_window_repositories.repair_passes + 1, $9::bigint) end`,
			full, queue.branch, queue.base, readAt, prior, complete, queue.started, queue.private, forced, lagging, priorMovedAt); err != nil {
			return err
		}
		_, err = tx.Exec(writeCtx, hiddenCreditReadsOwed, full, turned, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
		return err
	})
	return whole, err
}

func (r *WindowReconcile) compareWithBranch(ctx context.Context, repo, answer, commit string) (string, error) {
	comparison, err := askGitHubBranchComparison(ctx, r.github, repo, answer, commit)
	if !errors.Is(err, githubapp.ErrCompareNotFound) {
		return comparison, err
	}
	held, heldErr := RepositoryHoldsCommit(ctx, r.github, repo, commit)
	if held || heldErr != nil {
		return "", errors.Join(err, heldErr)
	}
	return "", nil
}

func (r *WindowReconcile) newestCommit(ctx context.Context, repo, branch string) (sha string, movedAt *time.Time, err error) {
	err = r.pool.QueryRow(ctx, `select coalesce(sha, pushed_sha, ''), pushed_at from workflow_task_readiness_base_tips
		where repo = $1 and base_ref = $2`, repo, branch).Scan(&sha, &movedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	return sha, movedAt, err
}

func (r *WindowReconcile) completePullRequests(ctx context.Context, repo windowRepo, cost *windowPassCost) (string, error) {
	repairs, err := r.loadWindowRepairs(ctx, repo.full, nil)
	if err != nil {
		return "read repairs owed", err
	}
	retained, err := r.retainedPullRequests(ctx, repo, nil)
	if err != nil {
		return "retained pull requests before the list", err
	}
	seen, err := r.readOpen(ctx, repo, cost, repairs)
	var retainedErr error
	if _, limited := githubapp.AsRateLimit(err); ctx.Err() == nil && seen != nil && !limited {
		retainedErr = r.readRetained(ctx, repo, seen, cost, repairs, retained...)
	}
	if err == nil && retainedErr == nil {
		err = ctx.Err()
	}
	writeCtx := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		writeCtx, cancel = r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
	}
	retireErr := r.endWindowRepairs(writeCtx, repo.full, repairs, cost)
	if err == nil && retainedErr == nil {
		return "retire repairs", retireErr
	}
	if retireErr != nil {
		retireErr = fmt.Errorf("retire repairs: %w", retireErr)
	}
	if err == nil {
		return "retained pull requests", errors.Join(retainedErr, retireErr)
	}
	if retainedErr != nil {
		retainedErr = fmt.Errorf("retained pull requests: %w", retainedErr)
	}
	return "open pull requests", errors.Join(err, retainedErr, retireErr)
}

//carry:part window_graphql.go

func (r *WindowReconcile) windowClock(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now)
	return now, err
}

// readRules reads the rules GitHub applies to branch of repo through the shared reader, with the
// reconcile's clock for its page retries.
func (r *WindowReconcile) readRules(ctx context.Context, repo windowRepo, branch string) (mergewindow.GitHubReadinessRules, error) {
	return r.branchRules().read(ctx, repo, branch, r.clock)
}

//carry:part window_graphql.go

//carry:part window_pull_reads.go

//carry:part window_pull_writes.go

//carry:part window_head_repair.go

//carry:part window_link_reads.go

//carry:part window_head_repair.go

//carry:part window_link_reads.go

//carry:part window_check_reads.go

//carry:part window_pull_writes.go

//carry:part window_check_reads.go

//carry:part window_pull_writes.go

//carry:part window_graphql.go
