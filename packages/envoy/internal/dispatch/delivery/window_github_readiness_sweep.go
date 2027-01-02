package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var (
	errReadinessIncomplete = errors.New("readiness sweep incomplete")
	errReadinessNotRun     = errors.New("the readiness read did not run: its lease is held elsewhere or could not be taken")
)

const windowReadinessLastAttempt = `greatest(w.github_readiness_complete_at, w.github_readiness_empty_at)`

const windowReadinessLegacyPush = `case when w.base_moved_at > greatest(` + windowReadinessLastAttempt + `, '-infinity')
	then w.base_moved_at end`

const windowReadinessFirstPush = `least(w.github_readiness_push_at, w.github_readiness_census_push_at, ` + windowReadinessLegacyPush + `)`

const windowReadinessGapOwed = `(g.repo is null or g.repo = w.repo) and
	g.recorded_at > greatest(w.github_readiness_complete_at, w.github_readiness_prior_empty_at, '-infinity')`

var windowReadinessEventDelay = `make_interval(secs => ` + fmt.Sprint(windowReadinessPushDelay.Seconds()) + `)`

// windowReadinessEventCensus selects, as first, the earliest invalidation of an open pull request's
// readiness in the repository row w, as by an event, that a read of that pull request answered less
// than five minutes after the invalidation and that no census has started at least five minutes
// after. A read right after an event can get GitHub's answer from before the event: the census lists
// the repository again (windowReadinessEventDue), at most once in five minutes however many pull
// requests change, where a read of each pull request again would send a request for each of them.
// The stored observation keeps that invalidation (census_owed_from, windowReadinessOwedObservation)
// while it keeps the early read's answers, so a later invalidation that leaves them, as by a status,
// does not take the census away. An invalidation no read has answered yet is the repair's, as main's
// due query has it.
var windowReadinessEventCensus = `select min(least(
		case when f.github_readiness_invalidated_at + ` + windowReadinessEventDelay + ` > coalesce(` + windowReadinessLastAttempt + `, '-infinity')
			and (f.github_readiness->>'read_at')::timestamptz > f.github_readiness_invalidated_at
			and (f.github_readiness->>'read_at')::timestamptz < f.github_readiness_invalidated_at + ` + windowReadinessEventDelay + `
			then f.github_readiness_invalidated_at end,
		case when (f.github_readiness->>'census_owed_from')::timestamptz + ` + windowReadinessEventDelay + ` > coalesce(` + windowReadinessLastAttempt + `, '-infinity')
			then (f.github_readiness->>'census_owed_from')::timestamptz end)) as first
	from pull_request_window_facts f
	where f.repo = w.repo
		and exists (select from pull_request_heads h where lower(h.repo) = f.repo and h.number = f.number and h.state = 'open')`

// windowReadinessOwedObservation is the observation $5 as the facts row f stores it, with
// census_owed_from (mergewindow.GitHubReadiness.CensusOwedFrom): the earlier of the row's
// invalidation, where the read answered it less than five minutes after it, and the row's own
// census_owed_from, where the read came less than five minutes after that.
var windowReadinessOwedObservation = `(select case when owed is null then $5::jsonb - 'census_owed_from'
		else jsonb_set($5::jsonb, '{census_owed_from}', to_jsonb(owed)) end
	from (select least(
		case when ($5::jsonb->>'read_at')::timestamptz > f.github_readiness_invalidated_at
			and ($5::jsonb->>'read_at')::timestamptz < f.github_readiness_invalidated_at + ` + windowReadinessEventDelay + `
			then f.github_readiness_invalidated_at end,
		case when (f.github_readiness->>'census_owed_from')::timestamptz + ` + windowReadinessEventDelay + ` > ($5::jsonb->>'read_at')::timestamptz
			then (f.github_readiness->>'census_owed_from')::timestamptz end) as owed) o)`

// windowReadinessEventDue is when the census windowReadinessEventCensus owes, joined as ev, is due:
// five minutes after the last census attempt, as main's census every five minutes. The time does not
// move with the events, so events that keep coming still get a census every five minutes.
var windowReadinessEventDue = `case when ev.first is not null
	then coalesce(` + windowReadinessLastAttempt + ` + ` + windowReadinessEventDelay + `, ev.first) end`

// MergeWindowReadinessBackstopChannel wakes the census when a repository starts, a base moves or a gap is recorded.
const MergeWindowReadinessBackstopChannel = "dispatch_merge_window_readiness_backstop"

const (
	windowReadinessSweepLease    = "merge-window-github-readiness-sweep"
	windowReadinessChecksLease   = "merge-window-github-readiness-checks"
	windowReadinessSweepInterval = 5 * time.Minute
	windowReadinessRetry         = 5 * time.Minute
	windowReadinessPushDelay     = 5 * time.Minute
	windowReadinessSweepTimeout  = 6*time.Minute + 30*time.Second
	windowReadinessSweepPullTime = 500 * time.Millisecond
	windowReadinessSweepShare    = 18 * time.Second
	windowReadinessEventShare    = 6 * time.Second
	windowReadinessCheckBatch    = 20
	windowReadinessStartRetry    = time.Second
	windowReadinessStartRetryMax = 5 * time.Minute
	windowReadinessConfirmations = 3
	windowReadinessStampTimeout  = 30 * time.Second
	windowReadinessCountTimeout  = 10 * time.Second
	windowReadinessGridMatch     = 2 * time.Minute
)

const windowReadinessPullIDs = `fullDatabaseId repository{fullDatabaseId}`

const windowReadinessIdentity = `number ` + windowReadinessPullIDs + ` state headRefOid baseRefName baseRefOid isDraft mergeable reviewDecision reviewRequests{totalCount} stack{number baseRefName}`

const windowReadinessSubjectSelection = windowReadinessIdentity +
	` baseRef{target{oid}} potentialMergeCommit{oid parents(first:3){nodes{oid}}}`

const windowReadinessReviewNodes = windowReviewPageInfo + ` nodes{databaseId state submittedAt author{login ... on Node{id}} commit{oid}}`

// readGitHubReadinessAtStart holds the merged-review checks' lease (windowReadinessChecksLease)
// around its pass under the sweep's lease, since its read also reads those checks: no process's
// merged-review pass reads them beside it, and Run starts this process's merged-review loop only
// once it returns, so the two never hold a connection each under the one reservation. The pass's
// writes stay fenced by the sweep's lease, the inner one.
func (r *WindowReconcile) readGitHubReadinessAtStart(ctx context.Context, leases, checksLeases duty.Leases) {
	backoff := duty.Backoff{First: windowReadinessStartRetry, Max: windowReadinessStartRetryMax}
	for {
		err := errReadinessNotRun
		duty.ExclusiveFenced(ctx, r.logger, checksLeases, windowReadinessChecksLease, time.Time{}, 0, func(ctx context.Context) {
			duty.ExclusiveFenced(ctx, r.logger, leases, windowReadinessSweepLease, time.Time{}, 0, func(ctx context.Context) {
				err = r.sweepGitHubReadiness(ctx)
			})
		})
		if err == nil || ctx.Err() != nil {
			return
		}
		if r.readinessCovered(ctx) {
			r.logger.Warn("dispatch: merge window readiness read at start; every repository holds coverage, so the sweep's schedule reads again", "error", err)
			return
		}
		wait := backoff.Next()
		if !errors.Is(err, errReadinessNotRun) {
			wait = min(wait, max(r.nextCompleteReadinessRead(ctx).Sub(r.clock.Now()), windowReadinessStartRetry))
		}
		r.logger.Warn("dispatch: merge window readiness read at start", "error", err, "retry_in", wait)
		if r.clock.Sleep(ctx, wait) != nil {
			return
		}
	}
}

func (r *WindowReconcile) readinessCovered(ctx context.Context) bool {
	count, cancel := r.clock.WithTimeout(ctx, windowReadinessCountTimeout)
	defer cancel()
	var covered bool
	err := r.pool.QueryRow(count, `select not exists (select from unnest($1::text[]) c(repo)
		left join merge_window_repositories w on w.repo = c.repo
		where coalesce(w.github_readiness_complete_at, w.github_readiness_empty_at) is null)`, r.readiness).Scan(&covered)
	return err == nil && covered
}

// sweepGitHubReadiness is the read at start: it lists every readiness repository at once, each on
// its own, as readReadinessScopes says, and reads the head checks of their merged pull requests
// whose passing review waits for them.
func (r *WindowReconcile) sweepGitHubReadiness(ctx context.Context) error {
	scopes := make([]windowReadinessScope, 0, len(r.readiness))
	for _, repo := range r.readiness {
		scopes = append(scopes, windowReadinessScope{repo: repo, reason: "start"})
	}
	_, err := r.readReadinessScopes(ctx, scopes, true)
	return err
}

