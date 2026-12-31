package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// WindowReconcileInterval is the ordinary repository reconcile's period.
const WindowReconcileInterval = 5 * time.Minute

const windowRulePages = 10

const windowReviewPages = 10

const windowReplayHorizon = 72 * time.Hour

// WindowReconcile is the merge window's reconcile pass over the repositories of
// DISPATCH_MERGE_WINDOW_REPOS.
type WindowReconcile struct {
	windowHooks

	pool               *store.Pool
	github             *githubapp.Client
	ci                 cievents.Reader
	legacyCI           CIRecords
	repos              []string
	every              []string
	readiness          []string
	logger             *slog.Logger
	attributor         *Attributor
	broker             *events.Broker
	clock              clock.Clock
	rulesMu            sync.Mutex
	rulesCache         map[string]windowRulesRead
	events             WindowEventFeed
	verdictAppID       string
	refreshBranches    bool
	branchRefreshScope string
	runAppMu           sync.Mutex
	runAppMisses       map[windowRunAppKey]windowRunAppMiss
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

type windowPassCost struct {
	lane                                         githubapp.GraphQLLane
	queries, checksUnread, queueEntriesUnread    int
	missingPullAliases                           int
	points                                       int64
	openPages                                    int
	headsWritten, headsRepaired, linkedHeadsRead int
	github, wait                                 time.Duration
	requests                                     githubapp.RequestCounter
	unread                                       map[PullRequestKey]map[string]windowUnreadCause
	whole                                        map[PullRequestKey]bool

	queryShare                             time.Duration
	readinessRules                         map[windowReadinessRuleKey]windowReadinessRuleResult
	readinessClassicOff                    map[windowReadinessRuleKey]bool
	readinessReviewFences                  map[string]map[int]windowReadinessReviewFences
	readinessSubjects, readinessCandidates int
	readinessRuleReads                     int
	readinessRunAppReads                   map[string]int // by repository (takeRunAppRead)
	readinessRuleTime                      time.Duration
}

// windowUnreadCause is why a pass left one fact of a pull request unread: its message and, for a
// cause with an error, the error's log fields (apirefusal.LogFields). earlier holds each other
// cause the same pass recorded for that fact before, once each, ordered by when the pass last
// recorded it, at most windowUnreadEarlier of them, so a later read of the pull request in the
// pass does not hide what an earlier one met.
type windowUnreadCause struct {
	message string
	fields  []any
	earlier []windowUnreadCause
}

// same is whether c and o name one cause: the same message and the same error fields.
func (c windowUnreadCause) same(o windowUnreadCause) bool {
	return c.message == o.message && fmt.Sprint(c.fields) == fmt.Sprint(o.fields)
}

const windowUnreadEarlier = 4

func (c *windowPassCost) leftUnread(repo string, number int, cause string, facts ...string) {
	c.keepUnread(repo, number, windowUnreadCause{message: cause}, facts...)
}

// leftUnreadError records that the pass left fact of a pull request unread for cause, with the log
// fields of err. It records each part of a joined error (errors.Join) as its own cause, in order,
// so the last part is the fact's cause and the parts before it are its earlier causes:
// apirefusal.LogFields keeps only the first value of each key in a chain, so one record of the
// whole error would hide, say, a 502 beside a 500.
func (c *windowPassCost) leftUnreadError(repo string, number int, cause string, err error, fact string) {
	for _, part := range unreadParts(err) {
		fields := append(apirefusal.LogFields(part), "cause", cause)
		c.keepUnread(repo, number, windowUnreadCause{message: cause, fields: fields}, fact)
	}
}

// unreadParts is the parts of a joined error, each split again where it is joined itself, or err
// alone where it is not joined.
func unreadParts(err error) []error {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return []error{err}
	}
	var parts []error
	for _, part := range joined.Unwrap() {
		if part != nil {
			parts = append(parts, unreadParts(part)...)
		}
	}
	if len(parts) == 0 {
		return []error{err}
	}
	return parts
}

func init() {
	apirefusal.Forwards((*windowPassCost).leftUnreadError)
}

func (c *windowPassCost) keepUnread(repo string, number int, cause windowUnreadCause, facts ...string) {
	pull := PullRequestKey{Repo: repo, Number: number}
	if c.unread == nil {
		c.unread = map[PullRequestKey]map[string]windowUnreadCause{}
	}
	if c.unread[pull] == nil {
		c.unread[pull] = map[string]windowUnreadCause{}
	}
	for _, fact := range facts {
		kept := cause
		if held, ok := c.unread[pull][fact]; ok {
			kept.earlier = slices.DeleteFunc(append(slices.Clone(held.earlier), windowUnreadCause{message: held.message, fields: held.fields}), cause.same)
			kept.earlier = kept.earlier[max(0, len(kept.earlier)-windowUnreadEarlier):]
		}
		c.unread[pull][fact] = kept
	}
}

func (c *windowPassCost) readWhole(repo string, number int, whole bool) {
	pull := PullRequestKey{Repo: strings.ToLower(repo), Number: number}
	if !whole {
		delete(c.whole, pull)
		return
	}
	if c.whole == nil {
		c.whole = map[PullRequestKey]bool{}
	}
	c.whole[pull] = true
}

func (c *windowPassCost) readWholly(repo string, number int) bool {
	return c.whole[PullRequestKey{Repo: strings.ToLower(repo), Number: number}]
}

func (r *WindowReconcile) logUnread(cost *windowPassCost) {
	pulls := slices.SortedFunc(maps.Keys(cost.unread), func(a, b PullRequestKey) int {
		return cmp.Or(strings.Compare(a.Repo, b.Repo), cmp.Compare(a.Number, b.Number))
	})
	for _, pull := range pulls {
		facts := cost.unread[pull]
		attrs := make([]any, 0, len(facts))
		for _, fact := range slices.Sorted(maps.Keys(facts)) {
			cause := facts[fact]
			attrs = append(attrs, cause.attr(fact))
			if len(cause.earlier) != 0 {
				earlier := make([]any, 0, len(cause.earlier))
				for i, e := range cause.earlier {
					earlier = append(earlier, e.attr(strconv.Itoa(i+1)))
				}
				attrs = append(attrs, slog.Group(fact+"_earlier", earlier...))
			}
		}
		r.logger.Warn("dispatch: merge window reconcile: a pull request's facts are left unread",
			"repo", pull.Repo, "number", pull.Number, slog.Group("unread", attrs...))
	}
}

func (c windowUnreadCause) attr(key string) slog.Attr {
	if len(c.fields) == 0 {
		return slog.String(key, c.message)
	}
	return slog.Group(key, c.fields...)
}

