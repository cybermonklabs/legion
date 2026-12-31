package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	windowReadinessRepairLease    = "merge-window-github-readiness-repair"
	windowReadinessRepairInterval = time.Minute
	windowReadinessRepairReads    = 40
)

const windowReadinessLandingMembers = `select (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = $1 and st.ended_at is null and st.verdict in ('passed', 'lands')`

var (
	windowReadinessWaits = `array[1, 2, 4, 8, 15]`

	windowReadinessWaitEnded = `coalesce(greatest(f.github_readiness_invalidated_at, case when l.landing is not null then w.base_moved_at end)
		>= f.readiness_retry_at - interval '1 minute' * (` + windowReadinessWaits + `)[f.readiness_retries], false)`

	windowReadinessEntered = `(f.github_readiness is null and f.github_readiness_fence->'asked' is null
		or l.reported > coalesce((f.github_readiness_fence#>>'{asked,report}')::bigint, case when f.github_readiness is not null then l.reported else 0 end))`

	windowReadinessOwed = windowReadinessMembers + `, owed as (
		select l.*, coalesce(w.default_branch, '') as trunk, ` + windowReadinessAskedAt + ` as asked,
			(f.github_readiness->>'read_at')::timestamptz as read_at, ` + windowReadinessUnansweredSince + ` as unanswered_since,
			case when ` + windowReadinessEntered + ` or ` + windowReadinessWaitEnded + ` then interval '0'
				else coalesce(f.readiness_retry_at - clock_timestamp(), interval '0') end as wait
		from member l
		left join pull_request_window_facts f on f.repo = $1 and f.number = l.number
		left join merge_window_repositories w on w.repo = $1
		where ` + windowReadinessEntered + `
			or f.github_readiness is null
			or f.github_readiness_invalidated_at >= coalesce((f.github_readiness->>'read_at')::timestamptz, '-infinity')
			or f.github_readiness_fence->>'retry' = 'true'
			or l.landing = w.default_branch and (
				f.github_readiness->>'base' is distinct from w.base_sha
				or f.github_readiness->>'conflict' = 'UNKNOWN'))`

	windowReadinessDue = windowReadinessOwed + `
		select number, head, base, repository_id, pull_id, reported, asked, trunk from owed where wait <= interval '0' and number <> all($4::integer[])
		order by landing is not null desc, unanswered_since <= clock_timestamp() - $5::interval, unanswered_since nulls last, read_at nulls first, number limit $3`

	windowReadinessWoken = `from pull_request_window_facts f
		cross join lateral (select f.number) s
		cross join lateral (` + windowReadinessLatestHead + `) h
		left join merge_window_repositories w on w.repo = f.repo
		cross join lateral (select (f.github_readiness_fence#>>'{asked,at}')::timestamptz as asked,
			exists (select from (` + windowReadinessLandingMembers + `) l
				where l.number = s.number and l.head = h.head_sha and h.base_ref = w.default_branch) as landing) o
		where f.repo = $1 and f.github_readiness_fence ?| array['asked', 'wanted'] and h.state = 'open' and h.head_sha <> '' and h.base_ref <> ''
			and ((f.github_readiness_fence#>>'{wanted,at}')::timestamptz > coalesce(o.asked, '-infinity')
				or f.github_readiness_invalidated_at >= o.asked or o.landing and w.base_moved_at >= o.asked)`

	windowReadinessWokenMembers = `select s.number, h.head_sha, h.base_ref, h.repository_id, h.pull_id,
			greatest((f.github_readiness_fence#>>'{wanted,report}')::bigint, (f.github_readiness_fence#>>'{asked,report}')::bigint, 0),
			o.asked, coalesce(w.default_branch, '')
		` + windowReadinessWoken

	windowReadinessWokenDue = windowReadinessWokenMembers + `
		and $2::text[] is null and f.number <> all($4::integer[])
		order by o.landing desc, ` + windowReadinessUnansweredSince + ` <= clock_timestamp() - $5::interval, ` + windowReadinessUnansweredSince + ` nulls last, f.number limit $3`

	windowReadinessLeft = windowReadinessWokenMembers + `
		and f.number <> all($2::integer[]) and ` + windowReadinessUnansweredSince + ` <= clock_timestamp() - $4::interval
		order by ` + windowReadinessUnansweredSince + `, f.number limit $3`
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
	var edge, failed time.Time
	go duty.RunWoken(ctx, duty.WokenLoop{Wake: readiness, MinGap: windowWakeGap, Clock: r.clock,
		Pass: func(ctx context.Context) time.Time {
			now := r.clock.Now()
			if now.Before(edge) {
				if now.Before(failed) {
					return edge
				}
				woken, err := r.readinessWoken(ctx)
				if err == nil && woken {
					served := duty.Exclusive(ctx, r.logger, leases, windowReadinessRepairLease, now, 0, func(ctx context.Context) {
						err = r.repairGitHubReadiness(ctx, windowReadinessWokenDue)
					})
					if served && (err == nil || readinessOnlyIncomplete(err)) {
						woken, err = r.readinessWoken(ctx)
					}
				}
				if err != nil {
					failed = edge
					if ctx.Err() == nil {
						r.logger.Error("dispatch: merge window readiness repair after a wake", "error", err)
					}
				} else if next := now.Add(windowWakeGap); woken && next.Before(edge) {
					return next
				}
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

func readinessOnlyIncomplete(err error) bool {
	joined, ok := err.(interface{ Unwrap() []error })
	return ok && !slices.ContainsFunc(joined.Unwrap(), func(err error) bool { return !errors.Is(err, errReadinessIncomplete) })
}

func (r *WindowReconcile) readinessWoken(ctx context.Context) (bool, error) {
	for _, full := range r.readiness {
		var found bool
		if err := r.pool.QueryRow(ctx, `select exists (select `+windowReadinessWoken+`)`, full).Scan(&found); err != nil || found {
			return found, err
		}
	}
	return false, nil
}

func (r *WindowReconcile) readinessRepairWait(ctx context.Context) (wait time.Duration, owed bool, err error) {
	for _, full := range r.readiness {
		var next *time.Duration
		if err := r.pool.QueryRow(ctx, windowReadinessOwed+` select min(wait) from owed`, full, nil).Scan(&next); err != nil {
			return 0, false, err
		}
		if next != nil && (!owed || *next < wait) {
			wait, owed = *next, true
		}
	}
	return wait, owed, nil
}

func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) error {
	return r.repairGitHubReadiness(ctx, windowReadinessDue)
}

func (r *WindowReconcile) repairGitHubReadiness(ctx context.Context, query string) error {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	cost := windowPassCost{lane: githubapp.GraphQLTargeted, pace: &windowQueryPace{share: windowReadinessEventShare}}
	var errs []error
	for _, full := range r.readiness {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		asked := make([]int, 0, windowReadinessRepairReads)
		for len(asked) < windowReadinessRepairReads {
			err := r.waitForPace(ctx, cost.pace)
			var members []windowReadinessMember
			if err == nil {
				members, err = r.collectReadinessMembers(ctx, query, full, nil, windowReadinessCheckBatch+1, asked, windowReadinessRepairInterval)
			}
			if err != nil {
				errs = append(errs, err)
				break
			}
			if len(members) == 0 {
				break
			}
			refused, err := r.readinessRefused(ctx, repo)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", full, err))
				break
			}
			cost.pace.share = windowReadinessEventShare
			if len(members) > windowReadinessCheckBatch {
				members = members[:windowReadinessCheckBatch]
				if !refused {
					cost.pace.share = windowReadinessBacklogShare
				}
			}
			scope := readinessScope(repo, members[0].trunk, members)
			first := len(asked)
			for _, m := range members {
				asked = append(asked, m.number)
			}
			numbers := asked[first:]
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
			if len(members) < windowReadinessCheckBatch {
				break
			}
		}
	}
	r.logUnread(&cost)
	return errors.Join(append(errs, r.waitForPace(outer, cost.pace))...)
}

func (r *WindowReconcile) readinessRefused(ctx context.Context, repo windowRepo) (bool, error) {
	installation, err := r.github.RepositoryInstallation(ctx, repo.owner, repo.name)
	if err != nil {
		return false, err
	}
	scope := githubapp.InstallationScope(installation)
	var at *time.Time
	if err := r.pool.QueryRow(ctx, `select max(struck_at) from github_rate_limits
		where scope = $1 and struck_at > clock_timestamp() - $2::interval`, scope, ratelimit.StrikeReset).Scan(&at); err != nil || at == nil {
		return false, err
	}
	refusal := at.UTC().Format(time.RFC3339Nano)
	return true, appliedOnce(withDeliveryID(ctx, scope+"@"+refusal), r.pool, effectReadinessRefusal, func(dbWriter) error {
		r.logger.Warn("dispatch: merge window: GitHub refused the queries of an installation for its secondary rate limit, so the readiness repair keeps its long pause between queries for an hour after the refusal. "+
			"Dispatch goes on by itself. If this comes again, look for what else sends GraphQL queries for the installation in the minute before",
			"installation", installation, "repo", repo.full, "refused_at", refusal, "long_pause_until", at.Add(ratelimit.StrikeReset).UTC().Format(time.RFC3339))
		return nil
	})
}

func (r *WindowReconcile) recordReadinessAsked(ctx context.Context, repo windowReadinessRepo, asked []windowReadinessSubject, uncovered map[int]error) error {
	if len(asked) == 0 {
		return nil
	}
	numbers, reports := make([]int, 0, len(asked)), make([]int64, 0, len(asked))
	started, whole := make([]time.Time, 0, len(asked)), make([]bool, 0, len(asked))
	for _, subject := range asked {
		number := subject.pull.Number
		numbers, reports = append(numbers, number), append(reports, repo.reported[number])
		started, whole = append(started, subject.started), append(whole, uncovered[number] == nil)
	}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha)
		select $1, s.number, h.head_sha from unnest($2::integer[]) s(number) cross join lateral (`+windowReadinessLatestHead+`) h
		order by s.number on conflict do nothing`, repo.full, numbers); err != nil {
		return err
	}
	_, err := r.pool.Exec(ctx, `with landing as (`+windowReadinessLandingMembers+`), read as (
			select f.number, jsonb_build_object('at', given.at, 'report', given.report) as asked, given.at,
				case when given.whole then 0
					when `+windowReadinessWaitEnded+` then 1
					else least(f.readiness_retries + 1, cardinality(`+windowReadinessWaits+`)) end as retries
			from unnest($2::integer[], $3::timestamptz[], $4::bigint[], $5::boolean[]) given(number, at, report, whole)
			join pull_request_window_facts f on f.repo = $1 and f.number = given.number
			left join merge_window_repositories w on w.repo = f.repo
			left join lateral (select landing.head as landing from landing where landing.number = f.number limit 1) l on true
			order by f.number for no key update of f
		)
		update pull_request_window_facts f set readiness_retries = read.retries,
			readiness_retry_at = read.at + interval '1 minute' * (`+windowReadinessWaits+`)[read.retries],
			github_readiness_fence = coalesce(f.github_readiness_fence, '{}') || jsonb_build_object('asked', read.asked)
		from read where f.repo = $1 and f.number = read.number`,
		repo.full, numbers, started, reports, whole)
	return err
}

// OweReviewedReadiness makes a read of GitHub due at once for each pull request that a launch, a
// report or a plan of one of the issues has just made a task or a merger wait for. The caller has
// committed that write. A read that this call does not mark is found within a minute.
func OweReviewedReadiness(ctx context.Context, pool *store.Pool, issues ...string) error {
	_, err := pool.Exec(ctx, `
		with entered as (
			select watched.repo, l.number, l.head, l.reported
			from workflow_task_readiness_repositories watched
			cross join lateral (`+windowReadinessNamedIn("watched.repo", "$1")+`) l
			left join pull_request_window_facts f on f.repo = watched.repo and f.number = l.number
			where `+windowReadinessEntered+`
			order by watched.repo, l.number
		), marked as (
			insert into pull_request_window_facts as f (repo, number, head_sha, github_readiness_fence)
			select repo, number, head, jsonb_build_object('wanted', jsonb_build_object('at', clock_timestamp(), 'report', reported)) from entered
			on conflict (repo, number) do update
			set github_readiness_fence = coalesce(f.github_readiness_fence, '{}') || excluded.github_readiness_fence ||
				jsonb_build_object('event_at', coalesce(`+windowReadinessUnansweredSince+`, clock_timestamp()))
			returning f.repo
		)
		select pg_notify($2, repo) from (select distinct repo from marked) woken`, issues, MergeWindowRefreshChannel)
	return err
}