// claimReadinessPushes moves the repository's pending push to the census about to start, so a
// push that arrives while it reads stays pending for the next census.
func (r *WindowReconcile) claimReadinessPushes(ctx context.Context, repo string) error {
	return duty.WriteFenced(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update merge_window_repositories w
			set github_readiness_census_push_at = `+windowReadinessFirstPush+`,
				github_readiness_push_at = null
			where repo = $1`, repo)
		return err
	})
}

func (r *WindowReconcile) runGitHubReadinessSweep(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	duty.RunWoken(ctx, duty.WokenLoop{
		Clock: r.clock, Wake: wake, MinGap: windowWakeGap,
		Pass: func(ctx context.Context) time.Time {
			var next time.Time
			served := duty.ExclusiveFenced(ctx, r.logger, leases, windowReadinessSweepLease, time.Time{}, 0, func(leased context.Context) {
				var err error
				next, err = r.readOwedGitHubReadiness(leased)
				if err != nil && leased.Err() == nil {
					r.logger.Warn("dispatch: merge window readiness backstop", "error", err)
					if next.IsZero() {
						next = r.clock.Now().Add(windowReadinessRetry)
					}
				}
			})
			if !served {
				return r.clock.Now().Add(duty.Jittered(windowWakeGap))
			}
			if look := r.clock.Now().Add(windowReadinessPushDelay); next.IsZero() || next.After(look) {
				return look
			}
			return next
		},
	})
}

// runMergedReviewChecks reads the head checks of merged pull requests whose passing review waits
// for them once in each period, under a lease of their own (windowReadinessChecksLease) and no
// turn of this process, so a census pass that runs longer than the period holds none of them.
func (r *WindowReconcile) runMergedReviewChecks(ctx context.Context, leases duty.Leases, first time.Time) {
	duty.RunWoken(ctx, duty.WokenLoop{Clock: r.clock, MinGap: windowWakeGap,
		Pass: func(ctx context.Context) time.Time {
			if r.clock.Now().Before(first) {
				return first
			}
			now := r.clock.Now()
			next := now.Add(windowReadinessSweepInterval)
			ran := duty.ExclusiveFenced(ctx, r.logger, leases, windowReadinessChecksLease, now, windowReadinessSweepInterval, func(ctx context.Context) {
				if err := r.sweepMergedReviewChecks(ctx); err != nil && ctx.Err() == nil {
					r.logger.Warn("dispatch: merge window merged review checks", "error", err)
				}
			})
			if !ran && ctx.Err() == nil {
				if served, err := duty.PeriodServed(ctx, r.pool, windowReadinessChecksLease, now, windowReadinessSweepInterval); err != nil || !served {
					return r.clock.Now().Add(duty.Jittered(windowWakeGap))
				}
			}
			return next
		},
	})
}

// sweepMergedReviewChecks reads, for each readiness repository on its own and at the same time as
// the others, the head checks of its merged pull requests whose passing review waits for them, so
// a slow repository holds no other.
func (r *WindowReconcile) sweepMergedReviewChecks(ctx context.Context) error {
	errs := make([]error, len(r.readiness))
	var repos sync.WaitGroup
	for i, full := range r.readiness {
		repos.Go(func() {
			errs[i] = r.sweepMergedReviewChecksOf(ctx, full)
		})
	}
	repos.Wait()
	return errors.Join(errs...)
}

func (r *WindowReconcile) sweepMergedReviewChecksOf(ctx context.Context, full string) error {
	repo, err := settingRepo(full)
	if err != nil {
		return err
	}
	cost := windowPassCost{lane: githubapp.GraphQLBulk, queryShare: windowReadinessSweepShare}
	start := r.clock.Now()
	bound := r.readinessSweepTimeout(ctx, full)
	readCtx := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	readCtx, cancel := r.clock.WithTimeout(cost.requests.Observe(readCtx, full), bound)
	err = r.readMergedReviewChecks(readCtx, repo, &cost)
	cancel()
	r.logger.Info("dispatch: merge window merged review checks", "repo", full, "complete", err == nil,
		"github_time", cost.github+cost.readinessRuleTime, "wall", r.clock.Now().Sub(start), "requests", cost.requests.Counts(), "error", err)
	r.logUnread(&cost)
	if err != nil {
		return fmt.Errorf("%s: %w", full, err)
	}
	return nil
}

func (r *WindowReconcile) readinessSweepTimeout(ctx context.Context, repo string) time.Duration {
	count, cancel := r.clock.WithTimeout(ctx, windowReadinessCountTimeout)
	defer cancel()
	var open int64
	if err := r.pool.QueryRow(count, `select count(*) from pull_request_heads where lower(repo) = lower($1) and state = 'open'`,
		repo).Scan(&open); err != nil {
		r.logger.Warn("dispatch: merge window readiness read could not count its open pull requests and takes the fixed bound",
			"repo", repo, "error", err, "bound", windowReadinessSweepTimeout)
		return windowReadinessSweepTimeout
	}
	return windowReadinessSweepTimeout + time.Duration(open)*windowReadinessSweepPullTime
}

type windowReadinessScope struct {
	repo          string
	gap           *time.Time
	spacedSeconds *float64
	gapLimit      *float64
	hourlySeconds *float64
	pushSeconds   *float64
	eventSeconds  *float64
	eventSince    *float64
	gapSince      *float64
	retryDelay    time.Duration
	failures      int
	due           time.Time
	reason        string
}

// readOwedGitHubReadiness lists each readiness repository that owes a census
// (owedReadinessScopes), as readReadinessScopes says, and returns the earliest deadline the
// repositories owe.
func (r *WindowReconcile) readOwedGitHubReadiness(ctx context.Context) (time.Time, error) {
	scopes, err := r.owedReadinessScopes(ctx, r.readiness)
	if err != nil {
		return time.Time{}, err
	}
	return r.readReadinessScopes(ctx, scopes, false)
}

// owedReadinessScopes answers, for each of repos that has a repository row, when its next census
// is due and why. Once this process has read a repository, its census lists only at the times of a
// census that lists the repository every five minutes, at the first such time no earlier than its
// due time and than the push, event or gap that owes it: a push owes the next one after it, as that
// census's next listing covers it, where its due time is five minutes after it. So a census owed
// between two of those times lists at the next one and never between them, and pays at each phase
// what the five-minute census pays. Where the repository's last census is this process's, those
// times are this process's grid (readinessGridPoint); where another process's census came after it,
// they are the clock's five-minute boundaries (readinessClockBoundary). The database stamps a
// census (windowReadinessLastAttempt) at its first request, a little after its start, so where that
// stamp is this process's last census, or another census at a boundary, the database's times count
// from that start or boundary. A retry that this process's last census left at its end owes no later
// time than the next point of its grid, five minutes after that census started.
func (r *WindowReconcile) owedReadinessScopes(ctx context.Context, repos []string) ([]windowReadinessScope, error) {
	period := windowColdReadAge
	if r.readinessUnrepaired.Load() {
		period = windowReadinessRetry
	}
	rows, err := r.pool.Query(ctx, `
		select w.repo, gap.at,
			extract(epoch from (`+windowReadinessLastAttempt+` + $4::interval) - statement_timestamp())::float8,
			extract(epoch from gap.first + $4::interval - statement_timestamp())::float8,
			extract(epoch from (`+windowReadinessLastAttempt+` + $2::interval) - statement_timestamp())::float8,
			extract(epoch from (`+windowReadinessFirstPush+` + $3::interval) - statement_timestamp())::float8,
			extract(epoch from `+windowReadinessEventDue+` - statement_timestamp())::float8,
			greatest(0, extract(epoch from w.github_readiness_retry_at - statement_timestamp()))::float8,
			coalesce(w.github_readiness_census_failures, 0),
			extract(epoch from ev.first - statement_timestamp())::float8,
			extract(epoch from gap.at - statement_timestamp())::float8
		from merge_window_repositories w
		left join lateral (
			select max(g.recorded_at) as at, min(g.recorded_at) as first from merge_window_event_gaps g
			where `+windowReadinessGapOwed+`
		) gap on true
		left join lateral (`+windowReadinessEventCensus+`) ev on true
		where w.repo = any($1)
		order by w.repo`, repos, period, windowReadinessPushDelay, windowReadinessRetry)
	if err != nil {
		return nil, err
	}
	scopes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessScope, error) {
		var scope windowReadinessScope
		var seconds float64
		err := row.Scan(&scope.repo, &scope.gap, &scope.spacedSeconds, &scope.gapLimit, &scope.hourlySeconds, &scope.pushSeconds,
			&scope.eventSeconds, &seconds, &scope.failures, &scope.eventSince, &scope.gapSince)
		scope.retryDelay = time.Duration(seconds * float64(time.Second))
		return scope, err
	})
	if err != nil {
		return nil, err
	}
	periods, err := r.readinessPeriodDeadlines(ctx, scopes)
	if err != nil {
		return nil, err
	}
	now := r.clock.Now()
	for i := range scopes {
		scope := &scopes[i]
		start, end, gridded := r.readinessCensusGrid(scope.repo)
		var last time.Time
		if scope.spacedSeconds != nil {
			last = now.Add(readinessSeconds(*scope.spacedSeconds) - windowReadinessRetry)
		}
		laterFailure := scope.retryDelay > 0 &&
			now.Add(scope.retryDelay-windowReadinessRetry).After(end.Add(windowReadinessGridMatch))
		own := gridded && !last.After(start.Add(windowReadinessGridMatch)) && !laterFailure
		base := now
		if gridded && !last.IsZero() {
			began := start
			if !own {
				began = last.Add(windowReadinessSweepInterval / 2).Truncate(windowReadinessSweepInterval)
			}
			if shift := last.Sub(began); shift.Abs() <= windowReadinessGridMatch {
				base = now.Add(-shift)
			}
		}
		fromDB := func(seconds float64) time.Time { return base.Add(readinessSeconds(seconds)) }
		var since *float64
		scope.due = now
		scope.reason = "initial coverage"
		switch {
		case scope.gap != nil:
			scope.reason = "recorded event gap"
			since = scope.gapSince
			hold := scope.spacedSeconds
			if period, ok := periods[strings.ToLower(scope.repo)]; ok && hold != nil && scope.gapLimit != nil {
				if limit := min(period, *scope.gapLimit); limit > *hold {
					hold = &limit
				}
			}
			if hold != nil && *hold > 0 {
				wait := *hold
				if scope.pushSeconds != nil && *scope.pushSeconds < wait {
					wait = max(*scope.pushSeconds, 0)
				}
				if scope.eventSeconds != nil && *scope.eventSeconds < wait {
					wait = max(*scope.eventSeconds, 0)
				}
				scope.due = fromDB(wait)
			}
		case scope.pushSeconds != nil && scope.hourlySeconds != nil && *scope.pushSeconds < *scope.hourlySeconds &&
			(scope.eventSeconds == nil || *scope.pushSeconds <= *scope.eventSeconds):
			scope.reason = "base branch moved"
			scope.due = fromDB(*scope.pushSeconds)
		case scope.eventSeconds != nil && scope.hourlySeconds != nil && *scope.eventSeconds < *scope.hourlySeconds:
			scope.reason = "pull request event"
			since = scope.eventSince
			scope.due = fromDB(*scope.eventSeconds)
		case scope.hourlySeconds != nil:
			scope.reason = "hourly recovery"
			scope.due = fromDB(*scope.hourlySeconds)
			if period != windowColdReadAge {
				scope.reason = "census without repairs"
				if at, ok := r.readinessCensusStart(scope.repo); ok && at.Add(period).After(scope.due) {
					scope.due = at.Add(period)
				}
			}
		}
		from := scope.due
		if scope.reason == "base branch moved" {
			from = from.Add(-windowReadinessPushDelay)
		}
		if since != nil && fromDB(*since).After(from) {
			from = fromDB(*since)
		}
		if retry := base.Add(scope.retryDelay); scope.retryDelay > 0 {
			if retry.After(scope.due) {
				scope.due = retry
			}
			if !own && retry.After(from) {
				from = retry
			}
		}
		if scope.spacedSeconds != nil {
			spaced := fromDB(*scope.spacedSeconds)
			if spaced.After(scope.due) {
				scope.due = spaced
			}
			if spaced.After(from) {
				from = spaced
			}
		}
		switch {
		case own:
			scope.due = readinessGridPoint(start, end, from)
		case gridded:
			scope.due = readinessClockBoundary(from)
		}
	}
	return scopes, nil
}

// readinessGridPoint is the first point, no earlier than from, of the grid that a census listing
// every five minutes keeps after its listing that started at start and ended at end: its next
// listing five minutes after start, or at end where the listing ran longer, and then one every
// windowReadinessSweepInterval.
func readinessGridPoint(start, end, from time.Time) time.Time {
	next := start.Add(windowReadinessSweepInterval)
	if end.After(next) {
		next = end
	}
	if late := from.Sub(next); late > 0 {
		next = next.Add((late + windowReadinessSweepInterval - 1) / windowReadinessSweepInterval * windowReadinessSweepInterval)
	}
	return next
}

// readinessClockBoundary is the first of the clock's five-minute boundaries no earlier than from:
// where a census that lists every five minutes in each of several processes, under a lease that
// serves each five-minute period once (duty.Exclusive with a period), comes to list. A process that
// another process kept from the lease, or whose period another pass served, tries again at the
// next boundary, so the processes' listings start at those boundaries.
func readinessClockBoundary(from time.Time) time.Time {
	at := from.Truncate(windowReadinessSweepInterval)
	if at.Before(from) {
		at = at.Add(windowReadinessSweepInterval)
	}
	return at
}

func readinessSeconds(seconds float64) time.Duration {
	return time.Duration(seconds * float64(time.Second))
}

// readReadinessScopes lists each of scopes, each on its own and at the same time as the others: at
// once where start holds, as at the read at start, and otherwise at its due time where that has
// come. While a first read of the call has not ended, a repository whose due time had not come
// lists once its census is due (owedReadinessScopes), and that read is a first read of the call
// too; a repository whose read in the call has ended lists again once its census is due, at least
// five minutes after its last read in this call began. Each repository looks at its due time
// again at least every windowReadinessPushDelay. The call ends when its last first read ends: no
// repository starts a first read after that, and the call cuts short each later read still
// running, its completion stamp and the queries of due times included, and waits for them to
// stop. So no first read of a repository is cut short, and a read cut short is a second read of
// its repository, which leaves the repository owed as before it; its error is not an error of
// the call. A slow read holds neither the read nor the next read of another repository, and a
// slow later read does not hold the call. It returns the earliest deadline the repositories owe;
// a repository whose read failed, other than at start and not cut short, owes none sooner than the
// first point of its census grid (readinessGridPoint) at or after that read ended, or than
// windowReadinessRetry after it where this process has not read the repository. The due times that
// the end of the call left unread come from one query with a limit of windowReadinessCountTimeout.
func (r *WindowReconcile) readReadinessScopes(ctx context.Context, scopes []windowReadinessScope, start bool) (time.Time, error) {
	var nextMu sync.Mutex
	var next time.Time
	retryAt := func(at time.Time) {
		nextMu.Lock()
		defer nextMu.Unlock()
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	now := r.clock.Now()
	first := make([]bool, len(scopes))
	var owed int64
	for i, scope := range scopes {
		if first[i] = start || !scope.due.After(now); first[i] {
			owed++
		}
	}
	if owed == 0 {
		for _, scope := range scopes {
			retryAt(scope.due)
		}
		return next, nil
	}
	errs := make([]error, len(scopes))
	settled := make([]bool, len(scopes))
	floors := make([]time.Time, len(scopes))
	failed := func(i int, read context.Context, err error) {
		if err != nil && !start && read.Err() == nil {
			now := r.clock.Now()
			floors[i] = now.Add(windowReadinessRetry)
			if census, end, ok := r.readinessCensusGrid(scopes[i].repo); ok {
				floors[i] = readinessGridPoint(census, end, now)
			}
		}
	}
	repeats, endRepeats := context.WithCancel(ctx)
	defer endRepeats()
	var firstReads atomic.Int64
	firstReads.Store(owed)
	endFirstRead := func() {
		if firstReads.Add(-1) == 0 {
			endRepeats()
		}
	}
	var repos sync.WaitGroup
	for i, scope := range scopes {
		repos.Go(func() {
			read := first[i]
			var spaced time.Time
			if read {
				spaced = r.clock.Now().Add(windowReadinessSweepInterval)
				errs[i] = r.readReadinessScope(ctx, ctx, scope, start)
				failed(i, ctx, errs[i])
				endFirstRead()
			}
			settle := func(at time.Time) {
				retryAt(at)
				settled[i] = true
			}
			for fresh := !first[i]; repeats.Err() == nil; fresh = false {
				if !fresh {
					owedNow, err := r.owedReadinessScopes(repeats, []string{scope.repo})
					if repeats.Err() != nil {
						return
					}
					if err != nil {
						errs[i] = errors.Join(errs[i], fmt.Errorf("%s: read readiness census deadline: %w", scope.repo, err))
						settle(r.clock.Now().Add(windowWakeGap))
						return
					}
					if len(owedNow) != 1 {
						settled[i] = true
						return
					}
					scope = owedNow[0]
				}
				due := scope.due
				if spaced.After(due) {
					due = spaced
				}
				if floors[i].After(due) {
					due = floors[i]
				}
				look := r.clock.Now().Add(windowReadinessPushDelay)
				wait := due
				if look.Before(wait) {
					wait = look
				}
				if !r.awaitReadinessRead(repeats, wait) {
					settle(due)
					return
				}
				if due.After(r.clock.Now()) {
					continue
				}
				if !read {
					if !joinReadinessReads(&firstReads) {
						settle(due)
						return
					}
					read = true
					spaced = r.clock.Now().Add(windowReadinessSweepInterval)
					err := r.readReadinessScope(ctx, ctx, scope, false)
					failed(i, ctx, err)
					errs[i] = errors.Join(errs[i], err)
					endFirstRead()
					continue
				}
				spaced = r.clock.Now().Add(windowReadinessSweepInterval)
				err := r.readReadinessScope(repeats, ctx, scope, false)
				if repeats.Err() != nil && err != nil {
					settle(due)
					return
				}
				failed(i, repeats, err)
				errs[i] = errors.Join(errs[i], err)
			}
		})
	}
	repos.Wait()
	var unsettled []string
	index := make(map[string]int, len(scopes))
	for i, scope := range scopes {
		index[strings.ToLower(scope.repo)] = i
		if !settled[i] {
			unsettled = append(unsettled, scope.repo)
		}
	}
	if !start && len(unsettled) != 0 && ctx.Err() == nil {
		bounded, cancel := context.WithTimeout(ctx, windowReadinessCountTimeout)
		owedNow, err := r.owedReadinessScopes(bounded, unsettled)
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("read readiness census deadlines: %w", err))
			retryAt(r.clock.Now().Add(windowWakeGap))
		}
		for _, scope := range owedNow {
			due := scope.due
			if i, ok := index[strings.ToLower(scope.repo)]; ok && floors[i].After(due) {
				due = floors[i]
			}
			retryAt(due)
		}
	}
	return next, errors.Join(errs...)
}

// joinReadinessReads counts one more first read in reads while a first read still runs, and
// reports whether it did.
func joinReadinessReads(reads *atomic.Int64) bool {
	for n := reads.Load(); n > 0; n = reads.Load() {
		if reads.CompareAndSwap(n, n+1) {
			return true
		}
	}
	return false
}

// awaitReadinessRead waits until due, and reports whether ctx is still live.
func (r *WindowReconcile) awaitReadinessRead(ctx context.Context, due time.Time) bool {
	if ctx.Err() == nil && due.After(r.clock.Now()) {
		timer := r.clock.NewTimerAt(due)
		defer timer.Stop()
		select {
		case <-timer.C():
		case <-ctx.Done():
		}
	}
	return ctx.Err() == nil
}

// readReadinessScope claims the pushes scope's census serves and lists its repository. A failed
// census other than the read at start waits windowReadinessRetry and counts as a failure of the
// repository, unless the end of call, the read that runs its reads that start at once, cut it
// short: that read leaves its repository owed as before it.
func (r *WindowReconcile) readReadinessScope(ctx, call context.Context, scope windowReadinessScope, start bool) error {
	if err := r.claimReadinessPushes(ctx, scope.repo); err != nil {
		return fmt.Errorf("%s: reserve readiness listing: %w", scope.repo, err)
	}
	_, err := r.readGitHubReadinessRepository(ctx, scope, start)
	if err == nil {
		return nil
	}
	err = fmt.Errorf("%s: %w", scope.repo, err)
	if start || errors.Is(context.Cause(ctx), duty.ErrFenced) || ctx.Err() != nil && call.Err() == nil {
		return err
	}
	failures := min(scope.failures+1, maxReadinessFailures)
	if errors.Is(err, errReadinessIncomplete) {
		failures = 0
	}
	if ctx.Err() != nil {
		failures = scope.failures
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	_, writeErr := duty.ExecFenced(writeCtx, r.pool, `update merge_window_repositories
		set github_readiness_retry_at = clock_timestamp() + $2::interval,
			github_readiness_census_failures = $3
		where repo = $1`, scope.repo, windowReadinessRetry, failures)
	cancel()
	if writeErr != nil {
		return errors.Join(err, fmt.Errorf("%s: record readiness retry: %w", scope.repo, writeErr))
	}
	return err
}

func (r *WindowReconcile) readinessPeriodDeadlines(ctx context.Context, scopes []windowReadinessScope) (map[string]float64, error) {
	var gapped []string
	for _, scope := range scopes {
		if scope.gap != nil {
			gapped = append(gapped, scope.repo)
		}
	}
	if len(gapped) == 0 {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, windowReadinessDue+`
		select lower(repo), extract(epoch from min(greatest(date_bin($2::interval, read_at,
			coalesce(census_at, timestamptz '2000-01-01 00:00:00+00')) + $2::interval, `+windowReadinessRepairHolds+`))
			- statement_timestamp())::float8
		from observations where review_policy and read_at is not null and coalesce(read_at >= empty_at, true)
		group by lower(repo)`,
		gapped, windowReadinessRetry, windowReadinessRefusedRetry, windowColdReadAge)
	if err != nil {
		return nil, err
	}
	periods := make(map[string]float64)
	var repo string
	var seconds float64
	_, err = pgx.ForEachRow(rows, []any{&repo, &seconds}, func() error {
		periods[repo] = seconds
		return nil
	})
	return periods, err
}

// readinessCensusStart is when, on the reconcile's clock, this process last started a census of
// repo.
func (r *WindowReconcile) readinessCensusStart(repo string) (time.Time, bool) {
	r.readinessCensusMu.Lock()
	defer r.readinessCensusMu.Unlock()
	at, ok := r.readinessCensusAt[strings.ToLower(repo)]
	return at, ok
}

// readinessCensusGrid is when, on the reconcile's clock, this process's last census of repo started
// and ended, and whether this process has read repo: the grid of this process's census of repo
// starts five minutes after that start, or at that end where the census ran longer
// (readinessGridPoint).
func (r *WindowReconcile) readinessCensusGrid(repo string) (start, end time.Time, ok bool) {
	r.readinessCensusMu.Lock()
	defer r.readinessCensusMu.Unlock()
	key := strings.ToLower(repo)
	start, ok = r.readinessCensusAt[key]
	return start, r.readinessCensusEnd[key], ok
}

func (r *WindowReconcile) readGitHubReadinessScope(ctx context.Context, scope windowReadinessScope, reason string) (bool, error) {
	scope.reason = reason
	return r.readGitHubReadinessRepository(ctx, scope, false)
}

// nextCompleteReadinessRead is the earliest due time (owedReadinessScopes) of a repository whose
// last census in this process was complete, and at most windowReadinessSweepInterval from now.
func (r *WindowReconcile) nextCompleteReadinessRead(ctx context.Context) time.Time {
	next := r.clock.Now().Add(windowReadinessSweepInterval)
	var complete []string
	r.readinessCensusMu.Lock()
	for _, full := range r.readiness {
		if r.readinessComplete[strings.ToLower(full)] {
			complete = append(complete, full)
		}
	}
	r.readinessCensusMu.Unlock()
	if len(complete) == 0 {
		return next
	}
	scopes, err := r.owedReadinessScopes(ctx, complete)
	if err != nil {
		return next
	}
	for _, scope := range scopes {
		if scope.due.Before(next) {
			next = scope.due
		}
	}
	return next
}

func (r *WindowReconcile) readGitHubReadinessRepository(ctx context.Context, scope windowReadinessScope, start bool) (bool, error) {
	repo, err := settingRepo(scope.repo)
	if err != nil {
		return false, err
	}
	cost := windowPassCost{lane: githubapp.GraphQLBulk, queryShare: windowReadinessSweepShare}
	begin := r.clock.Now()
	bound := r.readinessSweepTimeout(ctx, repo.full)
	readCtx := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	readCtx, cancel := r.clock.WithTimeout(cost.requests.Observe(readCtx, repo.full), bound)
	defer cancel()
	var checksErr error
	if start {
		checksErr = r.readMergedReviewChecks(readCtx, repo, &cost)
	}
	complete, err := r.sweepGitHubReadinessRepository(readCtx, ctx, repo, &cost)
	err = errors.Join(checksErr, err)
	end := r.clock.Now()
	r.readinessCensusMu.Lock()
	key := strings.ToLower(repo.full)
	if err == nil || ctx.Err() == nil {
		if r.readinessCensusAt == nil {
			r.readinessCensusAt = make(map[string]time.Time)
			r.readinessCensusEnd = make(map[string]time.Time)
		}
		r.readinessCensusAt[key] = begin
		r.readinessCensusEnd[key] = end
		if r.readinessComplete == nil {
			r.readinessComplete = make(map[string]bool)
		}
		r.readinessComplete[key] = err == nil
	}
	r.readinessCensusMu.Unlock()
	outcome := "complete"
	switch {
	case err != nil:
		outcome = "incomplete"
	case !complete:
		outcome = "UNKNOWN"
	}
	r.logger.Info("dispatch: merge window readiness census", "repo", repo.full, "scope", scope.reason, "gap_at", scope.gap,
		"window_start", begin, "window_end", end, "outcome", outcome, "complete", complete, "renewed", cost.readinessRenewed,
		"made_unread", cost.readinessInvalidated, "subjects", cost.readinessSubjects, "candidates", cost.readinessCandidates,
		"rules_reads", cost.readinessRuleReads, "github_time", cost.github+cost.readinessRuleTime, "wall", end.Sub(begin),
		"bound", bound, "requests", cost.requests.Counts(), "error", err)
	r.logUnread(&cost)
	return complete, err
}

func (r *WindowReconcile) sweepGitHubReadinessRepository(ctx, sweep context.Context, repo windowRepo, cost *windowPassCost) (bool, error) {
	queue, err := r.readQueueForCoverage(ctx, repo, cost)
	if err != nil {
		return false, err
	}
	if repo, err = repo.spelledAs(queue.nameWithOwner); err != nil {
		return false, err
	}
	scope, err := r.readinessRepo(ctx, repo, queue.branch, nil)
	if err != nil {
		return false, err
	}
	scope.wakesRepair, scope.wake = true, &windowReadinessWake{}
	var pushedBase string
	var seenMove *time.Time
	if err := r.pool.QueryRow(ctx, `
		select coalesce((select base_sha from merge_window_repositories w
			where w.repo = $1 and w.default_branch = $2 and w.base_moved_at <= $3
				and (w.base_moved_at > greatest(w.github_readiness_complete_at, '-infinity')
					or w.github_readiness_census_push_at is not null)), ''),
			(select base_moved_at from merge_window_repositories where repo = $1)`,
		repo.full, queue.branch, queue.started).Scan(&pushedBase, &seenMove); err != nil {
		return false, err
	}
	staleBase := pushedBase != "" && queue.base != pushedBase
	scope.staleCensusBase = &staleBase
	candidates := make([]int, 0, windowReadinessCheckBatch)
	listed := make(map[int]windowReadinessCensusHead, windowReadinessCheckBatch)
	uncovered := map[int]error{}
	readBatch := func(numbers []int, expected map[int]windowReadinessCensusHead) error {
		missing, err := r.readReadinessBatch(ctx, scope, numbers, expected, cost)
		maps.Copy(uncovered, missing)
		return err
	}
	census, err := r.readReadinessCensus(ctx, scope, cost, windowReadinessSubjectSelection, func(pulls []windowGitHubPull, started time.Time) error {
		observations := make([]windowReadinessSubject, 0, len(pulls))
		for _, p := range pulls {
			cost.readinessSubjects++
			if pushedBase != "" && p.BaseRef == queue.branch && p.ReadinessBase != nil && p.ReadinessBase.Target.OID != pushedBase {
				staleBase = true
			}
			if scope.candidate(p) || scope.readsReviewCheckPolicy(p) {
				cost.readinessCandidates++
				// The batch keeps the rules read before its facts (githubReadiness).
				r.readinessRules(ctx, scope, windowReadinessRulesRef(p), cost)
				candidates = append(candidates, p.Number)
				listed[p.Number] = scope.censusHead(p)
				if len(candidates) == cap(candidates) {
					if err := readBatch(candidates, listed); err != nil {
						return err
					}
					candidates = candidates[:0]
					clear(listed)
				}
				continue
			}
			observations = append(observations, windowReadinessSubject{pull: p, started: started})
		}
		missing, err := r.storeReadinessSubjects(ctx, scope, observations, cost)
		maps.Copy(uncovered, missing)
		return err
	})
	if err != nil {
		return false, err
	}
	if len(census.heads) == 0 {
		if ctx.Err() != nil && !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			return false, ctx.Err()
		}
		write, endWrite := r.readinessStampContext(ctx, sweep)
		defer endWrite()
		claimedPush := `least(w.github_readiness_census_push_at, case when w.base_moved_at <= $2
			then ` + windowReadinessLegacyPush + ` end)`
		_, err := duty.ExecFenced(write, r.pool, `update merge_window_repositories w
			set github_readiness_prior_empty_at = case when w.github_readiness_empty_at < $2
					then w.github_readiness_empty_at else w.github_readiness_prior_empty_at end,
				github_readiness_empty_at = greatest(w.github_readiness_empty_at, $2),
				github_readiness_census_failures = null,
				github_readiness_census_push_at = case when known.has_open_pulls then `+claimedPush+` end,
				github_readiness_retry_at = case when known.has_open_pulls and `+claimedPush+` is not null
					or exists(select from merge_window_event_gaps g where (g.repo is null or g.repo = w.repo)
						and g.recorded_at <= $2
						and g.recorded_at > greatest(w.github_readiness_complete_at, w.github_readiness_empty_at, '-infinity'))
					then clock_timestamp() + $3::interval end
			from (select exists(select from pull_request_heads h where lower(h.repo) = $1 and h.state = 'open') as has_open_pulls) known
			where w.repo = $1`, repo.full, queue.started, windowReadinessRetry)
		return false, err
	}
	if len(candidates) != 0 {
		if err := readBatch(candidates, listed); err != nil {
			return false, err
		}
	}
	membershipConfirmed := true
	var again map[int]bool
	if census.multiplePages {
		membershipConfirmed, again, err = r.confirmReadinessMembership(ctx, scope, census, uncovered, readBatch, cost)
	}
	unheld := r.readUnheldReadinessSubjects(ctx, repo, again, cost)
	if ctx.Err() != nil {
		if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			return false, errors.Join(err, unheld, ctx.Err())
		}
		err = fmt.Errorf("%w: the read ended at its bound after its full read: %w", errReadinessIncomplete, errors.Join(err, unheld, context.Cause(ctx)))
		unheld = nil
	}
	write, endWrite := r.readinessStampContext(ctx, sweep)
	defer endWrite()
	incomplete := errors.Join(err, readinessCoverageError(uncovered), unheld)
	var numbers []int
	if membershipConfirmed {
		numbers = append([]int{}, slices.Sorted(maps.Keys(uncovered))...)
	}
	var renewed bool
	var invalidated int
	var movedUnder bool
	stampErr := duty.WriteFenced(write, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		err := tx.QueryRow(write, `select coalesce(w.default_branch = $2 and w.base_moved_at is distinct from $3::timestamptz
				and w.base_moved_at <= $4 and w.base_sha is distinct from $5, false)
			from merge_window_repositories w where w.repo = $1 for no key update`,
			repo.full, queue.branch, seenMove, queue.started, queue.base).Scan(&movedUnder)
		if errors.Is(err, pgx.ErrNoRows) {
			movedUnder, err = false, nil
		}
		if err != nil {
			return err
		}
		if err := tx.QueryRow(write, `
			with covered as (
				update merge_window_repositories w set github_readiness_complete_at = $2,
					github_readiness_retry_at = case when $4::boolean then null else w.github_readiness_retry_at end,
					github_readiness_push_at = case when $4::boolean and w.github_readiness_push_at <= $2 then null
						else w.github_readiness_push_at end,
					github_readiness_census_push_at = case when $4::boolean then null else least(w.github_readiness_census_push_at,
						case when w.base_moved_at <= $2 then `+windowReadinessLegacyPush+` end,
						case when $5::boolean then w.base_moved_at end,
						case when $3::int[] is null or exists (select from unnest($3::int[]) n(number)
							where not exists (select from pull_request_heads h
								where lower(h.repo) = lower(w.repo) and h.number = n.number and h.state = 'open'))
						then $2::timestamptz end) end,
					github_readiness_census_failures = case when $4::boolean then null else w.github_readiness_census_failures end
				where w.repo = $1 and (w.github_readiness_complete_at is null or w.github_readiness_complete_at < $2)
				returning w.repo
			), invalidated as (
				update pull_request_window_facts f
				set github_readiness = (f.github_readiness - 'mergeability_pending' - 'non_candidate')
						|| jsonb_build_object('review', '', 'conflict', 'UNKNOWN', 'head_checks', null, 'merge_checks', null),
					github_readiness_invalidated_at = clock_timestamp(),
					draft = null
				from covered
				where f.repo = covered.repo and f.github_readiness is not null
					and coalesce((f.github_readiness->>'read_at')::timestamptz < $2, true)
					and case when $3::int[] is null
						then exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')
						else f.number = any($3::int[]) end
				returning f.number
			)
			select exists (select from covered), (select count(*) from invalidated)`,
			repo.full, queue.started, numbers, incomplete == nil && !staleBase && !movedUnder, movedUnder).Scan(&renewed, &invalidated); err != nil || !renewed || invalidated == 0 {
			return err
		}
		_, err = tx.Exec(write, `select pg_notify($1, '')`, MergeWindowRefreshChannel)
		return err
	})
	if stampErr == nil {
		cost.readinessRenewed, cost.readinessInvalidated = renewed, invalidated
		if !renewed {
			stampErr = fmt.Errorf("%w: no repository row accepted the completion clock", errReadinessIncomplete)
		}
	}
	if incomplete != nil || stampErr != nil {
		return false, errors.Join(incomplete, stampErr)
	}
	if staleBase || movedUnder {
		_, err := duty.ExecFenced(ctx, r.pool, `update merge_window_repositories
			set github_readiness_retry_at = clock_timestamp() + $2::interval,
				github_readiness_census_failures = null
			where repo = $1`, repo.full, windowReadinessRetry)
		return false, err
	}
	return true, nil
}

// readinessStampContext is the context of a census's last write, its completion stamp or its
// empty listing: it has windowReadinessStampTimeout of its own, so it outlasts the bound of the
// read ctx, and it ends when ctx ends for another reason than its deadline, or when sweep ends.
// The returned func releases it.
func (r *WindowReconcile) readinessStampContext(ctx, sweep context.Context) (context.Context, func()) {
	write, cancelWrite := r.clock.WithTimeout(context.WithoutCancel(ctx), windowReadinessStampTimeout)
	stopWrite := context.AfterFunc(ctx, func() {
		if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			cancelWrite()
		}
	})
	endWrite := context.AfterFunc(sweep, cancelWrite)
	return write, func() {
		endWrite()
		stopWrite()
		cancelWrite()
	}
}

func (r *WindowReconcile) confirmReadinessMembership(ctx context.Context, scope windowReadinessRepo, census windowReadinessCensus,
	uncovered map[int]error, readBatch func([]int, map[int]windowReadinessCensusHead) error, cost *windowPassCost) (bool, map[int]bool, error) {
	identity := `number state headRefOid baseRefName`
	if len(scope.taskSubjects) != 0 {
		identity += " " + windowReadinessPullIDs
	}
	var confirmed windowReadinessCensus
	var failed []error
	listed := false
	again := map[int]bool{}
	for confirmation := 1; ; confirmation++ {
		next, err := r.readReadinessCensus(ctx, scope, cost, identity, func(pulls []windowGitHubPull, _ time.Time) error {
			for _, p := range pulls {
				head := scope.censusHead(p)
				if head.head == "" || head.baseRef == "" {
					return fmt.Errorf("the readiness census did not answer the head and target branch of #%d", p.Number)
				}
				if census.heads[p.Number] != head || uncovered[p.Number] != nil {
					again[p.Number] = true
				}
			}
			return nil
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("confirming read %d of %d: %w", confirmation, windowReadinessConfirmations, err))
		} else {
			confirmed, listed = next, true
		}
		if err == nil && !next.countChanged || ctx.Err() != nil || confirmation == windowReadinessConfirmations {
			break
		}
	}
	listErr := errors.Join(failed...)
	if !listed {
		return false, again, listErr
	}
	candidates := slices.Sorted(maps.Keys(again))
	if confirmed.countChanged {
		for number := range census.heads {
			if _, listed := confirmed.heads[number]; !listed && uncovered[number] == nil {
				uncovered[number] = fmt.Errorf("the open pull requests changed during each confirming read, and only the full read named #%d", number)
			}
		}
	}
	for _, number := range slices.Sorted(maps.Keys(uncovered)) {
		if _, listed := confirmed.heads[number]; !listed && !again[number] {
			candidates = append(candidates, number)
		}
	}
	for i := 0; i < len(candidates); i += windowReadinessCheckBatch {
		batch := candidates[i:min(i+windowReadinessCheckBatch, len(candidates))]
		for _, number := range batch {
			delete(uncovered, number)
		}
		if err := readBatch(batch, confirmed.heads); err != nil {
			return false, again, errors.Join(listErr, err)
		}
	}
	if confirmed.countChanged {
		listErr = errors.Join(listErr, fmt.Errorf("%w: open pull request membership changed during the last confirming read GitHub answered", errReadinessIncomplete))
	}
	return !confirmed.countChanged, again, listErr
}

func (r *WindowReconcile) readUnheldReadinessSubjects(ctx context.Context, repo windowRepo, again map[int]bool, cost *windowPassCost) error {
	if len(again) == 0 {
		return nil
	}
	rows, err := r.pool.Query(ctx, `select n from unnest($2::int[]) n
		where not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = n and h.state = 'open')
		order by n`, repo.full, slices.Collect(maps.Keys(again)))
	if err != nil {
		return err
	}
	unheld, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || len(unheld) == 0 {
		return err
	}
	return r.readDirectWithRepairs(ctx, repo, unheld, cost, nil)
}

type windowReadinessCensus struct {
	heads                       map[int]windowReadinessCensusHead
	multiplePages, countChanged bool
}

type windowReadinessCensusHead struct {
	head, baseRef        string
	repositoryID, pullID int64
}

func (repo windowReadinessRepo) censusHead(p windowGitHubPull) windowReadinessCensusHead {
	head := windowReadinessCensusHead{head: p.Head, baseRef: p.BaseRef}
	if _, native := repo.taskSubjects[p.Number]; native {
		head.repositoryID, head.pullID = p.readinessPullIDs()
	}
	return head
}

func (r *WindowReconcile) readReadinessCensus(ctx context.Context, repo windowReadinessRepo, cost *windowPassCost, selection string,
	visit func([]windowGitHubPull, time.Time) error) (windowReadinessCensus, error) {
	query := `query($owner:String!,$name:String!,$cursor:String){
		repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){
		totalCount pageInfo{hasNextPage endCursor} nodes{` + selection + `}}}rateLimit{cost}}`
	out := windowReadinessCensus{heads: map[int]windowReadinessCensusHead{}}
	cursors := map[string]bool{}
	var cursor *string
	population := -1
	for {
		var data struct {
			Repository *struct {
				Name  string `json:"nameWithOwner"`
				Pulls *struct {
					Total *int `json:"totalCount"`
					Page  *struct {
						Next   *bool  `json:"hasNextPage"`
						Cursor string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []windowGitHubPull `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		started, err := r.query(ctx, repo.windowRepo, query, windowPageVariables{Owner: repo.owner, Name: repo.name, Cursor: cursor}, &data, cost)
		if err != nil {
			return windowReadinessCensus{}, err
		}
		if data.Repository == nil || !strings.EqualFold(data.Repository.Name, repo.gitHubName()) {
			return windowReadinessCensus{}, errors.New("the readiness census did not answer its repository")
		}
		pulls := data.Repository.Pulls
		if pulls == nil || pulls.Page == nil || pulls.Page.Next == nil || pulls.Total == nil || *pulls.Total < 0 ||
			pulls.Nodes == nil || len(pulls.Nodes) > 100 || *pulls.Page.Next && len(pulls.Nodes) == 0 {
			return windowReadinessCensus{}, errors.New("the readiness census did not answer a complete page")
		}
		if population >= 0 && population != *pulls.Total {
			out.countChanged = true
		}
		population = *pulls.Total
		for _, p := range pulls.Nodes {
			_, repeated := out.heads[p.Number]
			if p.Number <= 0 || p.State != "OPEN" || repeated {
				return windowReadinessCensus{}, fmt.Errorf("readiness census: invalid or repeated pull request #%d", p.Number)
			}
			out.heads[p.Number] = repo.censusHead(p)
		}
		if err := visit(pulls.Nodes, started); err != nil {
			return windowReadinessCensus{}, err
		}
		if !*pulls.Page.Next {
			if !out.countChanged && len(out.heads) != population {
				return windowReadinessCensus{}, fmt.Errorf("readiness census: saw %d of %d open pull requests", len(out.heads), population)
			}
			return out, nil
		}
		next := pulls.Page.Cursor
		if next == "" || cursors[next] {
			return windowReadinessCensus{}, errors.New("a readiness census page cursor did not advance")
		}
		cursors[next] = true
		cursor = &next
		out.multiplePages = true
	}
}