const (
	windowReconcileLease = "merge-window-reconcile"
	windowPassTimeout    = 4 * time.Minute
	windowWakeGap        = 2 * time.Second
	windowHeadReads      = 20
	windowLinkRetryAfter = time.Minute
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
//     again after a failed read with waits that double from one second up to five minutes, until
//     every readiness repository holds coverage. Then runGitHubReadinessSweep uses sweepLeases on
//     its own schedule. A complete read renews repository coverage; the first read that lists
//     every open pull request records it though some of them stay unread.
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
			r.runGitHubReadinessSweep(ctx, sweepLeases, r.clock.Now().Add(windowReadinessSweepInterval))
		}()
	}
	var refreshAfterPass bool
	pass := func(ctx context.Context) {
		whole, err := r.Sweep(ctx, false)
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

// Refresh repairs queue state and issue links. Independent readers renew GitHub
// readiness after events and on the complete sweep's own schedule.
func (r *WindowReconcile) Refresh(ctx context.Context) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	var errs []error
	var cost windowPassCost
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
	var prior string
	if err := r.pool.QueryRow(ctx, `select base_sha from merge_window_repositories where repo = $1`, full).Scan(&prior); err != nil && !errors.Is(err, pgx.ErrNoRows) {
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
	moved := prior != "" && queue.base != prior
	if moved {
		whole = true
		contained, err := askGitHubCommitOnBranch(ctx, r.github, full, queue.base, prior)
		if errors.Is(err, githubapp.ErrCompareNotFound) {
			if held, heldErr := RepositoryHoldsCommit(ctx, r.github, full, prior); held || heldErr != nil {
				return whole, errors.Join(err, heldErr)
			}
		} else if err != nil {
			return whole, err
		}
		if !contained {
			if _, err := markWindowLostBaseMove(ctx, r.pool, full, queue.branch, prior); err != nil {
				return whole, err
			}
		}
	}
	if err := markWindowOwedBaseMoves(ctx, r.pool, full); err != nil {
		return whole, err
	}
	stage = "branch rules"
	rules, err := r.readRules(ctx, repo, queue.branch)
	if err != nil {
		return whole, err
	}
	ctx = withWindowCheckRules(ctx, windowCheckRules{repo: full, required: rules.required, apps: rules.checkApps})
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
	complete := whole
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
	apps := rules.checkApps
	if apps == nil {
		apps = map[string][]int64{}
	}
	reviews := rules.reviews
	stage = "record repository"
	err = writeRepositoryBranch(ctx, r.pool, r.broker, full, queue.branch, queue.started, func(writeCtx context.Context, tx pgx.Tx) (bool, error) {
		var changed bool
		err := tx.QueryRow(writeCtx, `
		with prior as (
			select `+store.RepositoryDefaultBranch+` as effective
			from (values ($1::text)) h(repo) `+store.PullRequestDefaultBranchJoins+`
		), written as (
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, required_check_apps, merge_queue,
			required_approving_review_count, require_code_owner_review, require_last_push_approval, required_review_thread_resolution,
			required_reviewers, reviews_read, private, complete_read_at)
		values ($1, $2, $3, $4, coalesce($5, $15::timestamptz), $7::jsonb, $8, $9, $10, $11, $12, $13, true, $16, case when $14 then $15::timestamptz end)
		on conflict (repo) do update set default_branch = excluded.default_branch,
			base_sha = case when merge_window_repositories.base_sha = $6 or merge_window_repositories.default_branch <> excluded.default_branch
				then excluded.base_sha else merge_window_repositories.base_sha end,
			required_checks = excluded.required_checks, read_at = coalesce($5::timestamptz, merge_window_repositories.read_at),
			required_check_apps = excluded.required_check_apps, merge_queue = excluded.merge_queue,
			required_approving_review_count = excluded.required_approving_review_count,
			require_code_owner_review = excluded.require_code_owner_review,
			require_last_push_approval = excluded.require_last_push_approval,
			required_review_thread_resolution = excluded.required_review_thread_resolution,
			required_reviewers = excluded.required_reviewers, reviews_read = true, private = excluded.private,
			complete_read_at = coalesce(excluded.complete_read_at, merge_window_repositories.complete_read_at),
			repair_passes = case when $14 then 0 else greatest(merge_window_repositories.repair_passes + 1, $17::bigint) end
		returning repo, default_branch, read_at
		)
		select prior.effective is distinct from `+store.RepositoryDefaultBranch+`
		from prior cross join written r left join repository_default_branches b using (repo)`,
			full, queue.branch, queue.base, rules.required, readAt, prior, apps, rules.mergeQueue,
			reviews.Approvals, reviews.CodeOwners, reviews.LastPushApproval, reviews.ThreadResolution, reviews.RequiredReviewers,
			complete, queue.started, queue.private, forced).Scan(&changed)
		return changed, err
	})
	return whole, err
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

type windowGraphQLError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Path    []any  `json:"path"`
}

func (r *WindowReconcile) query(ctx context.Context, repo windowRepo, query string, vars any, dest any, cost *windowPassCost) (time.Time, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("installation token before POST /graphql: %w", err)
		}
		return time.Time{}, err
	}
	var started time.Time
	body, status, header, err := askGitHubGraphQLPage(ctx, r.clock, func(asked context.Context) ([]byte, int, http.Header, githubapp.GraphQLTimes, error) {
		at, err := r.windowClock(asked)
		if err != nil {
			started = time.Time{}
			return nil, 0, nil, githubapp.GraphQLTimes{}, err
		}
		started = at
		body, status, header, times, err := r.github.GraphQLTimed(asked, token, query, vars, cost.lane)
		if times.Sent {
			cost.queries++
		}
		cost.github += times.GitHub
		cost.wait += times.Wait
		if points, priced := githubrate.GraphQLCost(body); priced {
			cost.points += points
		}
		if err != nil {
			err = fmt.Errorf("POST /graphql: %w", err)
		}
		if err == nil && cost.queryShare > 0 {
			wait := githubapp.GraphQLWait(times.GitHub, cost.queryShare)
			cost.wait += wait
			if waitErr := r.clock.Sleep(asked, wait); waitErr != nil {
				err = fmt.Errorf("pacing after POST /graphql: %w", waitErr)
			}
		}
		return body, status, header, times, err
	})
	if err != nil {
		return started, err
	}
	if err := githubapp.CheckResponse(status, header, body); err != nil {
		return started, fmt.Errorf("window GraphQL: %w", err)
	}
	var result struct {
		Data   json.RawMessage      `json:"data"`
		Errors []windowGraphQLError `json:"errors"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return started, fmt.Errorf("window GraphQL: %w", err)
	}
	if len(result.Data) == 0 || string(result.Data) == "null" {
		if len(result.Errors) > 0 {
			return started, windowGraphQLRefusal(result.Errors[0])
		}
		return started, errors.New("window GraphQL returned no data")
	}
	if err := json.Unmarshal(result.Data, dest); err != nil {
		return started, fmt.Errorf("window GraphQL: %w", err)
	}
	return started, acceptWindowErrors(dest, result.Errors)
}

func windowGraphQLRefusal(e windowGraphQLError) error {
	return fmt.Errorf("window GraphQL %s: %s", e.Type, e.Message)
}

func (e windowGraphQLError) answer() string {
	return fmt.Sprintf("GitHub answered %s: %s", e.Type, e.Message)
}

func (r *WindowReconcile) windowClock(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now)
	return now, err
}

type windowRulesRead struct {
	branch, scope, etag string
	required            []string
	checkApps           map[string][]int64
	mergeQueue          bool
	reviews             mergewindow.ReviewRules
	byRuleset           map[int64][]githubapp.BranchRuleEvidence
}

func (r *WindowReconcile) readRules(ctx context.Context, repo windowRepo, branch string) (windowRulesRead, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return windowRulesRead{}, err
	}
	scope := r.github.TokenScope(token)
	r.rulesMu.Lock()
	cached := r.rulesCache[repo.full]
	r.rulesMu.Unlock()
	if scope == "" || scope != cached.scope || branch != cached.branch {
		cached = windowRulesRead{}
	}
	result, err := r.github.BranchRuleChecks(ctx, token, repo.owner, repo.name, branch, windowRulePages, cached.etag, pageRetry(r.clock), func() {
		r.rulesMu.Lock()
		delete(r.rulesCache, repo.full)
		r.rulesMu.Unlock()
	})
	if err != nil {
		return windowRulesRead{}, err
	}
	if result.NotModified {
		return cached, nil
	}
	read := windowRulesRead{branch: branch, scope: scope, etag: result.ETag, required: result.Required, checkApps: result.CheckApps,
		mergeQueue: result.MergeQueue, reviews: mergewindow.ReviewRules(result.Reviews), byRuleset: result.ByRuleset}
	r.rulesMu.Lock()
	if scope != "" && result.ETag != "" {
		if r.rulesCache == nil {
			r.rulesCache = make(map[string]windowRulesRead, len(r.repos))
		}
		r.rulesCache[repo.full] = read
	} else {
		delete(r.rulesCache, repo.full)
	}
	r.rulesMu.Unlock()
	return read, nil
}

const windowReviewArgs = `first:20,writersOnly:true`

const windowReviewPageInfo = `pageInfo{hasNextPage endCursor}`

const windowCorePullSelection = `number state updatedAt headRefOid headRefName baseRefName isCrossRepository isDraft lastEditedAt mergeable reviewDecision stack{number baseRefName} labels(first:100){pageInfo{hasNextPage} nodes{name}}`

type windowPage struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type windowReview struct {
	DatabaseID  int64     `json:"databaseId"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submittedAt"`
	Author      *struct {
		ID    string `json:"id"`
		Login string `json:"login"`
	} `json:"author"`
	Commit *struct {
		OID string `json:"oid"`
	} `json:"commit"`
}

