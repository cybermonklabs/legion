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

const windowReadinessLandingMembers = `select (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = $1 and st.ended_at is null and st.verdict in ('passed', 'lands')`

type windowReadinessRepair struct {
	number  int
	landing bool
	trunk   string
}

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
			var more bool
			served := duty.Exclusive(ctx, r.logger, leases, windowReadinessRepairLease, time.Time{}, 0, func(ctx context.Context) {
				var err error
				more, err = r.refreshGitHubReadiness(ctx)
				if err != nil && ctx.Err() == nil {
					r.logger.Error("dispatch: merge window readiness repair", "error", err)
				}
			})
			if more || !served {
				return r.clock.Now().Add(windowWakeGap)
			}
			return time.Time{}
		},
	})
	return ordinary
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
		rows, err := r.pool.Query(ctx, `with landing as (`+windowReadinessLandingMembers+`)
			select f.number, l.number is not null as landing, coalesce(w.default_branch, '') from pull_request_window_facts f
			join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			left join merge_window_repositories w on w.repo = f.repo
			left join landing l on l.number = f.number and l.head = h.head_sha
			where f.repo = $1 and (
				f.github_readiness_invalidated_at >= coalesce((f.github_readiness->>'read_at')::timestamptz, '-infinity')
				or f.github_readiness_fence->>'retry' = 'true'
				or l.number is not null and h.base_ref = w.default_branch and (
					f.github_readiness->>'base' is distinct from w.base_sha
					or f.github_readiness->>'conflict' = 'UNKNOWN'))
			order by landing desc, (f.github_readiness->>'read_at')::timestamptz nulls first, f.number limit $2`, full, windowRepairReads+1)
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
					more = more || due[start].landing
					continue
				}
				break
			}
			more = more || due[start].landing
		}
		more = more || len(due) > n
	}
	r.logUnread(&cost)
	return more, errors.Join(errs...)
}

func (r *WindowReconcile) readMergedReviewChecks(ctx context.Context, repo windowRepo, cost *windowPassCost) error {
	rows, err := r.pool.Query(ctx, `
		select f.number, f.github_readiness
		from pull_request_window_facts f
		join workflow_task_readiness_repositories watched on watched.repo = f.repo
		cross join lateral (
			select state, head_sha, base_ref, issue_key, attribution_complete, pull_repository_id, pull_request_id
			from pull_request_heads where lower(repo) = f.repo and number = f.number
			order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1
		) h
		left join workflow_task_pull_requests b on b.repo = f.repo and b.number = f.number
		where f.repo = $1 and h.state = 'merged'
		  and f.github_readiness->>'head' = h.head_sha and f.github_readiness->>'base_ref' = h.base_ref
		  and h.pull_repository_id > 0 and h.pull_request_id > 0
		  and f.github_readiness->>'repository_id' = h.pull_repository_id::text
		  and f.github_readiness->>'pull_id' = h.pull_request_id::text
		  and f.github_readiness#>'{rules,required}' not in ('[]'::jsonb, 'null'::jsonb)
		  and f.github_readiness#>>'{rules,ref}' =
		      workflow_task_readiness_policy_ref(h.base_ref, h.head_sha, f.stack_head, f.stack_base, f.stack_base_ref)
		  and (f.github_readiness#>>'{rules,policy_at}')::timestamptz is not distinct from
		      (select max(recorded_at) from merge_window_readiness_policy_fences where repo = f.repo)
		  and (f.github_readiness_invalidated_at >= (f.github_readiness->>'read_at')::timestamptz
		       or (f.github_readiness->>'read_at')::timestamptz <= clock_timestamp() - make_interval(secs => $3))
		  and exists (
			select from workflow_run_reports r
			join issues i on i.key = r.issue_key and i.closed_at is null
			join workflow_run_launches l using (issue_key, run_id, launch)
			join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
			join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key
			    and (s.attempt = a.id or s.attempt is null and s.result_attempt = a.id)
			where r.issue_key = coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end)
			  and r.task_decision = 'waiting' and r.verdict = 'pass' and r.state in ('accepted', 'applied')
			  and r.commit_id = h.head_sha and r.commit_id = l.placement->>'revision'
			  and lower(l.placement->>'repository') = f.repo
			  and coalesce(l.placement->>'pull_request', '0') in ('0', f.number::text)
			  and (not l.retired or s.attempt is null) and s.closed_at is null and not s.cancelled
			  and (a.task->>'role' = 'reviewer' or a.task->>'type' in ('review', 'reviewing'))
			  and coalesce(a.task->>'role', '') not in ('acceptance', 'tester')
			  and a.task->>'type' is distinct from 'testing')
		order by (f.github_readiness->>'read_at')::timestamptz, f.number limit $2`,
		repo.full, windowRepairReads, windowReadinessSweepInterval.Seconds())
	if err != nil {
		return err
	}
	scope := windowReadinessRepo{windowRepo: repo, mergedReviews: make(map[int]*mergewindow.GitHubReadiness)}
	var numbers []int
	var number int
	var observation *mergewindow.GitHubReadiness
	if _, err := pgx.ForEachRow(rows, []any{&number, &observation}, func() error {
		numbers = append(numbers, number)
		scope.mergedReviews[number] = observation
		return nil
	}); err != nil {
		return err
	}
	var errs []error
	for start := 0; start < len(numbers); start += windowReadinessCheckBatch {
		end := min(len(numbers), start+windowReadinessCheckBatch)
		uncovered, err := r.readReadinessBatch(ctx, scope, numbers[start:end], nil, cost)
		errs = append(errs, err, readinessCoverageError(uncovered))
	}
	return errors.Join(errs...)
}