type windowReadinessRepo struct {
	windowRepo
	trunk           string
	taskSubjects    map[int]windowReadinessTaskSubject
	staleCensusBase *bool
	repairs         map[int]windowReadinessRepair
	mergedReviews   map[int]*mergewindow.GitHubReadiness
	wakesRepair     bool
	wake            *windowReadinessWake
}

// windowReadinessWake is the repair wake of one census listing. Each subject the listing stores
// that owes the repair a read wakes the repair in the transaction that stores it, unless a subject
// stored before it in the listing already woke the repair, in a transaction that committed, for a
// retry no later than its own. So a listing cut short loses no wake, and subjects that owe their
// retries in the order the listing stores them wake the repair once.
type windowReadinessWake struct {
	mu    sync.Mutex
	woken bool
	at    time.Time
}

// owes reports whether a subject whose retry is at at must wake the repair.
func (w *windowReadinessWake) owes(at time.Time) bool {
	if w == nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.woken || at.Before(w.at)
}

// woke records a committed wake for a retry at at.
func (w *windowReadinessWake) woke(at time.Time) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.woken || at.Before(w.at) {
		w.woken, w.at = true, at
	}
}

type windowReadinessTaskSubject struct {
	head, base           string
	repositoryID, pullID int64
}

func (r *WindowReconcile) readinessRepo(ctx context.Context, repo windowRepo, trunk string, numbers []int) (windowReadinessRepo, error) {
	scope := windowReadinessRepo{windowRepo: repo, trunk: trunk}
	// Resolve the current head before checking the same task ownership as the readiness wake writer.
	rows, err := r.pool.Query(ctx, `
		select h.number, h.head_sha, h.base_ref, coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0)
		from (
			select distinct on (number) number, head_sha, base_ref, state, issue_key, attribution_complete, pull_repository_id, pull_request_id
			from pull_request_heads h where lower(h.repo) = $1 and ($2::integer[] is null or h.number = any($2))
			order by h.number, `+windowReadinessHeadOrder+`
		) h
		join workflow_task_readiness_repositories watched on watched.repo = $1
		left join workflow_task_pull_requests b on b.repo = $1 and b.number = h.number
		join issues i on i.key = coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end)
		where h.state = 'open' and h.head_sha <> '' and h.base_ref <> '' and i.closed_at is null
			and exists (select from workflow_task_slots s where s.issue_key = i.key)`, repo.full, numbers)
	if err != nil {
		return scope, err
	}
	defer rows.Close()
	for rows.Next() {
		var number int
		var subject windowReadinessTaskSubject
		if err := rows.Scan(&number, &subject.head, &subject.base, &subject.repositoryID, &subject.pullID); err != nil {
			return scope, err
		}
		if scope.taskSubjects == nil {
			scope.taskSubjects = make(map[int]windowReadinessTaskSubject)
		}
		scope.taskSubjects[number] = subject
	}
	return scope, rows.Err()
}