func (v windowReview) opinion() bool {
	switch v.State {
	case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
	default:
		return false
	}
	return v.Author != nil && v.Commit != nil && v.DatabaseID != 0 && !v.SubmittedAt.IsZero()
}

type windowReviews struct {
	PageInfo windowPage     `json:"pageInfo"`
	Nodes    []windowReview `json:"nodes"`
}

type windowStack struct {
	Number  int    `json:"number"`
	BaseRef string `json:"baseRefName"`
}

type windowGitHubPull struct {
	Number         int             `json:"number"`
	State          string          `json:"state"`
	UpdatedAt      *time.Time      `json:"updatedAt"`
	LastEditedAt   *time.Time      `json:"lastEditedAt"`
	Head           string          `json:"headRefOid"`
	HeadRef        string          `json:"headRefName"`
	BaseRef        string          `json:"baseRefName"`
	Cross          *bool           `json:"isCrossRepository"`
	Draft          bool            `json:"isDraft"`
	Mergeable      string          `json:"mergeable"`
	ReviewDecision json.RawMessage `json:"reviewDecision"`
	ReviewRequests *struct {
		TotalCount *int `json:"totalCount"`
	} `json:"reviewRequests"`
	PullDatabaseID json.Number `json:"fullDatabaseId"`
	Repository     struct {
		DatabaseID json.Number `json:"fullDatabaseId"`
	} `json:"repository"`
	ReadinessBase *struct {
		Target windowReadinessOID `json:"target"`
	} `json:"baseRef"`
	ReadinessBaseOID string                         `json:"baseRefOid"`
	ReadinessHead    json.RawMessage                `json:"readinessHead"`
	ReadinessMerge   windowReadinessMergeProjection `json:"potentialMergeCommit"`
	Stack            *windowStack                   `json:"stack"`
	StackUnread      bool                           `json:"-"`
	Reviews          windowReviews                  `json:"latestOpinionatedReviews"`
	ReviewsUnread    bool                           `json:"-"`
	Causes           map[string]string              `json:"-"`
	Refused          string                         `json:"-"`
	Labels           *windowLabels                  `json:"labels"`
}

func (p *windowGitHubPull) leave(fact, cause string) {
	if p.Causes == nil {
		p.Causes = map[string]string{}
	}
	p.Causes[fact] = cause
}

