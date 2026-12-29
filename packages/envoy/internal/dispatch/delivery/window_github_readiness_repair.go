package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const windowReadinessRepairLease = "merge-window-github-readiness-repair"

const windowReadinessDue = `with heads as (
	select distinct on (lower(h.repo), h.number) lower(h.repo) as repo, h.number,
		h.state, h.head_sha, h.base_ref, greatest(h.checked_at, h.event_at) as head_at
	from pull_request_heads h where lower(h.repo) = any($1)
	order by lower(h.repo), h.number, h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C"
), landing as (
	select distinct st.repo, (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = any($1) and st.ended_at is null and st.verdict in ('passed', 'lands')
), observations as (
	select h.*, coalesce(w.default_branch, '') as trunk, w.github_readiness_empty_at as empty_at,
		coalesce(h.head_at, w.github_readiness_complete_at, w.read_at, '-infinity') as known_at,
		w.base_moved_at, w.base_sha as trunk_sha, f.github_readiness as evidence, f.github_readiness_invalidated_at as invalidated_at,
		(f.github_readiness->>'read_at')::timestamptz as read_at,
		f.github_readiness_fence->>'retry' = 'true' as retry,
		f.github_readiness_fence->>'incomplete' = 'true' as incomplete,
		workflow_task_readiness_base_tip(h.base_ref, tip.sha, tip.observed_at,
			w.default_branch, w.base_sha, greatest(w.read_at, w.base_moved_at)) as base_sha,
		l.number is not null as landing
	from heads h
	left join pull_request_window_facts f on f.repo = h.repo and f.number = h.number
	left join merge_window_repositories w on w.repo = h.repo
	left join workflow_task_readiness_base_tips tip on tip.repo = h.repo and tip.base_ref = h.base_ref
	left join landing l on l.repo = h.repo and l.number = h.number and l.head = h.head_sha
	where h.state = 'open' and h.head_sha <> '' and h.base_ref <> ''
), due as (
	select *, least(
		case when invalidated_at >= coalesce(read_at, '-infinity') then invalidated_at end,
		case when retry then '-infinity'::timestamptz end,
		case when landing and base_ref = trunk and
			(evidence->>'base' is distinct from trunk_sha or evidence->>'conflict' = 'UNKNOWN')
			then '-infinity'::timestamptz end,
		case when read_at is null then known_at + $2::interval end,
		case when read_at is not null and
			(evidence->>'head' is distinct from head_sha or evidence->>'base_ref' is distinct from base_ref)
			then greatest(read_at, known_at) + $2::interval end,
		case when nullif(evidence->>'base', '') is null
			or nullif(evidence->>'review', '') is null or incomplete
			or (evidence->>'mergeability_pending' = 'true' and evidence->>'non_candidate' is distinct from 'true')
			then coalesce(read_at, known_at) + $2::interval end,
		case when read_at is not null and base_sha is not null and evidence->>'base' is distinct from base_sha
			then coalesce(greatest(read_at, case when base_ref = trunk then base_moved_at end), head_at, '-infinity') + $2::interval end,
		case when empty_at > coalesce(read_at, '-infinity') then empty_at + $2::interval end,
		case when read_at < invalidated_at + $2::interval then invalidated_at + $2::interval end
	) as due_at from observations
) `

type windowReadinessRepair struct {
	number int
	trunk  string
}

func (r *WindowReconcile) splitReadinessWake(ctx context.Context, leases duty.Leases, wake <-chan struct{}) <-chan struct{} {
	var ordinary, readiness chan struct{}
	if wake != nil {
		ordinary, readiness = make(chan struct{}, 1), make(chan struct{}, 1)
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
	}
	go duty.RunWoken(ctx, duty.WokenLoop{Wake: readiness, MinGap: windowWakeGap, Clock: r.clock, Idle: r.waitingReadiness,
		Pass: func(ctx context.Context) time.Time {
			var more, failed bool
			var next time.Time
			served := duty.Exclusive(ctx, r.logger, leases, windowReadinessRepairLease, time.Time{}, 0, func(ctx context.Context) {
				var err error
				more, err = r.refreshGitHubReadiness(ctx)
				if err != nil && ctx.Err() == nil {
					failed = true
					r.logger.Error("dispatch: merge window readiness repair", "error", err)
				}
				next, err = r.nextPendingGitHubReadiness(ctx)
				if err != nil && ctx.Err() == nil {
					r.logger.Error("dispatch: read the next readiness repair deadline", "error", err)
					failed = true
				}
			})
			if failed {
				if retry := r.clock.Now().Add(windowReadinessRetry); next.IsZero() || next.Before(retry) {
					return retry
				}
				return next
			}
			if more || !served {
				return r.clock.Now().Add(windowWakeGap)
			}
			return next
		},
	})
	return ordinary
}

func (r *WindowReconcile) nextPendingGitHubReadiness(ctx context.Context) (time.Time, error) {
	var seconds *float64
	err := r.pool.QueryRow(ctx, windowReadinessDue+`
		select extract(epoch from min(greatest(due_at, statement_timestamp())) - statement_timestamp())::float8
		from due where due_at is not null having count(*) > 0`, r.readiness, windowReadinessRetry).Scan(&seconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil || seconds == nil {
		return time.Time{}, err
	}
	return r.clock.Now().Add(max(time.Duration(*seconds*float64(time.Second)), windowWakeGap)), nil
}

func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) (bool, error) {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	cost := windowPassCost{lane: githubapp.GraphQLTargeted, queryShare: windowReadinessEventShare}
	var errs []error
	more := false
	for _, full := range r.readiness {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rows, err := r.pool.Query(ctx, windowReadinessDue+`
			select number, trunk from due where due_at <= statement_timestamp()
			order by landing desc, read_at nulls first, number limit $3`,
			[]string{full}, windowReadinessRetry, windowRepairReads+1)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessRepair, error) {
			var p windowReadinessRepair
			err := row.Scan(&p.number, &p.trunk)
			return p, err
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		n := min(len(due), windowRepairReads)
		if n == 0 {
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
		for start := 0; start < n; start += windowReadinessCheckBatch {
			end := min(n, start+windowReadinessCheckBatch)
			uncovered, err := r.readReadinessBatch(cost.requests.Observe(ctx, repo.full), scope, numbers[start:end], nil, &cost)
			if err == nil {
				err = readinessCoverageError(uncovered)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", full, err))
				if errors.Is(err, errReadinessIncomplete) {
					continue
				}
				break
			}
		}
		more = more || len(due) > n
	}
	r.logUnread(&cost)
	return more, errors.Join(errs...)
}