func windowReadinessRulesRef(p windowGitHubPull) string {
	if p.StackUnread {
		return ""
	}
	if p.Stack != nil {
		return p.Stack.BaseRef
	}
	return p.BaseRef
}

func (repo windowReadinessRepo) candidate(p windowGitHubPull) bool {
	review, ref := windowReviewDecision(p.ReviewDecision), windowReadinessRulesRef(p)
	if p.State != "OPEN" || p.Draft || p.Mergeable == "CONFLICTING" ||
		(review != "APPROVED" && review != "NONE") || ref == "" {
		return false
	}
	if ref == repo.trunk {
		return true
	}
	// Other policy refs need a full read only for an exact current native task pull.
	task, ok := repo.taskSubjects[p.Number]
	return ok && task.head == p.Head && task.base == p.BaseRef
}

func (repo windowReadinessRepo) readsReviewCheckPolicy(p windowGitHubPull) bool {
	task, ok := repo.taskSubjects[p.Number]
	repositoryID, pullID := p.readinessPullIDs()
	return ok && p.State == "OPEN" && p.Mergeable != "CONFLICTING" &&
		windowReviewDecision(p.ReviewDecision) == "REVIEW_REQUIRED" && windowReadinessRulesRef(p) != "" &&
		task.head == p.Head && task.base == p.BaseRef &&
		repositoryID > 0 && pullID > 0 && task.repositoryID == repositoryID && task.pullID == pullID
}