type windowOpenRead struct {
	Repository *struct {
		NameWithOwner string `json:"nameWithOwner"`
		PullRequests  *struct {
			PageInfo windowPage         `json:"pageInfo"`
			Nodes    []windowGitHubPull `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
}

type windowDirectRead struct {
	Repository *windowDirectRepository `json:"repository"`
}

type windowDirectRepository struct {
	NameWithOwner string
	Pulls         map[string]*windowGitHubPull
	refusals      map[string]string
	failures      map[string]error
}

// UnmarshalJSON reads the repository's nameWithOwner and every other field as an aliased pull
// request.
func (d *windowDirectRepository) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	d.Pulls = make(map[string]*windowGitHubPull, len(fields))
	for key, field := range fields {
		if key == "nameWithOwner" {
			if err := json.Unmarshal(field, &d.NameWithOwner); err != nil {
				return err
			}
			continue
		}
		var pull *windowGitHubPull
		if err := json.Unmarshal(field, &pull); err != nil {
			return err
		}
		d.Pulls[key] = pull
	}
	return nil
}

func (r *WindowReconcile) readOpen(ctx context.Context, repo windowRepo, cost *windowPassCost, repairs *windowRepairBatch) (seen map[int]bool, err error) {
	query := `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{` + windowCorePullSelection + `}}}rateLimit{cost}}`
	seen = map[int]bool{}
	every := slices.Contains(r.every, repo.full)
	var failed []error
	defer func() {
		if len(failed) > 0 {
			err = errors.Join(append(failed, err)...)
		}
	}()
	var cursor *string
	for {
		var data windowOpenRead
		started, err := r.query(ctx, repo, query,
			windowPageVariables{Owner: repo.owner, Name: repo.name, Cursor: cursor}, &data, cost)
		if err != nil {
			return nil, err
		}
		cost.openPages++
		if data.Repository == nil || data.Repository.PullRequests == nil {
			return nil, errors.New("the open pull request list answered no repository")
		}
		answered, err := repo.spelledAs(data.Repository.NameWithOwner)
		if err != nil {
			return nil, err
		}
		pulls := data.Repository.PullRequests
		for _, pull := range pulls.Nodes {
			if pull.Refused != "" {
				if pull.Number <= 0 {
					failed = append(failed, fmt.Errorf("the list's read of a pull request: %s", pull.Refused))
					continue
				}
				failed = append(failed, fmt.Errorf("the list's read of #%d: %s", pull.Number, pull.Refused))
				seen[pull.Number] = true
				marked, err := r.markUnread(ctx, answered, pull.Number, started, pull.Refused, mergewindow.UnreadState)
				if err != nil {
					failed = append(failed, err)
				} else if marked {
					cost.leftUnread(answered.full, pull.Number, pull.Refused, mergewindow.UnreadState)
				}
				continue
			}
			if pull.Number <= 0 {
				return nil, errors.New("the open pull request list returned a node that is no pull request")
			}
			if review := windowReviewDecision(pull.ReviewDecision); !every &&
				(review == "CHANGES_REQUESTED" || review == "REVIEW_REQUIRED") {
				continue
			}
			wrote, err := r.readPull(ctx, answered, pull, started, cost)
			if !wrote && err == nil {
				continue
			}
			seen[pull.Number] = true
			if err == nil {
				if wrote {
					repairs.record(answered, pull, started)
				}
				continue
			}
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				return seen, err
			}
			failed = append(failed, err)
		}
		if !pulls.PageInfo.HasNextPage {
			return seen, nil
		}
		if cursor, err = nextWindowCursor(cursor, pulls.PageInfo); err != nil {
			return nil, err
		}
	}
}

func (r *WindowReconcile) readRetained(ctx context.Context, repo windowRepo, seen map[int]bool, cost *windowPassCost, repairs *windowRepairBatch, beforeList ...int) error {
	retained, err := r.retainedPullRequests(ctx, repo, beforeList)
	if err != nil {
		return err
	}
	return r.readDirectWithRepairs(ctx, repo, slices.DeleteFunc(retained, func(n int) bool { return seen[n] }), cost, repairs)
}

func (r *WindowReconcile) retainedPullRequests(ctx context.Context, repo windowRepo, beforeList []int) ([]int, error) {
	statement := `select number from pull_request_window_facts where repo=$1 and
		(queued or $2 = any(unread) or
			(closed_head is distinct from head_sha and github_readiness->>'review' in ('APPROVED','NONE')))`
	if slices.Contains(r.every, repo.full) {
		statement += windowRetainedOpenArm
	}
	rows, err := r.pool.Query(ctx, statement+windowRetainedTail, repo.full, mergewindow.UnreadQueue, beforeList)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

const windowRetainedTail = `
		union select unnest($3::int[])
		except select number from pull_request_heads where lower(repo) = lower($1) and state <> 'open'
		order by number`

const windowRetainedOpenArm = `
		union select number from pull_request_heads where lower(repo) = lower($1) and state = 'open'`

func (r *WindowReconcile) readDirect(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
	return r.readDirectWithRepairs(ctx, repo, numbers, cost, nil)
}

func (r *WindowReconcile) readDirectWithRepairs(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost, repairs *windowRepairBatch) error {
	const perQuery = 20
	var failed []error
	for start := 0; start < len(numbers); start += perQuery {
		batch := numbers[start:min(start+perQuery, len(numbers))]
		vars := windowPullVariables{Owner: repo.owner, Name: repo.name, Numbers: batch}
		var declared, fields strings.Builder
		for i := range batch {
			fmt.Fprintf(&declared, ",$n%d:Int!", i)
			fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, windowCorePullSelection)
		}
		var data windowDirectRead
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!`+declared.String()+`){repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
		var answered windowRepo
		switch {
		case err != nil:
			if ctx.Err() != nil {
				err = fmt.Errorf("read pull requests %v: %w", batch, err)
			}
		case data.Repository == nil:
			err = errors.New("the direct read answered no repository")
		default:
			answered, err = repo.spelledAs(data.Repository.NameWithOwner)
		}
		if err != nil {
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				return errors.Join(append(failed, err)...)
			}
			failed = append(failed, err)
			continue
		}
		for i, number := range batch {
			alias := "p" + strconv.Itoa(i)
			pull := data.Repository.Pulls[alias]
			if pull == nil {
				if failure := data.Repository.failures[alias]; failure != nil {
					failed = append(failed, fmt.Errorf("the direct read of #%d: %w", number, failure))
				}
				if data.Repository.refusals[alias] == "" {
					cost.missingPullAliases++
				}
				cause := cmp.Or(data.Repository.refusals[alias], "GitHub answered no pull request")
				marked, err := r.markUnread(ctx, repo, number, started, cause, mergewindow.UnreadState)
				if err != nil {
					return errors.Join(append(failed, err)...)
				}
				if marked {
					cost.leftUnread(repo.full, number, cause, mergewindow.UnreadState)
				}
				continue
			}
			if pull.Number != number {
				err := fmt.Errorf("the direct read of #%d answered #%d", number, pull.Number)
				return errors.Join(append(failed, err)...)
			}
			if wrote, err := r.readPull(ctx, answered, *pull, started, cost); err != nil {
				failed = append(failed, err)
				if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
					return errors.Join(failed...)
				}
			} else if wrote {
				repairs.record(answered, *pull, started)
			}
		}
	}
	return errors.Join(failed...)
}

func (r *WindowReconcile) readPull(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	open := p.State == "" || strings.EqualFold(p.State, "OPEN")
	if p.Stack != nil && (p.Stack.Number <= 0 || p.Stack.BaseRef == "") {
		p.Stack, p.StackUnread = nil, true
		p.leave(mergewindow.UnreadStack, "GitHub answered a stack with no number or trunk")
	}
	wrote, err := r.writePull(ctx, repo, p, open, started)
	if open && wrote {
		for fact, cause := range p.Causes {
			cost.leftUnread(repo.full, p.Number, cause, fact)
		}
	}
	if err != nil {
		cost.readWhole(repo.full, p.Number, false)
		return wrote, err
	}
	settled, err := r.headRow(ctx, repo, p, open, wrote, cost)
	whole := wrote && settled && err == nil
	review := windowReviewDecision(p.ReviewDecision)
	if err == nil && open && wrote && (review == "APPROVED" || review == "NONE") {
		var answered bool
		answered, err = r.readChecks(ctx, repo, p.Number, p.Head, cost)
		whole = whole && answered && err == nil
	}
	cost.readWhole(repo.full, p.Number, whole)
	return wrote, r.oweWindowReadAgain(ctx, repo, p.Number, wrote, err)
}

func (r *WindowReconcile) oweWindowReadAgain(ctx context.Context, repo windowRepo, number int, wrote bool, readErr error) error {
	if readErr == nil || !wrote {
		return readErr
	}
	ctx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := duty.ExecFenced(ctx, r.pool, `
		insert into merge_window_repairs (repo, number, reason, owed_at, read_owed) values ($1, $2, $3, clock_timestamp(), true)
		`+windowRepairOwedAgain, repo.full, number, windowRepairReadFailed)
	return errors.Join(readErr, err)
}

func (r *WindowReconcile) finishWindowReviews(ctx context.Context, repo windowRepo, p *windowGitHubPull, head string, cost *windowPassCost) error {
	var cursor *string
	var failed error
	for page := 1; p.Reviews.PageInfo.HasNextPage; page++ {
		if page >= windowReviewPages {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("GitHub answered more than %d pages of its reviews, the most one read takes", windowReviewPages))
			break
		}
		var err error
		if cursor, err = nextWindowCursor(cursor, p.Reviews.PageInfo); err != nil {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("GitHub answered page %d of its reviews: %v", page, err))
			break
		}
		var next *windowGitHubPull
		next, failed = r.nextWindowReviewPage(ctx, repo, p.Number, *cursor, head, cost)
		if failed != nil {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("the read of page %d of its reviews failed: %v", page+1, failed))
			break
		}
		if next == nil {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("GitHub answered no pull request for page %d of its reviews", page+1))
			break
		}
		p.Reviews.Nodes = append(p.Reviews.Nodes, next.Reviews.Nodes...)
		p.Reviews.PageInfo = next.Reviews.PageInfo
	}
	return failed
}

func (r *WindowReconcile) nextWindowReviewPage(ctx context.Context, repo windowRepo, number int, cursor, head string, cost *windowPassCost) (*windowGitHubPull, error) {
	if head == "" {
		return nil, errors.New("GitHub answered no head for the review read")
	}
	var data struct {
		Repository *struct {
			Pull *windowGitHubPull `json:"pullRequest"`
		} `json:"repository"`
	}
	if _, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!,$cursor:String!){repository(owner:$owner,name:$name){pullRequest(number:$number){headRefOid latestOpinionatedReviews(`+windowReviewArgs+`,after:$cursor){`+windowReadinessReviewNodes+`}}}rateLimit{cost}}`,
		windowReviewPageVariables{Owner: repo.owner, Name: repo.name, Number: number, Cursor: cursor}, &data, cost); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("read reviews of #%d: %w", number, err)
		}
		return nil, err
	}
	if data.Repository == nil {
		return nil, nil
	}
	if p := data.Repository.Pull; p != nil {
		if p.Head != head {
			return nil, fmt.Errorf("GitHub answered reviews at head %q, not %q", p.Head, head)
		}
		if p.Reviews.Nodes == nil {
			return nil, errors.New("GitHub answered no review nodes")
		}
	}
	return data.Repository.Pull, nil
}

