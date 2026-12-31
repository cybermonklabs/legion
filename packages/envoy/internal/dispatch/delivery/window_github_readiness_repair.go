package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const windowReadinessRepairLease = "merge-window-github-readiness-repair"

const windowReadinessLandingMembers = `select (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = $1 and st.ended_at is null and st.verdict in ('passed', 'lands')`

type windowReadinessRepair struct {
	number  int
	landing bool
	trunk   string
}

// windowReadinessDue selects the facts rows of repository $1 the readiness repair owes a read at $2:
// the open pull requests whose facts an invalidation or a ruleset wake made unread, those whose read
// stayed uncovered or got no conflict result and whose asked time (retry_at) has come, those that wait
// for no review and whose read is behind the default branch, and the landing members whose read left
// their conflict unknown.
const windowReadinessDue = `with landing as (` + windowReadinessLandingMembers + `)
	select f.number, l.number is not null as landing, coalesce(w.default_branch, '') from pull_request_window_facts f
	join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
	left join merge_window_repositories w on w.repo = f.repo
	left join landing l on l.number = f.number and l.head = h.head_sha
	where f.repo = $1 and (
		f.github_readiness_invalidated_at >= coalesce((f.github_readiness->>'read_at')::timestamptz, '-infinity')
		or (select max(p.recorded_at) from merge_window_readiness_policy_fences p where p.repo = f.repo)
			>= coalesce((f.github_readiness->>'read_at')::timestamptz, '-infinity')
		or f.github_readiness_fence->>'retry' = 'true'
			and coalesce((f.github_readiness_fence->>'retry_at')::timestamptz, '-infinity') <= $2
		or l.number is not null and h.base_ref = w.default_branch and (
			f.github_readiness->>'base' is distinct from w.base_sha
			or f.github_readiness->>'conflict' = 'UNKNOWN')
		or h.base_ref = w.default_branch and f.draft is not true
			and f.github_readiness->>'review' in ('APPROVED', 'NONE')
			and f.github_readiness->>'base' is distinct from w.base_sha)`

func (r *WindowReconcile) splitReadinessWake(ctx context.Context, leases duty.Leases, wake <-chan struct{}) <-chan struct{} {
	ordinary, readiness := make(chan struct{}, 1), make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-wake:
				if !ok {
					return
				}
				select {
				case ordinary <- struct{}{}:
				default:
				}
				select {
				case readiness <- struct{}{}:
				default:
				}
			}
		}
	}()
	go duty.RunWoken(ctx, duty.WokenLoop{Wake: readiness, MinGap: windowWakeGap, Clock: r.clock, Hooks: r.readinessLoopHooks(),
		Pass: func(ctx context.Context) time.Time {
			var next time.Time
			served := duty.Exclusive(ctx, r.logger, leases, windowReadinessRepairLease, time.Time{}, 0, func(ctx context.Context) {
				var err error
				next, err = r.refreshGitHubReadiness(ctx)
				if err != nil && ctx.Err() == nil {
					r.logger.Error("dispatch: merge window readiness repair", "error", err)
				}
			})
			if !served {
				return r.clock.Now().Add(windowWakeGap)
			}
			return next
		},
	})
	return ordinary
}

