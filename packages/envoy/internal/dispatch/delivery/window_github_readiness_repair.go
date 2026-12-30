package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	windowReadinessRepairLease    = "merge-window-github-readiness-repair"
	windowReadinessRepairInterval = time.Minute
	windowReadinessRepairReads    = 40
)

const windowReadinessLandingMembers = `select (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = $1 and st.ended_at is null and st.verdict in ('passed', 'lands')`

const (
	windowReadinessWaits = `array[1, 2, 4, 8, 15]`

	windowReadinessWaitEnded = `coalesce(greatest(f.github_readiness_invalidated_at, case when l.number is not null then w.base_moved_at end)
		>= f.readiness_retry_at - interval '1 minute' * (` + windowReadinessWaits + `)[f.readiness_retries], false)`

	windowReadinessOwed = `with ` + windowReadinessNamed + `, landing as (` + windowReadinessLandingMembers + `), owed as (
		select f.number, l.number is not null as landing, coalesce(w.default_branch, '') as trunk,
			(f.github_readiness->>'read_at')::timestamptz as read_at,
			case when ` + windowReadinessWaitEnded + ` then interval '0'
				else coalesce(f.readiness_retry_at - clock_timestamp(), interval '0') end as wait
		from pull_request_window_facts f
		join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
		left join merge_window_repositories w on w.repo = f.repo
		left join landing l on l.number = f.number and l.head = h.head_sha
		where f.repo = $1 and (l.number is not null or exists (select from named where named.number = f.number)) and (
			f.github_readiness is null
			or f.github_readiness_invalidated_at >= coalesce((f.github_readiness->>'read_at')::timestamptz, '-infinity')
			or f.github_readiness_fence->>'retry' = 'true'
			or l.number is not null and h.base_ref = w.default_branch and (
				f.github_readiness->>'base' is distinct from w.base_sha
				or f.github_readiness->>'conflict' = 'UNKNOWN')))`
)

func (r *WindowReconcile) splitReadinessWake(ctx context.Context, leases duty.Leases, wake <-chan struct{}, period time.Duration) <-chan struct{} {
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
	var edge time.Time
	go duty.RunWoken(ctx, duty.WokenLoop{Wake: readiness, MinGap: windowWakeGap, Clock: r.clock,
		Pass: func(ctx context.Context) time.Time {
			now := r.clock.Now()
			if now.Before(edge) {
				return edge
			}
			wait, owed, err := r.readinessRepairWait(ctx)
			switch {
			case err != nil:
				if ctx.Err() == nil {
					r.logger.Error("dispatch: merge window readiness repair: read what is owed", "error", err)
				}
			case !owed:
				return now.Add(period)
			case wait > 0:
				return now.Add(wait)
			default:
				duty.Exclusive(ctx, r.logger, leases, windowReadinessRepairLease, now, period, func(ctx context.Context) {
					if err := r.refreshGitHubReadiness(ctx); err != nil && ctx.Err() == nil {
						r.logger.Error("dispatch: merge window readiness repair", "error", err)
					}
				})
			}
			edge = now.Truncate(period).Add(period)
			return edge
		},
	})
	return ordinary
}

func (r *WindowReconcile) readinessRepairWait(ctx context.Context) (wait time.Duration, owed bool, err error) {
	for _, full := range r.readiness {
		var next *time.Duration
		if err := r.pool.QueryRow(ctx, windowReadinessOwed+` select min(wait) from owed`, full).Scan(&next); err != nil {
			return 0, false, err
		}
		if next != nil && (!owed || *next < wait) {
			wait, owed = *next, true
		}
	}
	return wait, owed, nil
}

func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) error {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	cost := windowPassCost{lane: githubapp.GraphQLTargeted, queryShare: windowReadinessEventShare}
	var errs []error
	for _, full := range r.readiness {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rows, err := r.pool.Query(ctx, windowReadinessOwed+`
			select number, trunk from owed where wait <= interval '0'
			order by landing desc, read_at nulls first, number limit $2`, full, windowReadinessRepairReads)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var trunk string
		due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (int, error) {
			var number int
			err := row.Scan(&number, &trunk)
			return number, err
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(due) == 0 {
			continue
		}
		scope, err := r.readinessRepo(ctx, repo, trunk)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for numbers := range slices.Chunk(due, windowReadinessCheckBatch) {
			uncovered, err := r.readReadinessBatch(cost.requests.Observe(ctx, repo.full), scope, numbers, &cost)
			if err == nil {
				err = readinessCoverageError(uncovered)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", full, err))
				if !errors.Is(err, errReadinessIncomplete) {
					break
				}
			}
		}
	}
	r.logUnread(&cost)
	return errors.Join(errs...)
}

func (r *WindowReconcile) recordReadinessWaits(ctx context.Context, repo string, numbers []int, uncovered map[int]error, started time.Time) error {
	_, err := r.pool.Exec(ctx, `with landing as (`+windowReadinessLandingMembers+`), read as (
			select f.number, case when (f.number = any($3)) is not true then 0
				when `+windowReadinessWaitEnded+` then 1
				else least(f.readiness_retries + 1, cardinality(`+windowReadinessWaits+`)) end as retries
			from pull_request_window_facts f
			left join merge_window_repositories w on w.repo = f.repo
			left join landing l on l.number = f.number
			where f.repo = $1 and f.number = any($2)
			order by f.number for no key update of f
		)
		update pull_request_window_facts f set readiness_retries = read.retries,
			readiness_retry_at = $4::timestamptz + interval '1 minute' * (`+windowReadinessWaits+`)[read.retries]
		from read where f.repo = $1 and f.number = read.number and (read.retries > 0 or f.readiness_retries > 0)`,
		repo, numbers, slices.Collect(maps.Keys(uncovered)), started)
	return err
}