func (r *WindowReconcile) writePull(ctx context.Context, repo windowRepo, p windowGitHubPull, open bool, started time.Time) (wrote bool, err error) {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	inserted, err := tx.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3)
		on conflict do nothing`, repo.full, p.Number, p.Head)
	if err != nil {
		return false, err
	}
	var older, queueBaseChanged, headApart, factsHeadChanged bool
	if err := tx.QueryRow(ctx, `
		select updated_at < $3,
			(queued or queue_request is not null) and stack_base <> '' and stack_base <> $4,
			not exists (select from pull_request_heads h
				where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and h.head_sha = $5),
			head_sha <> $5
		from pull_request_window_facts where repo = $1 and number = $2 for update`,
		repo.full, p.Number, started, p.BaseRef, p.Head).Scan(&older, &queueBaseChanged, &headApart, &factsHeadChanged); err != nil {
		return false, err
	}
	if !older && inserted.RowsAffected() == 0 {
		return false, tx.Commit(ctx)
	}
	var number *int
	var trunk *string
	if p.Stack != nil {
		number, trunk = &p.Stack.Number, &p.Stack.BaseRef
	}
	keepStack := !open || p.StackUnread
	refreshQueue := queueBaseChanged && open && p.BaseRef != ""
	add, clear := windowNames(), windowNames()
	if !open || !headApart {
		clear = append(clear, mergewindow.UnreadState)
	}
	if open && p.StackUnread {
		add = append(add, mergewindow.UnreadStack)
	} else if open {
		clear = append(clear, mergewindow.UnreadStack)
	}
	causes := map[string]string{}
	for _, fact := range add {
		if cause := p.Causes[fact]; cause != "" {
			causes[fact] = windowStoredCause(cause)
		}
	}
	decision := windowReviewDecision(p.ReviewDecision)
	if decision == "" {
		decision = "NONE"
	}
	resetCounts := ""
	if factsHeadChanged {
		resetCounts = "changed_files = null, additions = null, deletions = null,"
	}
	if _, err := tx.Exec(ctx, `
		with stamp as materialized (select clock_timestamp() as written_at)
		update pull_request_window_facts
		set head_sha = $3, draft = $4, updated_at = stamp.written_at,
			event_at = greatest(event_at, $5), `+resetCounts+`
			stack_head = case when $6 then stack_head else $3 end,
			stack_base = case when $6 then stack_base else $7 end,
			stack_number = case when $6 then stack_number else $8 end,
			stack_base_ref = case when $6 then stack_base_ref else $9 end,
			queue_request = case when $13 then nextval('merge_window_queue_requests') else queue_request end,
			cross_repository = coalesce($10, cross_repository),
			closed_head = case when $14 then null else $3 end,
			review_decision = case when $14 then $16 else review_decision end,
			review_decision_head = case when $14 then $3 else review_decision_head end,
			labels = coalesce($17::text[], labels),
			`+unreadSet("$11", "$12", "$15")+`
		from stamp where repo = $1 and number = $2`,
		repo.full, p.Number, p.Head, p.Draft, p.UpdatedAt, keepStack, p.BaseRef, number, trunk, p.Cross, add, clear, refreshQueue, open,
		causes, decision, p.Labels.names()); err != nil {
		return false, err
	}
	if err := writeWindowMergeableRead(ctx, tx, repo.full, p.Number, p.Head, p.BaseRef, p.Mergeable, started); err != nil {
		return false, err
	}
	if refreshQueue {
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, MergeWindowRefreshChannel, repo.full); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

func (r *WindowReconcile) headRow(ctx context.Context, repo windowRepo, p windowGitHubPull, open, wrote bool, cost *windowPassCost) (bool, error) {
	var differs, linkOwed bool
	needsClaim := open && r.attributor.readsMergeBotClaims(repo.full)
	err := r.pool.QueryRow(ctx, `
		select `+windowHeadDisagrees+`,
			exists (select from pull_request_link_reads l where l.repo = lower($1) and l.number = $2)
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open'
		limit 1`, repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, needsClaim, p.LastEditedAt).Scan(&differs, &linkOwed)
	stored := err == nil
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if !open {
			return true, nil
		}
	case err != nil:
		return false, err
	case !wrote || linkOwed:
		return true, nil
	case open && (!differs || p.Head == "" || p.HeadRef == "" || p.BaseRef == ""):
		return true, nil
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return false, err
	}
	read, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, nil, repo.gitHubName(), p.Number, r.clock.Now(), headReadMode{ownPullRequest: true})
	failure := errors.Join(err, read.refusal)
	if failure != nil {
		marked := false
		if open {
			cause := fmt.Sprintf("the read of its head row failed: %v", failure)
			writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if needsClaim {
				if _, claimErr := duty.ExecFenced(writeCtx, r.pool, windowClaimRetryOwed, repo.full, p.Number, p.Head, p.HeadRef,
					p.BaseRef, needsClaim, p.LastEditedAt, windowLinkRetryAfter, mergewindow.MergeWindowChannel); claimErr != nil {
					return false, errors.Join(failure, claimErr)
				}
			}
			apart, markErr := duty.CollectFenced(writeCtx, r.pool, pgx.RowTo[bool], `
				with apart as (
					select f.repo, f.number from pull_request_window_facts f
					where f.repo = $1 and f.number = $2 and f.head_sha = $3 and f.updated_at < $4
						and not exists (
							select from pull_request_heads h where lower(h.repo) = lower(f.repo)
								and h.number = f.number and h.state = 'open' and h.head_sha = f.head_sha)
				), marked as (
					update pull_request_window_facts f set `+unreadSetOf("f.", "$5", "'{}'", "$6")+`
					from apart where f.repo = apart.repo and f.number = apart.number
						and (not ($7 = any(f.unread)) or f.unread_causes->>$7 is distinct from $8)
				)
				select exists (select from apart)`,
				repo.full, p.Number, p.Head, started, windowNames(mergewindow.UnreadState), windowCauses(cause, mergewindow.UnreadState),
				mergewindow.UnreadState, windowStoredCause(cause))
			if markErr != nil {
				return false, errors.Join(err, markErr)
			}
			if marked = slices.Contains(apart, true); marked {
				cost.leftUnread(repo.full, p.Number, cause, mergewindow.UnreadState)
			}
		}
		if _, limited := githubapp.AsRateLimit(err); limited {
			return false, err
		}
		if marked {
			return false, nil
		}
		message := "dispatch: merge window reconcile: write the head row of a pull request no event reached"
		if stored {
			message = "dispatch: merge window reconcile: repair the head row of a pull request an event left behind"
		}
		r.logger.Warn(message, "repo", repo.full, "number", p.Number, "error", failure)
		return false, nil
	}
	if stored {
		cost.headsRepaired++
	} else {
		cost.headsWritten++
	}
	if open {
		if err := r.answerState(ctx, repo, p.Number); err != nil {
			return false, err
		}
		_, err = r.pool.Exec(ctx, `
			select pg_notify($6, ''), (
				select pg_notify($7, lower($1)) from pull_request_link_reads
				where repo = lower($1) and number = $2 and due_at <= clock_timestamp()
			) where exists (
				select from pull_request_heads
				where lower(repo) = lower($1) and number = $2 and state = 'open'
				and head_sha = $3 and head_ref = $4 and base_ref = $5)`,
			repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, mergewindow.MergeWindowChannel, MergeWindowRefreshChannel)
	}
	return err == nil, err
}

const windowHeadDisagrees = `h.head_sha <> $3 or h.head_ref <> $4 or h.base_ref <> $5
			or ($6 and merge_bot_claimed_issue(h, $7::timestamptz) is null)`

const windowClaimRetryOwed = `
	with owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		select lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $8::interval
		where exists (
			select from pull_request_heads h
			where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and (` + windowHeadDisagrees + `))
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($9, '') from owed`

func (r *WindowReconcile) answerState(ctx context.Context, repo windowRepo, number int) error {
	_, err := duty.ExecFenced(ctx, r.pool, `
		update pull_request_window_facts set `+unreadSet("'{}'", "$3", "null")+`
		where repo = $1 and number = $2 and ($4 = any(unread) or unread_causes ? $4)`,
		repo.full, number, windowNames(mergewindow.UnreadState), mergewindow.UnreadState)
	return err
}

type windowLinkRead struct {
	repo       string
	number     int
	generation int64
	headRepo   string
}

const parkableLinkReads = `
	select l.number from pull_request_link_reads l
	where l.repo = lower($1) and l.due_at < 'infinity'
		and not exists (select from pull_request_heads h
			where lower(h.repo) = l.repo and h.number = l.number and ` + linkReadHeadState + `)`

func lockParkableLinkReadsOf(ctx context.Context, tx pgx.Tx, repo string, numbers []int64) error {
	_, err := advisorystore.LockPullRequestLinkReads(repo, numbers).Exec(ctx, tx)
	return err
}

func (r *WindowReconcile) parkLinkReads(ctx context.Context, repo windowRepo) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	rows, err := tx.Query(ctx, parkableLinkReads, repo.full)
	if err != nil {
		return err
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	if len(numbers) > 0 {
		if err := lockParkableLinkReadsOf(ctx, tx, repo.full, numbers); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			with locked as materialized (`+parkableLinkReads+`
				and l.number = any($2::bigint[])
				order by l.number for no key update of l)
			update pull_request_link_reads l set due_at = 'infinity'
			from locked where l.repo = lower($1) and l.number = locked.number`,
			repo.full, numbers); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (r *WindowReconcile) readLinkedHeads(ctx context.Context, repo windowRepo, cost *windowPassCost, all bool) error {
	if all {
		if err := r.parkLinkReads(ctx, repo); err != nil {
			return err
		}
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `
		select l.repo, l.number, l.generation, case when h.state = 'open' then h.repo else '' end
		from pull_request_link_reads l
		join lateral (
			select h.repo, h.state from pull_request_heads h
			where lower(h.repo) = l.repo and h.number = l.number and `+linkReadHeadState+`
			order by (h.state = 'open') desc limit 1
		) h on true
		where l.repo = lower($1) and l.due_at < 'infinity'
			and l.due_at <= case when $3 then 'infinity'::timestamptz else $2 end
		order by l.due_at, l.generation limit $4`, repo.full, started, all, windowHeadReads)
	if err != nil {
		return err
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowLinkRead, error) {
		var read windowLinkRead
		err := row.Scan(&read.repo, &read.number, &read.generation, &read.headRepo)
		return read, err
	})
	if err != nil {
		return err
	}
	for _, read := range owed {
		if read.headRepo == "" {
			if err := r.answerLinkRead(ctx, read, true); err != nil {
				return err
			}
			continue
		}
		attributed, err := r.attributor.refreshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, read.headRepo, read.number, r.clock.Now())
		if _, limited := githubapp.AsRateLimit(err); limited {
			return err
		}
		if ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		switch {
		case err != nil:
			r.logger.Warn("dispatch: merge window reconcile: read a pull request an issue link changed",
				"repo", read.headRepo, "number", read.number, "error", err)
		case !attributed:
			r.logger.Warn("dispatch: merge window reconcile: GitHub answered a pull request an issue link changed with nothing to attribute",
				"repo", read.headRepo, "number", read.number)
		default:
			cost.linkedHeadsRead++
		}
		if err := r.answerLinkRead(ctx, read, attributed && err == nil); err != nil {
			return err
		}
	}
	if len(owed) < windowHeadReads {
		return nil
	}
	_, err = r.pool.Exec(ctx, `
		select pg_notify($3, lower($1))
		where exists (
			select from pull_request_link_reads l where l.repo = lower($1) and l.due_at <= $2
				and exists (select from pull_request_heads h where lower(h.repo) = l.repo
					and h.number = l.number and `+linkReadHeadState+`))`,
		repo.full, started, MergeWindowRefreshChannel)
	return err
}

