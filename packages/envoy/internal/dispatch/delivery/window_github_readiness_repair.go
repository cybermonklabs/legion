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

const windowReadinessStagedMembers = `select (member->>'number')::int as number, member->>'head' as head,
	coalesce(bool_or(st.verdict in ('passed', 'lands')), false) as landing
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = $1 and st.ended_at is null
	group by 1, 2`

const windowReadinessUnknownRetry = 10 * time.Second

const windowReadinessStagedUnresolved = `s.number is not null and h.base_ref = w.default_branch
	and (f.github_readiness->>'base' is distinct from w.base_sha or f.github_readiness->>'conflict' = 'UNKNOWN')`

const windowReadinessReadAt = `coalesce((f.github_readiness->>'read_at')::timestamptz, '-infinity')`

const windowReadinessAttempt = `left join merge_window_mergeable_attempts a on a.repo = f.repo and a.number = f.number and a.head_sha = h.head_sha`

const windowReadinessTriedAt = `greatest(` + windowReadinessReadAt + `, coalesce(a.attempted_at, '-infinity'))`

type windowReadinessRepair struct {
	number  int
	head    string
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
	go duty.RunWoken(ctx, duty.WokenLoop{Wake: readiness, MinGap: windowWakeGap, Clock: r.clock, Idle: r.waitingReadiness,
		Pass: func(ctx context.Context) time.Time {
			var next time.Duration
			served := duty.Exclusive(ctx, r.logger, leases, windowReadinessRepairLease, time.Time{}, 0, func(ctx context.Context) {
				var err error
				next, err = r.refreshGitHubReadiness(ctx)
				if err != nil && ctx.Err() == nil {
					r.logger.Error("dispatch: merge window readiness repair", "error", err)
				}
			})
			if !served {
				next = windowWakeGap
			}
			if next > 0 {
				return r.clock.Now().Add(next)
			}
			return time.Time{}
		},
	})
	return ordinary
}

func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) (time.Duration, error) {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	cost := windowPassCost{lane: githubapp.GraphQLTargeted, queryShare: windowReadinessEventShare}
	var deadline time.Time
	owe := func(d time.Duration) {
		if at := r.clock.Now().Add(max(d, windowWakeGap)); deadline.IsZero() || at.Before(deadline) {
			deadline = at
		}
	}
	cutoff, err := r.windowClock(ctx)
	if err != nil {
		return 0, err
	}
	retried := cutoff.Add(-windowReadinessUnknownRetry)
	var errs []error
	for _, full := range r.readiness {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rows, err := r.pool.Query(ctx, `with staged as (`+windowReadinessStagedMembers+`)
			select f.number, h.head_sha, coalesce(s.landing, false), coalesce(w.default_branch, '') from pull_request_window_facts f
			join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			left join merge_window_repositories w on w.repo = f.repo
			left join staged s on s.number = f.number and s.head = h.head_sha
			`+windowReadinessAttempt+`
			where f.repo = $1 and (
				f.github_readiness_invalidated_at >= `+windowReadinessReadAt+`
				or f.github_readiness_fence->>'retry' = 'true'
				or `+windowReadinessStagedUnresolved+` and (`+windowReadinessTriedAt+` < $3
					or f.github_readiness->>'base' is distinct from w.base_sha and coalesce(w.base_moved_at > `+windowReadinessTriedAt+`, false)))
			order by coalesce(s.landing, false) desc, s.number is not null desc, (f.github_readiness->>'read_at')::timestamptz nulls first, f.number
			limit $2`, full, windowRepairReads+1, retried)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessRepair, error) {
			var p windowReadinessRepair
			err := row.Scan(&p.number, &p.head, &p.landing, &p.trunk)
			return p, err
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		n := min(len(due), windowRepairReads)
		if n > 0 {
			tried, heads := make([]int, n), make([]string, n)
			for i, p := range due[:n] {
				tried[i], heads[i] = p.number, p.head
			}
			if _, err := r.pool.Exec(ctx, `insert into merge_window_mergeable_attempts (repo, number, head_sha, attempted_at)
				select distinct on (target.number) $1, target.number, target.head, clock_timestamp()
				from unnest($2::integer[], $3::text[]) as target(number, head)
				order by target.number
				on conflict (repo, number) do update set head_sha = excluded.head_sha, attempted_at = excluded.attempted_at`,
				full, tried, heads); err != nil {
				errs = append(errs, fmt.Errorf("%s: record readiness attempts: %w", full, err))
				continue
			}
		}
		more := len(due) > n
		var numbers [windowReadinessCheckBatch]int
		for start := 0; start < n; start += windowReadinessCheckBatch {
			batch := due[start:min(n, start+windowReadinessCheckBatch)]
			for i, p := range batch {
				numbers[i] = p.number
			}
			scope := windowReadinessRepo{windowRepo: repo, trunk: batch[0].trunk}
			if err := r.readReadinessBatch(cost.requests.Observe(ctx, repo.full), scope, numbers[:len(batch)], &cost); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", full, err))
				if errors.Is(err, errReadinessIncomplete) {
					more = more || batch[0].landing
					continue
				}
				break
			}
			more = more || batch[0].landing
		}
		if more {
			owe(windowWakeGap)
		}
		var wait *float64
		if err := r.pool.QueryRow(ctx, `with staged as (`+windowReadinessStagedMembers+`), n as materialized (select clock_timestamp() as at)
			select extract(epoch from (
				select min(`+windowReadinessTriedAt+`)
				from pull_request_window_facts f
				join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
				join merge_window_repositories w on w.repo = f.repo
				join staged s on s.number = f.number and s.head = h.head_sha
				`+windowReadinessAttempt+`
				where f.repo = $1 and `+windowReadinessStagedUnresolved+`
			) + make_interval(secs => $2) - n.at) from n`,
			full, windowReadinessUnknownRetry.Seconds()).Scan(&wait); err != nil {
			errs = append(errs, err)
		} else if wait != nil {
			owe(time.Duration(*wait * float64(time.Second)))
		}
	}
	r.logUnread(&cost)
	if deadline.IsZero() {
		return 0, errors.Join(errs...)
	}
	return max(deadline.Sub(r.clock.Now()), windowWakeGap), errors.Join(errs...)
}