type windowReadinessSubject struct {
	pull    windowGitHubPull
	started time.Time
}

type windowReadFailure struct{ error }

func (f windowReadFailure) Unwrap() error { return f.error }

func readinessCoverageError(uncovered map[int]error) error {
	if len(uncovered) == 0 {
		return nil
	}
	first := slices.Min(slices.Collect(maps.Keys(uncovered)))
	return fmt.Errorf("%w: %v", errReadinessIncomplete, uncovered[first])
}

func (r *WindowReconcile) queryReadinessBatch(ctx context.Context, repo windowRepo, numbers []int,
	cost *windowPassCost) (map[int]*windowGitHubPull, time.Time, error) {
	vars := windowPullVariables{Owner: repo.owner, Name: repo.name, Numbers: numbers}
	var declared, fields strings.Builder
	for i := range numbers {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		selection := windowReadinessIdentity + windowReadinessSelection +
			` latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReadinessReviewNodes + `}`
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, selection)
	}
	if writes, ok := ctx.Value(readinessWriteContextKey{}).(context.Context); ok {
		ctx = githubapp.WithGraphQLAnswerContext(ctx, writes)
	}
	var data windowDirectRead
	started, err := r.query(ctx, repo, `query($owner:String!,$name:String!`+declared.String()+`){
		repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
	if err != nil {
		return nil, started, err
	}
	if data.Repository == nil || !strings.EqualFold(data.Repository.NameWithOwner, repo.gitHubName()) {
		return nil, started, errors.New("the readiness batch did not answer its repository")
	}
	pulls := make(map[int]*windowGitHubPull, len(numbers))
	for i, number := range numbers {
		alias := "p" + strconv.Itoa(i)
		p := data.Repository.Pulls[alias]
		if p == nil || p.Number != number || p.Refused != "" {
			if failure := data.Repository.failures[alias]; failure != nil {
				cost.leftUnreadError(repo.full, number, "GitHub refused the read of the pull request", windowReadFailure{failure}, "github_readiness_pull")
			}
			continue
		}
		if failure := data.Repository.stackFailures[alias]; failure != nil {
			cost.leftUnreadError(repo.full, number, "GitHub refused the stack of the pull request", windowReadFailure{failure}, "github_readiness_stack")
		}
		pulls[number] = p
	}
	return pulls, started, nil
}

// readReadinessBatch reads and stores the GitHub facts of numbers. The facts keep only rules read
// before their query (githubReadiness), so the caller reads the rules it knows the batch needs
// first (readinessRulesFirst). A candidate whose rules the pass has not read is read again, once
// its rules are read.
func (r *WindowReconcile) readReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int,
	expected map[int]windowReadinessCensusHead, cost *windowPassCost) (map[int]error, error) {
	missing, late, err := r.readReadinessFacts(ctx, repo, numbers, expected, cost)
	if err != nil || len(late) == 0 {
		return missing, err
	}
	again, still, err := r.readReadinessFacts(ctx, repo, late, expected, cost)
	maps.Copy(missing, again)
	for _, n := range still {
		missing[n] = fmt.Errorf("the rules #%d's facts answer could not be read before them", n)
	}
	return missing, err
}