func (r *WindowReconcile) answerLinkRead(ctx context.Context, read windowLinkRead, answered bool) error {
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	var err error
	if answered {
		_, err = duty.ExecFenced(writeCtx, r.pool, `
			with ended as (
				delete from pull_request_link_reads where repo = $1 and number = $2 and generation = $3 returning repo
			)
			select pg_notify($4, '') from ended`,
			read.repo, read.number, read.generation, mergewindow.MergeWindowChannel)
	} else {
		_, err = duty.ExecFenced(writeCtx, r.pool, `
			update pull_request_link_reads set due_at = clock_timestamp() + $4::interval
			where repo = $1 and number = $2 and generation = $3 and due_at < 'infinity'`,
			read.repo, read.number, read.generation, windowLinkRetryAfter)
	}
	return err
}

func (r *WindowReconcile) readChecks(ctx context.Context, repo windowRepo, number int, head string, cost *windowPassCost) (bool, error) {
	event := true
	if r.legacyCI != nil {
		var err error
		event, err = cievents.Serving(ctx, r.pool)
		if err != nil {
			return false, err
		}
	}
	held, err := r.windowChecksVersion(ctx, repo, number, head, event)
	if err != nil {
		return false, err
	}
	if !event {
		var state cistore.State
		var known bool
		askGitHubPage(ctx, r.clock, func(asked context.Context) ([]byte, int, http.Header, error) {
			state, known, err = r.legacyCI.Head(asked, repo.owner, repo.name, strconv.Itoa(number), head)
			return nil, 0, nil, err
		})
		if err == nil && known {
			_, err = recordLegacyWindowObservation(withWindowReadAt(ctx, r.clock.Now()), r.pool, repo.full, number, head, cistore.SummaryOf(state), func(tx pgx.Tx) error {
				return answerWindowChecks(ctx, tx, repo, number, head, true)
			})
			return err == nil, err
		}
		answered := err == nil
		cause := "no CI record of the head"
		if err != nil {
			cause = fmt.Sprintf("the read of its head's CI record failed: %v", err)
		}
		cost.checksUnread++
		cost.leftUnread(repo.full, number, cause, mergewindow.UnreadChecks)
		err = r.keepChecksFailure(ctx, repo, number, head, held, windowStoredCause(cause))
		return answered && err == nil, err
	}
	record, view, err := readWindowRecord(ctx, r.pool, r.ci, repo.full, head, r.verdictAppID)
	if err == nil && record.Known {
		_, err = recordWindowObservation(withWindowReadAt(ctx, r.clock.Now()), r.pool, repo.full, number, head, view, func(tx pgx.Tx) error {
			return answerWindowChecks(ctx, tx, repo, number, head, false)
		})
		return err == nil, err
	}
	answered := err == nil
	cause := "no CI record of the head"
	if err != nil {
		cause = fmt.Sprintf("the read of its head's CI record failed: %v", err)
	}
	cost.checksUnread++
	cost.leftUnread(repo.full, number, cause, mergewindow.UnreadChecks)
	err = r.keepChecksFailure(ctx, repo, number, head, held, windowStoredCause(cause))
	return answered && err == nil, err
}

