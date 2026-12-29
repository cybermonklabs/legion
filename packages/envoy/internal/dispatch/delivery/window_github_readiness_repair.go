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

const windowReadinessDue = `with open_pulls as (
	select distinct lower(repo) as repo, number from pull_request_heads
	where state = 'open' and lower(repo) = any($1)
), heads as (
	select distinct on (o.repo, o.number) o.repo, o.number,
		h.state, h.head_sha, h.base_ref, greatest(h.checked_at, h.event_at) as head_at
	from open_pulls o join pull_request_heads h on lower(h.repo) = o.repo and h.number = o.number
	order by o.repo, o.number, h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C"
), landing as (
	select distinct st.repo, (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = any($1) and st.ended_at is null and st.verdict in ('passed', 'lands')
), observations as (
	select h.*, coalesce(w.default_branch, '') as trunk, w.github_readiness_empty_at as empty_at,
		coalesce(h.head_at, w.github_readiness_complete_at, w.read_at, '-infinity') as known_at,
		w.base_sha as trunk_sha, w.base_moved_at, f.github_readiness as evidence, f.github_readiness_invalidated_at as invalidated_at,
		(f.github_readiness->>'read_at')::timestamptz as read_at,
		f.github_readiness_fence->>'retry' = 'true' as retry,
		f.github_readiness_fence->>'incomplete' = 'true' as incomplete,
		(f.github_readiness_fence->>'head_repair_at')::timestamptz as head_repair_at,
		workflow_task_readiness_base_tip(h.base_ref, tip.sha, tip.observed_at,
			w.default_branch, w.base_sha, greatest(w.read_at, w.base_moved_at)) as base_sha,
		l.number is not null as landing
	from heads h
	left join pull_request_window_facts f on f.repo = h.repo and f.number = h.number
	left join merge_window_repositories w on w.repo = h.repo
	left join workflow_task_readiness_base_tips tip on tip.repo = h.repo and tip.base_ref = h.base_ref
	left join landing l on l.repo = h.repo and l.number = h.number and l.head = h.head_sha
	where h.state = 'open' and h.head_sha <> '' and h.base_ref <> ''
), stale_trunk_observations as (
	select distinct repo, read_at, evidence->>'base' as observed_base
	from observations
	where base_ref = trunk and read_at <= base_moved_at
		and evidence->>'base' is distinct from base_sha
), first_pushes as (
	select s.repo as pushed_repo, s.read_at as observed_at, s.observed_base, min(e.recorded_at) as first_push_at
	from stale_trunk_observations s
	join merge_window_events e on e.repo = s.repo and e.source = 'github' and e.kind = 'main_push' and e.number = 0
		and e.recorded_at > s.read_at and e.head <> '' and e.head is distinct from s.observed_base
		and e.event_at >= date_trunc('second', s.read_at)
	group by s.repo, s.read_at, s.observed_base
), candidates as (
	select o.*, least(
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
		case when read_at is not null and evidence->>'base' is distinct from base_sha
			then coalesce(p.first_push_at, read_at) + $2::interval end,
		case when empty_at > coalesce(read_at, '-infinity') then empty_at + $2::interval end,
		case when read_at < invalidated_at + $2::interval then invalidated_at + $2::interval end
	) as due_at from observations o left join first_pushes p on o.base_ref = o.trunk
		and p.pushed_repo = o.repo and p.observed_at = o.read_at
		and p.observed_base is not distinct from o.evidence->>'base'
), due as (
	select number, trunk, head_sha, base_ref, landing, read_at, head_repair_at,
		coalesce(evidence->>'non_candidate' = 'true' and evidence->>'head' = head_sha
			and evidence->>'base_ref' = base_ref and evidence->>'base' is distinct from base_sha, false) as light,
		greatest(due_at, case when head_repair_at >= greatest(head_at, invalidated_at, '-infinity')
			then head_repair_at + $2::interval end) as due_at
	from candidates where due_at is not null
) `

type windowReadinessRepair struct {
	number        int
	trunk         string
	head, baseRef string
	light         bool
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
			select number, trunk, head_sha, base_ref, light from due where due_at <= statement_timestamp()
			order by landing desc, head_repair_at nulls first, read_at nulls first, number limit $3`,
			[]string{full}, windowReadinessRetry, windowRepairReads+1)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessRepair, error) {
			var p windowReadinessRepair
			err := row.Scan(&p.number, &p.trunk, &p.head, &p.baseRef, &p.light)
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
		scope.repairHeads = make(map[int]windowReadinessRepair, n)
		for _, head := range due[:n] {
			scope.repairHeads[head.number] = head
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

func (r *WindowReconcile) reserveReadinessHeadRepair(ctx context.Context, repo string, held windowReadinessRepair, started time.Time) error {
	_, err := duty.ExecFenced(ctx, r.pool, `
		insert into pull_request_window_facts as f (repo, number, head_sha, github_readiness_fence)
		values ($1, $2, $3, jsonb_build_object('head_repair_at', $4::timestamptz))
		on conflict (repo, number) do update
		set github_readiness_fence = coalesce(f.github_readiness_fence, '{}') || excluded.github_readiness_fence
		where coalesce((f.github_readiness_fence->>'head_repair_at')::timestamptz, '-infinity') < $4`,
		repo, held.number, held.head, started)
	return err
}

func (r *WindowReconcile) repairReadinessHead(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	read, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, nil,
		repo.gitHubName(), p.Number, started, headReadMode{ownPullRequest: true})
	if err != nil || !read.answered {
		return false, errors.Join(err, read.refusal)
	}
	var current bool
	err = r.pool.QueryRow(ctx, `
		select coalesce((select upper(state) = $3
			and (state <> 'open' or head_sha = $4 and base_ref = $5)
			from pull_request_heads where lower(repo) = $1 and number = $2
			order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1), false)`,
		repo.full, p.Number, p.State, p.Head, p.BaseRef).Scan(&current)
	if current {
		cost.headsRepaired++
	}
	return current, err
}