// readinessRulesFirst reads, before a batch of numbers whose pull requests are not known yet, the
// rules their facts most likely keep: the trunk's, and each task pull request's base's.
func (r *WindowReconcile) readinessRulesFirst(ctx context.Context, repo windowReadinessRepo, numbers []int, cost *windowPassCost) {
	if repo.trunk != "" {
		r.readinessRules(ctx, repo, repo.trunk, cost)
	}
	for _, n := range numbers {
		if task, ok := repo.taskSubjects[n]; ok && task.base != "" {
			r.readinessRules(ctx, repo, task.base, cost)
		}
	}
}

// readReadinessFacts reads the facts of numbers in one query and stores them. A candidate whose
// rules the pass has not read yet is left out (late): its rules are read now, after the query, so
// the caller reads its facts again.
func (r *WindowReconcile) readReadinessFacts(ctx context.Context, repo windowReadinessRepo, numbers []int,
	expected map[int]windowReadinessCensusHead, cost *windowPassCost) (map[int]error, []int, error) {
	pulls, started, err := r.queryReadinessBatch(ctx, repo.windowRepo, numbers, cost)
	if err != nil {
		return nil, nil, err
	}
	observations := make([]windowReadinessSubject, 0, len(numbers))
	missing := map[int]error{}
	var late []int
	for _, number := range numbers {
		p := pulls[number]
		if p == nil {
			missing[number] = fmt.Errorf("the batch did not answer #%d", number)
			continue
		}
		if head, ok := expected[number]; ok && (p.State != "OPEN" || head != repo.censusHead(*p)) {
			missing[number] = fmt.Errorf("the batch did not answer the listed pull request, head and target branch of #%d", number)
			continue
		}
		if ref := windowReadinessRulesRef(*p); ref != "" && (repo.candidate(*p) || repo.readsReviewCheckPolicy(*p)) {
			if _, read := cost.readinessRules[windowReadinessRuleKey{repo.full, ref}]; !read {
				r.readinessRules(ctx, repo, ref, cost)
				late = append(late, number)
				continue
			}
		}
		observations = append(observations, windowReadinessSubject{pull: *p, started: started})
	}
	uncovered, err := r.storeReadinessSubjects(ctx, repo, observations, cost)
	maps.Copy(missing, uncovered)
	return missing, late, err
}