type windowChecksRow struct {
	found   bool
	version *int64
	legacy  bool
}

func (r *WindowReconcile) windowChecksVersion(ctx context.Context, repo windowRepo, number int, head string, event ...bool) (windowChecksRow, error) {
	row := windowChecksRow{legacy: len(event) != 0 && !event[0]}
	err := r.pool.QueryRow(ctx, `
		select version from `+row.table()+` where repo = $1 and number = $2 and head_sha = $3`,
		repo.full, number, head).Scan(&row.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, nil
	}
	row.found = err == nil
	return row, err
}

func (row windowChecksRow) table() string {
	if row.legacy {
		return "pull_request_window_checks"
	}
	return "pull_request_event_window_checks"
}

const windowChecksVersionLock = `select version is not distinct from $4::bigint from pull_request_event_window_checks
	where repo = $1 and number = $2 and head_sha = $3 for update`

const windowFactsLock = `select from pull_request_window_facts where repo = $1 and number = $2 for update`

func lockWindowFacts(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return store.ExecLockWait(ctx, tx, windowFactsLock, repo, number)
}

const windowChecksCauses = `(coalesce(unread_causes, '{}'::jsonb)
	- array(select k from jsonb_object_keys(coalesce(unread_causes, '{}'::jsonb)) k where starts_with(k, $4)))
	|| case when $5::text is null then '{}'::jsonb else jsonb_build_object($3::text, $5::text) end`

const windowChecksCausesSet = `
		update pull_request_window_facts set unread_causes = ` + windowChecksCauses + `
		where repo = $1 and number = $2 and coalesce(unread_causes, '{}'::jsonb) is distinct from ` + windowChecksCauses