// refreshGitHubReadiness reads again the GitHub facts each repository owes, and answers when to run
// again: soon where more stays owed than one run reads, or a landing member's read did not cover
// it; at the end of the settle margin of a ruleset wake (mergewindow.RulesSettle) where one waits
// for it, since no read stores facts until then (storeReadinessSubject); at the earliest time a pull
// request asked for (Retry) whose read stayed uncovered after an invalidation or got no conflict
// result, whose facts stay owed with no wake to come, later after each such read in a row
// (windowReadinessRetry, windowConflictRetry);
// windowReadinessRetryAfter after a run that failed, or whose read of facts it owes stored nothing;
// and never (zero) where nothing is owed.
func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) (time.Time, error) {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	cost := windowPassCost{lane: githubapp.GraphQLTargeted, queryShare: windowReadinessEventShare}
	var errs []error
	more := false
	var settleAt time.Time
	for _, full := range r.readiness {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var wait float64
		if err := r.pool.QueryRow(ctx, `select coalesce(extract(epoch from
			max(recorded_at) + $2::float8 * interval '1 second' - clock_timestamp()), 0)::float8
			from merge_window_readiness_policy_fences where repo = $1`, full, mergewindow.RulesSettle.Seconds()).Scan(&wait); err != nil {
			errs = append(errs, err)
			continue
		}
		if wait > 0 {
			settleAt = earlierOf(settleAt, r.clock.Now().Add(time.Duration(wait*float64(time.Second))))
			continue
		}
		// One time judges which facts are due and which asked time is later (readinessRetryAt), so
		// a time that falls while the run reads is not due at the selection and is asked for.
		now := r.clock.Now()
		rows, err := r.pool.Query(ctx, windowReadinessDue+`
			order by landing desc, (f.github_readiness->>'read_at')::timestamptz nulls first, f.number limit $3`, full, now, windowRepairReads+1)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessRepair, error) {
			var p windowReadinessRepair
			err := row.Scan(&p.number, &p.landing, &p.trunk)
			return p, err
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		n := min(len(due), windowRepairReads)
		if n == 0 {
			if err := r.readinessRetryAt(ctx, full, now, &settleAt); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		var numbers [windowRepairReads]int
		for i, p := range due[:n] {
			numbers[i] = p.number
		}
		scope, err := r.readinessRepo(ctx, repo, due[0].trunk, numbers[:n])
		if err != nil {
			errs = append(errs, err)
			continue
		}
		r.readinessRulesFirst(cost.requests.Observe(ctx, repo.full), scope, numbers[:n], &cost)
		for start := 0; start < n; start += windowReadinessCheckBatch {
			end := min(n, start+windowReadinessCheckBatch)
			uncovered, err := r.readReadinessBatch(cost.requests.Observe(ctx, repo.full), scope, numbers[start:end], nil, &cost)
			if err == nil {
				err = readinessCoverageError(uncovered)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", full, err))
				if errors.Is(err, errReadinessIncomplete) {
					more = more || due[start].landing
					continue
				}
				break
			}
			more = more || due[start].landing
		}
		more = more || len(due) > n
		if err := r.readinessRetryAt(ctx, full, now, &settleAt); err != nil {
			errs = append(errs, err)
		}
		// A read that stored nothing, as where GitHub's batch did not answer the pull request or a
		// check landed during the read, leaves its facts due with no later asked time.
		var owed bool
		if err := r.pool.QueryRow(ctx, `select exists (`+windowReadinessDue+`)`, full, now).Scan(&owed); err != nil {
			errs = append(errs, err)
		} else if owed {
			settleAt = earlierOf(settleAt, r.clock.Now().Add(windowReadinessRetryAfter))
		}
	}
	r.logUnread(&cost)
	if more {
		settleAt = earlierOf(settleAt, r.clock.Now().Add(windowWakeGap))
	}
	if slices.ContainsFunc(errs, func(err error) bool { return !errors.Is(err, errReadinessIncomplete) }) {
		settleAt = earlierOf(settleAt, r.clock.Now().Add(windowReadinessRetryAfter))
	}
	return settleAt, errors.Join(errs...)
}

// readinessRetryAt moves settleAt to the earliest time after since, the time the run selected the
// facts it owes by, that an open pull request of full whose read stayed uncovered after an
// invalidation, or got no conflict result, asked to be read again (windowReadinessFence.RetryAt). A
// time not after since was due at the selection: the run read that pull request, or it stays due
// (windowReadinessRetryAfter, windowWakeGap).
func (r *WindowReconcile) readinessRetryAt(ctx context.Context, full string, since time.Time, settleAt *time.Time) error {
	var at *time.Time
	if err := r.pool.QueryRow(ctx, `select min((f.github_readiness_fence->>'retry_at')::timestamptz)
		from pull_request_window_facts f
		join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
		where f.repo = $1 and f.github_readiness_fence->>'retry' = 'true'
			and (f.github_readiness_fence->>'retry_at')::timestamptz > $2`, full, since).Scan(&at); err != nil {
		return err
	}
	if at != nil {
		*settleAt = earlierOf(*settleAt, *at)
	}
	return nil
}

// windowReadinessRetry is how long the readiness repair waits to read again facts whose read stayed
// uncovered after an invalidation, by the count of such reads in a row: a pull request no read
// covers, as one whose head has more check contexts than a read takes, is read less often each
// time, at least once an hour.
var windowReadinessRetry = retry.Backoff{Base: time.Minute, Cap: time.Hour}

var windowConflictRetry = retry.Backoff{Base: 5 * time.Second, Cap: windowReadinessSweepInterval}

// windowReadinessRetryAfter is how long the readiness repair waits to run again after a run that
// failed, as where a query failed, or whose read of facts it owes stored nothing, as where GitHub's
// batch did not answer the pull request or a check landed during the read.
const windowReadinessRetryAfter = time.Minute