func (r *WindowReconcile) storeReadinessSubjects(ctx context.Context, repo windowReadinessRepo, subjects []windowReadinessSubject, cost *windowPassCost) (map[int]error, error) {
	if len(subjects) == 0 {
		return nil, nil
	}
	pulls := make([]windowGitHubPull, 0, len(subjects))
	writes := readinessWriteContext(ctx)
	reviewFences, err := r.readinessReviewFences(writes, repo.full, cost)
	if err != nil {
		return nil, err
	}
	incomplete := map[int]error{}
	for _, subject := range subjects {
		p := subject.pull
		if _, native := repo.taskSubjects[p.Number]; native && p.State != "OPEN" && !repo.canRepairHead(p) {
			incomplete[p.Number] = fmt.Errorf("#%d has no terminal answer for its native pull identity", p.Number)
			continue
		}
		var observation *mergewindow.GitHubReadiness
		var verified map[windowReadinessReviewProof]bool
		var reviewsFailed bool
		if previous := repo.mergedReviews[p.Number]; previous != nil {
			repositoryID, pullID := p.readinessPullIDs()
			if p.State != "MERGED" || p.Head != previous.Head || p.BaseRef != previous.BaseRef ||
				repositoryID != previous.RepositoryID || pullID != previous.PullID {
				incomplete[p.Number] = fmt.Errorf("#%d did not answer the merged review's pull request and head", p.Number)
				continue
			}
			next := *previous
			next.ReadAt = subject.started
			checks, err := r.windowReadinessChecks(ctx, repo.windowRepo, cost, p.ReadinessHead, p.Head, previous.Rules.Required)
			if err != nil {
				cost.leftUnreadError(repo.full, p.Number, "could not read the merged review's head checks", err, "github_readiness_head_checks")
			} else {
				next.HeadChecks = checks
			}
			observation = &next
		} else if p.State == "OPEN" {
			observation = r.githubReadiness(ctx, repo, p, subject.started, cost)
			if observation != nil && (observation.Review == "APPROVED" || observation.Review == "NONE") {
				if err := r.finishWindowReviews(ctx, repo.windowRepo, &p, p.Head, cost); errors.As(err, new(windowReadFailure)) {
					reviewsFailed = true
					cost.leftUnreadError(repo.full, p.Number, "could not read a page of the readiness reviews", err, "github_readiness_reviews")
				}
				if !p.ReviewsUnread {
					classicOff := false
					if rules := observation.Rules; rules != nil && !rules.Reviews.LastPushApproval && slices.ContainsFunc(p.Reviews.Nodes, func(v windowReview) bool {
						return v.State == "APPROVED" && v.Commit != nil && v.Commit.OID != p.Head
					}) {
						classicOff = r.readinessClassicOff(ctx, repo.windowRepo, rules.Ref, cost)
					}
					observation.HeadApprovals, observation.AllApprovalsCurrent = readinessApprovals(p, observation.Rules, classicOff)
					verified = r.readVerifiedReadinessReviews(ctx, repo.windowRepo, p, observation.Review, reviewFences[p.Number].reviewsToVerify(p), cost)
				}
			}
		}
		pulls = append(pulls, p)
		covered, err := r.storeReadinessSubject(ctx, repo, p, subject.started, observation, verified)
		if err != nil {
			return incomplete, err
		}
		if !covered {
			if observation == nil {
				incomplete[p.Number] = fmt.Errorf("#%d has no observation for its head and target base", p.Number)
			} else if p.ReviewsUnread {
				cause := p.Causes[mergewindow.UnreadReviews]
				if reviewsFailed {
					cause = "the read of a page of its reviews failed"
				}
				incomplete[p.Number] = fmt.Errorf("#%d: %s", p.Number, cause)
			} else {
				incomplete[p.Number] = fmt.Errorf("evidence of #%d (review %q, conflict %q, rules %t, head checks %t, merge checks %t)",
					p.Number, observation.Review, observation.Conflict, observation.Rules != nil, observation.HeadChecks != nil, observation.MergeChecks != nil)
			}
		}
	}
	r.markReviewsSeen(ctx, repo.full, pulls)
	return incomplete, nil
}

func (repo windowReadinessRepo) canRepairHead(p windowGitHubPull) bool {
	switch p.State {
	case "OPEN":
		if p.Head == "" || p.BaseRef == "" {
			return false
		}
	case "CLOSED", "MERGED":
	default:
		return false
	}
	if task, native := repo.taskSubjects[p.Number]; native {
		repositoryID, pullID := p.readinessPullIDs()
		return repositoryID > 0 && pullID > 0 && repositoryID == task.repositoryID && pullID == task.pullID
	}
	return true
}

func readinessApprovals(p windowGitHubPull, rules *mergewindow.GitHubReadinessRules, classicOff bool) (count int, allCurrent bool) {
	anyCommit := rules != nil && !rules.Reviews.LastPushApproval && classicOff
	approvals := make(map[string]bool)
	allCurrent = true
	for _, review := range p.Reviews.Nodes {
		if review.State != "APPROVED" {
			continue
		}
		if !review.opinion() || review.Author.Login == "" || review.Commit.OID == "" {
			return 0, false
		}
		if review.Commit.OID != p.Head && !anyCommit {
			allCurrent = false
			continue
		}
		approvals[strings.ToLower(review.Author.Login)] = true
	}
	return len(approvals), allCurrent && len(approvals) > 0
}

func (repo windowReadinessRepo) covered(p windowGitHubPull, o *mergewindow.GitHubReadiness) bool {
	if p.State != "OPEN" {
		return p.State == "CLOSED" || p.State == "MERGED"
	}
	switch p.Mergeable {
	case "MERGEABLE", "CONFLICTING", "UNKNOWN":
	default:
		return false
	}
	if o == nil || o.Review == "" || p.ReviewsUnread {
		return false
	}
	if task, native := repo.taskSubjects[p.Number]; native && (p.Mergeable == "CONFLICTING" || o.Conflict == "CONFLICTING") {
		repositoryID, pullID := p.readinessPullIDs()
		return p.Mergeable == "CONFLICTING" && o.Conflict == "CONFLICTING" &&
			o.Head == task.head && o.BaseRef == task.base && o.Base == p.ReadinessBaseOID &&
			repositoryID > 0 && pullID > 0 && repositoryID == task.repositoryID && pullID == task.pullID &&
			o.RepositoryID == repositoryID && o.PullID == pullID
	}
	if repo.readsReviewCheckPolicy(p) {
		return o.Rules != nil && o.HeadChecks != nil
	}
	if p.Draft || o.Review == "CHANGES_REQUESTED" || o.Review == "REVIEW_REQUIRED" || o.Conflict == "CONFLICTING" {
		return true
	}
	ref := windowReadinessRulesRef(p)
	if o.NonCandidate && ref != "" && repo.trunk != "" && ref != repo.trunk {
		return true
	}
	return readinessCandidateCovered(o)
}

func readinessCandidateCovered(o *mergewindow.GitHubReadiness) bool {
	return o.Rules != nil && o.HeadChecks != nil && (o.MergeabilityPending || o.Conflict == "MERGEABLE" && o.MergeChecks != nil)
}