func (r *WindowReconcile) keepChecksFailure(ctx context.Context, repo windowRepo, number int, head string, held windowChecksRow, failure string) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if held.found {
		var unchanged bool
		statement := windowChecksVersionLock
		if held.legacy {
			statement = strings.Replace(statement, "pull_request_event_window_checks", held.table(), 1)
		}
		err := tx.QueryRow(ctx, statement, repo.full, number, head, held.version).Scan(&unchanged)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !unchanged {
			return nil
		}
		if held.legacy {
			_, err = tx.Exec(ctx, `
				update pull_request_window_checks set unread = true
				where repo = $1 and number = $2 and head_sha = $3 and not unread`, repo.full, number, head)
		} else {
			_, err = tx.Exec(ctx, `
				update pull_request_event_window_checks set unread = true
				where repo = $1 and number = $2 and head_sha = $3 and not unread`, repo.full, number, head)
		}
		if err != nil {
			return err
		}
	} else {
		if err := lockWindowFacts(ctx, tx, repo.full, number); err != nil {
			return err
		}
		var inserted bool
		if err := tx.QueryRow(ctx, `
			select exists (select from `+held.table()+` where repo = $1 and number = $2 and head_sha = $3)`,
			repo.full, number, head).Scan(&inserted); err != nil {
			return err
		}
		if inserted {
			return nil
		}
	}
	if _, err := tx.Exec(ctx, windowChecksCausesSet,
		repo.full, number, windowChecksSourceCauseKey(head, held.legacy), windowChecksSourceCauseKey("", held.legacy), failure); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// answerWindowChecks finishes a read of the window's checks of repo's pull request number at head:
// it drops a stored GitHub readiness observation's head checks that the read shows are behind
// (invalidateBehindReadiness), which the read's write needs, and then, in a savepoint, clears the
// reasons the checks were left unread. Where the clearing fails, the read's observation stays and
// the read answers the failure (windowObservationKept).
func answerWindowChecks(ctx context.Context, tx pgx.Tx, repo windowRepo, number int, head string, legacy bool) error {
	if err := invalidateBehindReadiness(ctx, tx, repo.full, number, head); err != nil {
		return err
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := savepoint.Exec(ctx, windowChecksCausesSet, repo.full, number, "", windowChecksSourceCauseKey("", legacy), nil); err != nil {
		if rollbackErr := savepoint.Rollback(ctx); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
		return windowObservationKept{err}
	}
	return savepoint.Commit(ctx)
}

func (r *WindowReconcile) markUnread(ctx context.Context, repo windowRepo, number int, started time.Time, cause string, entries ...string) (bool, error) {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var older bool
	switch err := tx.QueryRow(ctx, `
		select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update`,
		repo.full, number, started).Scan(&older); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	switch {
	case older:
		_, err = tx.Exec(ctx, `
			update pull_request_window_facts set `+unreadSet("$3", "$4", "$5")+`, updated_at = now()
			where repo = $1 and number = $2`, repo.full, number, windowNames(entries...), windowNames(), windowCauses(cause, entries...))
	}
	if err != nil {
		return false, err
	}
	return older, tx.Commit(ctx)
}

func nextWindowCursor(cursor *string, page windowPage) (*string, error) {
	if page.EndCursor == "" || (cursor != nil && *cursor == page.EndCursor) {
		return nil, errors.New("a page cursor did not advance")
	}
	return new(page.EndCursor), nil
}

func acceptWindowErrors(dest any, errs []windowGraphQLError) error {
	for _, e := range errs {
		part := func(i int) string {
			if len(e.Path) > i {
				field, _ := e.Path[i].(string)
				return field
			}
			return ""
		}
		var pull *windowGitHubPull
		var refused string
		switch data := dest.(type) {
		case *windowOpenRead:
			if len(e.Path) >= 4 && e.Path[0] == "repository" && e.Path[1] == "pullRequests" && e.Path[2] == "nodes" &&
				data.Repository != nil && data.Repository.PullRequests != nil {
				if i, ok := windowNodeIndex(e.Path[3], len(data.Repository.PullRequests.Nodes)); ok {
					pull, refused = &data.Repository.PullRequests.Nodes[i], part(4)
				}
			}
			switch {
			case pull == nil:
				return windowGraphQLRefusal(e)
			case pull.Refused != "":
				continue
			case pull.Number <= 0 || refused != "stack":
				pull.Refused = e.answer()
				continue
			}
		case *windowDirectRead:
			alias, ok := "", len(e.Path) >= 2 && e.Path[0] == "repository" && data.Repository != nil
			if ok {
				alias, ok = e.Path[1].(string)
			}
			if !ok {
				return windowGraphQLRefusal(e)
			}
			var named bool
			pull, named = data.Repository.Pulls[alias]
			refused = part(2)
			switch {
			case data.Repository.failures[alias] != nil:
				continue
			case pull != nil && refused == "stack":
			case len(e.Path) == 2 && pull == nil:
				var failure error
				if e.Type != "NOT_FOUND" {
					failure = windowGraphQLRefusal(e)
				}
				data.Repository.refuse(alias, e.answer(), failure)
				continue
			case named:
				data.Repository.refuse(alias, e.answer(), windowGraphQLRefusal(e))
				continue
			default:
				return windowGraphQLRefusal(e)
			}
		case *windowReadinessCensusRead:
			if len(e.Path) >= 5 && e.Path[0] == "repository" && e.Path[1] == "pullRequests" && e.Path[2] == "nodes" && part(4) == "stack" &&
				data.Repository != nil && data.Repository.Pulls != nil {
				if i, ok := windowNodeIndex(e.Path[3], len(data.Repository.Pulls.Nodes)); ok {
					pull = &data.Repository.Pulls.Nodes[i]
				}
			}
			if pull == nil || pull.Number <= 0 {
				return windowGraphQLRefusal(e)
			}
		default:
			return windowGraphQLRefusal(e)
		}
		pull.StackUnread = true
		pull.leave(mergewindow.UnreadStack, e.answer())
	}
	return nil
}

// windowNodeIndex is the index of a list of n nodes that v, an element of a GraphQL error's path,
// names: a whole number from 0 to n-1. Any other value names no node.
func windowNodeIndex(v any, n int) (int, bool) {
	f, ok := v.(float64)
	if !ok || f < 0 || f >= float64(n) || f != math.Trunc(f) {
		return 0, false
	}
	return int(f), true
}

func (d *windowDirectRepository) refuse(alias, answer string, failure error) {
	if d.refusals == nil {
		d.refusals = map[string]string{}
	}
	d.Pulls[alias], d.refusals[alias] = nil, answer
	if failure != nil {
		if d.failures == nil {
			d.failures = map[string]error{}
		}
		d.failures[alias] = failure
	}
}