func (r *WindowReconcile) storeReadinessSubject(ctx context.Context, repo windowReadinessRepo, p windowGitHubPull, started time.Time,
	o *mergewindow.GitHubReadiness, verified map[windowReadinessReviewProof]bool) (bool, error) {
	readCtx := ctx
	ctx = readinessWriteContext(ctx)
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	recent, err := recentReadinessChecks(ctx, tx, repo.full, o)
	if err != nil {
		return false, err
	}
	// The repository's row, held shared until this write commits, orders it with a ruleset wake,
	// which locks the row before the facts rows (writeRulesetWake): a wake that commits first
	// leaves its fence for the read below, and one that commits after drops the rules this write
	// stores, in a facts row this write inserts too, which the wake's update would not see before
	// this write commits. Without the row there is nothing to hold: a wake may be dropping the
	// facts of the repository now, so the write stores nothing and the subject stays uncovered
	// for a later pass, as the census's completion clock needs the row too.
	var repositoryHeld bool
	if err := tx.QueryRow(ctx, `select true from merge_window_repositories where repo = $1 for share`, repo.full).Scan(&repositoryHeld); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, tx.Commit(ctx)
		}
		return false, err
	}
	if o != nil && o.BaseRef != "" && o.Base != "" {
		if _, err := tx.Exec(ctx, `select from workflow_task_readiness_base_tips where repo = $1 and base_ref = $2 for update`,
			repo.full, o.BaseRef); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, windowFactsInsert, repo.full, p.Number, p.Head); err != nil {
		return false, err
	}
	var held *mergewindow.GitHubReadiness
	var fence *windowReadinessFence
	var invalidated, settled *time.Time
	var settlement, view []byte
	var checkVersion, viewVersion *int64
	observed := ""
	if o != nil {
		observed = o.Head
	}
	if err := tx.QueryRow(ctx, `
		select f.github_readiness, f.github_readiness_fence, f.github_readiness_invalidated_at, c.settlement, c.version, e.settlement, e.version,
			(select max(p.recorded_at) + $4::float8 * interval '1 second'
				from merge_window_readiness_policy_fences p where p.repo = f.repo)
		from pull_request_window_facts f left join pull_request_window_checks c
			on c.repo = f.repo and c.number = f.number and c.head_sha = $3 and not c.unread
		left join pull_request_event_window_checks e
			on e.repo = f.repo and e.number = f.number and e.head_sha = $3 and not e.unread and (select serving from ci_lane_serving)
		where f.repo = $1 and f.number = $2 for update of f`,
		repo.full, p.Number, observed, mergewindow.RulesSettle.Seconds()).Scan(&held, &fence, &invalidated, &settlement, &checkVersion, &view, &viewVersion, &settled); err != nil {
		return false, err
	}
	previous := repo.mergedReviews[p.Number]
	if previous != nil {
		if held == nil || held.Rules == nil || held.Head != previous.Head || held.BaseRef != previous.BaseRef ||
			held.RepositoryID != previous.RepositoryID || held.PullID != previous.PullID || !held.ReadAt.Equal(previous.ReadAt) {
			return false, tx.Commit(ctx)
		}
	} else if p.State == "MERGED" && held != nil && held.Rules != nil && held.Head == p.Head && held.BaseRef == p.BaseRef {
		repositoryID, pullID := p.readinessPullIDs()
		if repositoryID > 0 && pullID > 0 && held.RepositoryID == repositoryID && held.PullID == pullID {
			return true, tx.Commit(ctx)
		}
	}
	// A read is as old as its oldest part. A pass reads a branch's rules once and keeps them for each
	// later batch (githubReadiness), so where an invalidation, a ruleset wake among them, came after
	// that rules read, the read answers rules that may have changed: it stores nothing, and the
	// facts stay owed to the readiness repair. A ruleset wake also fences the repository (settled):
	// a read must start after the wake and the settle margin past it, since GitHub's rules endpoint
	// can answer the old rules for a while after it sends the delivery, and a pull request whose
	// facts row did not exist at the wake has no invalidation of its own.
	read := started
	if previous == nil && o != nil && o.Rules != nil && !o.Rules.ReadAt.IsZero() && o.Rules.ReadAt.Before(read) {
		read = o.Rules.ReadAt
	}
	if invalidated != nil && !read.After(*invalidated) || settled != nil && !read.After(*settled) {
		_, native := repo.taskSubjects[p.Number]
		return !native || p.Mergeable != "CONFLICTING", tx.Commit(ctx)
	}
	if held != nil && held.Head != p.Head {
		var holdsCurrentHead bool
		if err := tx.QueryRow(ctx, `
			select coalesce((select h.head_sha = $3 from pull_request_heads h
				where lower(h.repo) = $1 and h.number = $2
				order by `+windowReadinessHeadOrder+` limit 1), false)`,
			repo.full, p.Number, held.Head).Scan(&holdsCurrentHead); err != nil {
			return false, err
		}
		if holdsCurrentHead {
			return false, tx.Commit(ctx)
		}
	}
	// The task readiness keeps the tip of the base branch that this read saw. The facts' base is an
	// older commit where GitHub answered with a test merge there (githubReadiness).
	var baseTip string
	var baseTipAt time.Time
	if o != nil {
		baseTip, baseTipAt = o.Base, o.ReadAt
		if p.ReadinessBase != nil && p.ReadinessBase.Target.OID != "" {
			baseTip = p.ReadinessBase.Target.OID
		}
	}
	newerHeld := held != nil && held.ReadAt.After(started)
	if newerHeld {
		// A newer read stands for this one where both answer the same base, or where the newer
		// one was read at the tip that this read saw, though this one got an older test merge.
		if o == nil || held.Head != o.Head || held.BaseRef != o.BaseRef ||
			held.Base != o.Base && (held.BaseBehindRead || held.Base != baseTip) {
			return false, tx.Commit(ctx)
		}
		o = held
	}
	checkHead := ""
	if o != nil && o.HeadChecks != nil {
		checkHead = o.Head
	}
	if o != nil {
		if fence == nil && len(recent) > 0 {
			fence = &windowReadinessFence{Head: o.Head}
		}
		if fence != nil {
			if !newerHeld && p.State == "OPEN" {
				fence.apply(o, p, verified)
			}
			fence.applyChecks(o, recent)
		}
		if !readinessChecksNotBehind(o.HeadChecks, o.Rules, settlement, view) {
			o.HeadChecks = nil
		}
	}
	covered := repo.covered(p, o)
	if newerHeld {
		covered = (fence == nil || !fence.Incomplete && (!fence.Retry || o.MergeabilityPending && !o.NonCandidate)) &&
			o.Review != "" && (o.NonCandidate || readinessCandidateCovered(o))
	}
	// A read after an invalidation that left the pull request uncovered owes another read, whether
	// it kept no rules, as where the rules read failed, or kept them and not all else, as where the
	// check rollup answered another commit: the repair reads it again (Retry) with no event to come,
	// each time in a row later than the time before (windowReadinessRetryBackoff), until a read covers it.
	owed := invalidated != nil || settled != nil
	pending := covered && o != nil && o.MergeabilityPending && !o.NonCandidate
	repair, repairing := repo.repairs[p.Number]
	if fence == nil && (!covered || pending) {
		fence = &windowReadinessFence{Head: p.Head}
	}
	if fence != nil {
		interrupted := !covered && !newerHeld && p.State == "OPEN" && errors.Is(context.Cause(readCtx), errReadinessRepairBudget)
		wantsRetry := !covered && (interrupted || owed || o != nil && o.Rules != nil && len(fence.Statuses) > 0)
		fence.Retry = wantsRetry || !newerHeld && pending || newerHeld && fence.Retry
		fence.Incomplete = !covered || newerHeld && fence.Incomplete
		covered = !fence.Incomplete && (pending || !fence.Retry)
		wait := windowReadinessRetryBackoff
		if pending {
			wait = windowConflictRetry
			if held == nil || held.Base != o.Base || !held.MergeabilityPending {
				fence.Retries = 0
			}
		}
		switch {
		case newerHeld:
		case fence.Retry && !interrupted:
			var stored time.Time
			if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&stored); err != nil {
				return false, err
			}
			fence.Retries++
			fence.RetryFrom = stored.Truncate(time.Microsecond)
			fence.RetryAt = stored.Add(wait.Ceiling(fence.Retries)).Truncate(time.Microsecond)
			r.heardReadinessAsked(p.Number, stored)
		case fence.Retry:
			fence.RetryFrom, fence.RetryAt = time.Time{}, time.Time{}
		default:
			fence.Retries, fence.RetryFrom, fence.RetryAt = 0, time.Time{}, time.Time{}
		}
		if repairing && !covered && !interrupted && !newerHeld && p.State == "OPEN" &&
			(fence.HeadRepairAt == nil || started.After(*fence.HeadRepairAt)) {
			fence.HeadRepairAt, fence.HeadRepairHead, fence.HeadRepairBaseRef = &started, p.Head, p.BaseRef
			fence.HeadRepairBaseSHA, fence.HeadRepairSent, fence.HeadRepairHeldAt = nil, false, nil
			if repair.baseRef == p.BaseRef {
				fence.HeadRepairBaseSHA = &repair.baseSHA
			}
		}
		if (covered || interrupted) && fence.HeadRepairAt != nil && !fence.HeadRepairAt.After(started) {
			fence.HeadRepairAt, fence.HeadRepairHead, fence.HeadRepairBaseRef = nil, "", ""
			fence.HeadRepairBaseSHA, fence.HeadRepairSent, fence.HeadRepairHeldAt = nil, false, nil
		}
	}
	if p.State == "OPEN" && o != nil && o.BaseRef != "" && baseTip != "" {
		moved, believed, err := recordWindowTaskBase(ctx, tx, repo.full, o.BaseRef, baseTip, baseTipAt)
		if err != nil {
			return false, err
		}
		if !believed {
			if repo.staleCensusBase != nil {
				*repo.staleCensusBase = true
				return true, tx.Commit(ctx)
			}
			if err := recordWindowReadinessRefusal(ctx, tx, repo.full, p.Number, started, repair, repairing); err != nil {
				return false, err
			}
			return true, tx.Commit(ctx)
		}
		if moved {
			if err := oweWindowTaskReadiness(ctx, tx, repo.full, 0, o.BaseRef); err != nil {
				return false, err
			}
		}
	}
	var draft *bool
	if p.State == "OPEN" {
		draft = &p.Draft
	}
	if fence != nil {
		fence.RefusedAt, fence.RefusedHead, fence.RefusedBase, fence.RefusedQuick = nil, "", "", 0
	}
	var checksUnchanged bool
	err = tx.QueryRow(ctx, `
		with checks as materialized (
			select $3 = '' or $4::bigint is not distinct from (
				select version from pull_request_window_checks
				where repo = $1 and number = $2 and head_sha = $3 and not unread) and $7::bigint is not distinct from (
				select version from pull_request_event_window_checks
				where repo = $1 and number = $2 and head_sha = $3 and not unread and (select serving from ci_lane_serving)) as unchanged
		), written as (
			update pull_request_window_facts f set github_readiness = `+windowReadinessOwedObservation+`, github_readiness_fence = $6,
				draft = coalesce(f.draft, case when f.head_sha = $8 then $9::boolean end)
			from checks where f.repo = $1 and f.number = $2 and checks.unchanged
				and (f.github_readiness is distinct from `+windowReadinessOwedObservation+` or f.github_readiness_fence is distinct from $6
					or f.draft is null and f.head_sha = $8 and $9::boolean is not null)
		)
		select unchanged from checks`, repo.full, p.Number, checkHead, checkVersion, o, fence, viewVersion, p.Head, draft).Scan(&checksUnchanged)
	if err != nil {
		return false, err
	}
	if !checksUnchanged {
		return false, tx.Commit(ctx)
	}
	if repo.wakesRepair && fence != nil && fence.Retry && repo.wake.owes(fence.RetryAt) {
		if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, MergeWindowRefreshChannel); err != nil {
			return false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return false, err
		}
		repo.wake.woke(fence.RetryAt)
		return covered, nil
	}
	return covered, tx.Commit(ctx)
}
