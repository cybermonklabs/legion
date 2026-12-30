package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const windowReadinessRepairLease = "merge-window-github-readiness-repair"

const windowReadinessHeadOrder = `h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C"`

const windowReadinessMergeabilityRetry = 15 * time.Second

const windowReadinessDue = `with open_pulls as (
	select distinct lower(repo) as repo, number from pull_request_heads
	where state = 'open' and lower(repo) = any($1)
), heads as (
	select distinct on (o.repo, o.number) o.repo, o.number,
		h.state, h.head_sha, h.base_ref, greatest(h.checked_at, h.event_at) as head_at
	from open_pulls o join pull_request_heads h on lower(h.repo) = o.repo and h.number = o.number
	order by o.repo, o.number, ` + windowReadinessHeadOrder + `
), landing as (
	select distinct st.repo, (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = any($1) and st.ended_at is null and st.verdict in ('passed', 'lands')
), observations as (
	select h.*, coalesce(w.default_branch, '') as trunk, w.github_readiness_empty_at as empty_at,
		coalesce(least(h.head_at, greatest(w.github_readiness_complete_at, w.github_readiness_empty_at)),
			w.read_at, '-infinity') as known_at,
		w.base_sha as trunk_sha, w.base_moved_at, f.github_readiness as evidence, f.github_readiness_invalidated_at as invalidated_at,
		(f.github_readiness->>'read_at')::timestamptz as read_at,
		f.github_readiness_fence->>'retry' = 'true' as retry,
		f.github_readiness_fence->>'incomplete' = 'true' as incomplete,
		(f.github_readiness_fence->>'mergeability_retried') = 'true' as mergeability_retried,
		(f.github_readiness_fence->>'pending_merge_at')::timestamptz as pending_merge_at,
		(f.github_readiness_fence->>'head_repair_at')::timestamptz as head_repair_at,
		(f.github_readiness_fence->>'head_repair_head' = h.head_sha and
			f.github_readiness_fence->>'head_repair_base_ref' = h.base_ref) as same_head_repair,
		workflow_task_readiness_base_tip(h.base_ref, tip.sha, tip.observed_at,
			w.default_branch, w.base_sha, greatest(w.read_at, w.base_moved_at)) as base_sha,
		l.number is not null as landing
	from heads h
	left join pull_request_window_facts f on f.repo = h.repo and f.number = h.number
	left join merge_window_repositories w on w.repo = h.repo
	left join workflow_task_readiness_base_tips tip on tip.repo = h.repo and tip.base_ref = h.base_ref
	left join landing l on l.repo = h.repo and l.number = h.number and l.head = h.head_sha
	where h.state = 'open' and h.head_sha <> '' and h.base_ref <> ''
), stale_trunk_observations as materialized (
	select distinct repo, read_at, coalesce(evidence->>'base', '') as observed_base
	from observations
	where base_ref = trunk and read_at <= base_moved_at
		and evidence->>'base' is distinct from base_sha
		and (nullif($4::text, '') is null or (read_at, repo, coalesce(evidence->>'base', '')) >
			(nullif($4::text, '')::timestamptz, $5::text, $6::text))
	order by read_at, repo, observed_base limit 65
), history_page as materialized (
	select * from stale_trunk_observations order by read_at, repo, observed_base limit 64
), first_pushes as materialized (
	select s.repo as pushed_repo, s.read_at as observed_at, s.observed_base, p.recorded_at as first_push_at
	from history_page s left join lateral (
		select e.recorded_at from merge_window_events e
		where e.repo = s.repo and e.source = 'github' and e.kind = 'main_push' and e.number = 0
			and e.recorded_at > s.read_at and e.head <> '' and e.head <> s.observed_base
			and e.event_at >= date_trunc('second', s.read_at)
		order by e.recorded_at limit 1
	) p on true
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
			then read_at + $2::interval end,
		case when nullif(evidence->>'base', '') is null
			or nullif(evidence->>'review', '') is null or incomplete
			then coalesce(read_at, known_at) + $2::interval end,
		case when evidence->>'mergeability_pending' = 'true' then
			case when evidence->>'non_candidate' is distinct from 'true' and mergeability_retried is not true
				then coalesce(pending_merge_at, read_at) + $3::interval
				when evidence->>'non_candidate' is distinct from 'true' or mergeability_retried is not true
				then read_at + $2::interval end end,
		case when read_at is not null and evidence->>'base' is distinct from base_sha
			and (p.pushed_repo is not null or (o.base_ref = o.trunk and read_at <= base_moved_at) is not true)
			then coalesce(p.first_push_at, read_at) + $2::interval end,
		case when empty_at > coalesce(read_at, '-infinity') then empty_at + $2::interval end,
		case when read_at < invalidated_at + $2::interval then invalidated_at + $2::interval end
	) as due_at from observations o left join first_pushes p on o.base_ref = o.trunk
		and p.pushed_repo = o.repo and p.observed_at = o.read_at
		and p.observed_base = coalesce(o.evidence->>'base', '')
), due as (
	select number, trunk, head_sha, base_ref, landing, read_at, head_repair_at,
		coalesce(evidence->>'non_candidate' = 'true' and evidence->>'head' = head_sha
			and evidence->>'base_ref' = base_ref and (evidence->>'base' is distinct from base_sha
				or evidence->>'mergeability_pending' = 'true'), false) as light,
		greatest(due_at, case when head_repair_at >= coalesce(invalidated_at, '-infinity')
			and coalesce(same_head_repair, head_repair_at >= coalesce(head_at, '-infinity'))
			then head_repair_at + $2::interval end) as due_at
	from candidates where due_at is not null
) `

type readinessHistoryCursor struct {
	readAt string
	repo   string
	base   string
}

type windowReadinessRepair struct {
	number        int
	trunk         string
	head, baseRef string
	light         bool
}

type readinessRepairProgress struct {
	more       bool
	blocked    []string
	resumeRepo string
}

func (p *readinessRepairProgress) resumeAfterTimeout(repos []string, index int) {
	// The first repository had a fresh pass. Back it off if it exhausted
	// that budget, so it cannot prevent the rest of this page from finishing.
	if index == 0 {
		p.blocked = append(p.blocked, repos[index])
		index++
	}
	if index < len(repos) {
		p.resumeRepo = repos[index]
	}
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
	var after readinessHistoryCursor
	var earliest time.Time
	var woke atomic.Bool
	var rescan bool
	retryAfter := make(map[string]time.Time)
	var resumeRepo string
	go duty.RunWoken(ctx, duty.WokenLoop{Wake: duty.FlagOnWake(ctx, readiness, &woke), MinGap: windowWakeGap, Clock: r.clock, Idle: r.waitingReadiness,
		Pass: func(ctx context.Context) time.Time {
			if woke.Swap(false) && (after.readAt != "" || resumeRepo != "") {
				rescan = true
			}
			var progress readinessRepairProgress
			var deadlineErr error
			var next time.Time
			var remaining readinessHistoryCursor
			served := duty.ExclusiveFenced(ctx, r.logger, leases, windowReadinessRepairLease, time.Time{}, 0, func(ctx context.Context) {
				now := r.clock.Now()
				repos := make([]string, 0, len(r.readiness))
				for _, repo := range r.readiness {
					if retry, blocked := retryAfter[repo]; blocked {
						if now.Before(retry) {
							continue
						}
						delete(retryAfter, repo)
						rescan = rescan || after.readAt != "" || resumeRepo != ""
					}
					repos = append(repos, repo)
				}
				// Finish the current page before revisiting repositories that
				// already had a turn. Keep the full set for the deadline query.
				start := max(0, slices.Index(repos, resumeRepo))
				var err error
				progress, err = r.refreshGitHubReadinessPage(ctx, repos[start:], after)
				if err != nil && ctx.Err() == nil {
					r.logger.Error("dispatch: merge window readiness repair", "error", err)
				}
				for _, repo := range progress.blocked {
					retryAfter[repo] = r.clock.Now().Add(windowReadinessRetry)
				}
				resumeRepo = progress.resumeRepo
				if resumeRepo != "" {
					rescan = rescan || progress.more
					return
				}
				repos = slices.DeleteFunc(repos, func(repo string) bool {
					return !retryAfter[repo].IsZero()
				})
				next, remaining, deadlineErr = r.nextPendingGitHubReadinessPage(ctx, repos, after)
				if deadlineErr != nil && ctx.Err() == nil {
					r.logger.Error("dispatch: read the next readiness repair deadline", "error", deadlineErr)
				}
			})
			if deadlineErr != nil {
				return r.clock.Now().Add(windowReadinessRetry)
			}
			if !served || resumeRepo != "" {
				return r.clock.Now().Add(windowWakeGap)
			}
			if earliest.IsZero() || !next.IsZero() && next.Before(earliest) {
				earliest = next
			}
			if remaining.readAt != "" {
				after = remaining
				rescan = rescan || progress.more
				return r.clock.Now().Add(windowWakeGap)
			}
			next = earliest
			after, earliest = readinessHistoryCursor{}, time.Time{}
			if rescan || progress.more {
				rescan = false
				return r.clock.Now().Add(windowWakeGap)
			}
			for _, retry := range retryAfter {
				if next.IsZero() || retry.Before(next) {
					next = retry
				}
			}
			return next
		},
	})
	return ordinary
}

func readinessPassNeedsBackoff(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(joined.Unwrap(), readinessPassNeedsBackoff)
	}
	return err != nil && !errors.Is(err, errReadinessIncomplete)
}

func (r *WindowReconcile) nextPendingGitHubReadiness(ctx context.Context) (time.Time, error) {
	next, _, err := r.nextPendingGitHubReadinessPage(ctx, r.readiness, readinessHistoryCursor{})
	return next, err
}

func (r *WindowReconcile) nextPendingGitHubReadinessPage(ctx context.Context, repos []string, after readinessHistoryCursor) (time.Time, readinessHistoryCursor, error) {
	if len(repos) == 0 {
		return time.Time{}, readinessHistoryCursor{}, nil
	}
	var seconds *float64
	var remaining readinessHistoryCursor
	err := r.pool.QueryRow(ctx, windowReadinessDue+`
		select deadline.seconds, coalesce(tail.read_at::text, ''), coalesce(tail.repo, ''), coalesce(tail.observed_base, '')
		from (select extract(epoch from min(greatest(due_at, statement_timestamp())) - statement_timestamp())::float8 as seconds
			from due where due_at is not null) deadline
		left join lateral (select * from history_page order by read_at desc, repo desc, observed_base desc limit 1) tail
			on (select count(*) from stale_trunk_observations) > (select count(*) from history_page)`,
		repos, windowReadinessRetry, windowReadinessMergeabilityRetry, after.readAt, after.repo, after.base).
		Scan(&seconds, &remaining.readAt, &remaining.repo, &remaining.base)
	if err != nil || seconds == nil {
		return time.Time{}, remaining, err
	}
	return r.clock.Now().Add(max(time.Duration(*seconds*float64(time.Second)), windowWakeGap)), remaining, nil
}

func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) (bool, error) {
	progress, err := r.refreshGitHubReadinessPage(ctx, r.readiness, readinessHistoryCursor{})
	return progress.more || progress.resumeRepo != "", err
}

func (r *WindowReconcile) refreshGitHubReadinessPage(ctx context.Context, repos []string, after readinessHistoryCursor) (readinessRepairProgress, error) {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	cost := windowPassCost{lane: githubapp.GraphQLTargeted, queryShare: windowReadinessEventShare}
	var errs []error
	var progress readinessRepairProgress
reposRead:
	for i, full := range repos {
		if ctx.Err() != nil {
			progress.resumeRepo = full
			break
		}
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			progress.blocked = append(progress.blocked, full)
			continue
		}
		rows, err := r.pool.Query(ctx, windowReadinessDue+`
			select number, trunk, head_sha, base_ref, light from due where due_at <= statement_timestamp()
			order by landing desc, head_repair_at nulls first, read_at nulls first, number limit $7`,
			[]string{full}, windowReadinessRetry, windowReadinessMergeabilityRetry, after.readAt, after.repo, after.base, windowRepairReads+1)
		if err != nil {
			errs = append(errs, err)
			if ctx.Err() != nil {
				progress.resumeAfterTimeout(repos, i)
				break
			}
			progress.blocked = append(progress.blocked, full)
			continue
		}
		due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessRepair, error) {
			var p windowReadinessRepair
			err := row.Scan(&p.number, &p.trunk, &p.head, &p.baseRef, &p.light)
			return p, err
		})
		if err != nil {
			errs = append(errs, err)
			if ctx.Err() != nil {
				progress.resumeAfterTimeout(repos, i)
				break
			}
			progress.blocked = append(progress.blocked, full)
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
			if ctx.Err() != nil {
				progress.resumeAfterTimeout(repos, i)
				break
			}
			progress.blocked = append(progress.blocked, full)
			continue
		}
		scope.repairing = true
		repairs := make(map[int]windowReadinessRepair, n)
		for _, head := range due[:n] {
			repairs[head.number] = head
		}
		for start := 0; start < n; start += windowReadinessCheckBatch {
			end := min(n, start+windowReadinessCheckBatch)
			err := r.readReadinessRepairs(cost.requests.Observe(ctx, repo.full), scope, numbers[start:end], repairs, &cost)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", full, err))
				if ctx.Err() != nil {
					progress.resumeAfterTimeout(repos, i)
					break reposRead
				}
				if readinessPassNeedsBackoff(err) {
					progress.blocked = append(progress.blocked, full)
					continue reposRead
				}
			}
		}
		progress.more = progress.more || len(due) > n
	}
	r.logUnread(&cost)
	if requests := cost.requests.Counts(); len(requests) > 0 {
		r.logger.Info("dispatch: merge window readiness repair requests", "failed", len(errs),
			"queries", cost.queries, "points", cost.points, "requests", requests)
	}
	return progress, errors.Join(errs...)
}

func (r *WindowReconcile) readReadinessRepairs(ctx context.Context, repo windowReadinessRepo, numbers []int,
	repairs map[int]windowReadinessRepair, cost *windowPassCost) error {
	started, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	uncovered, batchErr := r.readTargetedReadinessBatch(ctx, repo, numbers, repairs, cost)
	for _, number := range numbers {
		if _, missed := uncovered[number]; missed {
			if err := r.reserveReadinessHeadRepair(ctx, repo.full, repairs[number], started); err != nil {
				return errors.Join(batchErr, err)
			}
		}
	}
	if batchErr != nil {
		return batchErr
	}
	return readinessCoverageError(uncovered)
}

func (r *WindowReconcile) readTargetedReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int,
	repairs map[int]windowReadinessRepair, cost *windowPassCost) (map[int]error, error) {
	pulls, started, err := r.queryReadinessBatch(ctx, repo.windowRepo, numbers, repairs, cost)
	if err != nil {
		return nil, err
	}
	observations := make([]windowReadinessSubject, 0, len(numbers))
	missing := map[int]error{}
	repaired := false
	for _, number := range numbers {
		p, held := pulls[number], repairs[number]
		if p == nil || p.State != "OPEN" || p.Head != held.head || p.BaseRef != held.baseRef {
			if err := r.reserveReadinessHeadRepair(ctx, repo.full, held, started); err != nil {
				return missing, err
			}
			if p == nil {
				missing[number] = fmt.Errorf("the batch did not answer #%d", number)
				continue
			}
			if !repo.canRepairHead(*p) {
				missing[number] = fmt.Errorf("the batch did not answer the state, head and base of #%d", number)
				continue
			}
			current, err := r.repairReadinessHead(ctx, repo, *p, started, cost)
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil || errors.Is(err, ErrHeadNotStored) {
				return missing, errors.Join(err, ctx.Err())
			}
			if err != nil {
				missing[number] = fmt.Errorf("confirm the head of #%d: %w", number, err)
				continue
			}
			if !current {
				missing[number] = fmt.Errorf("the head read of #%d did not confirm its readiness answer", number)
				continue
			}
			repaired = true
		}
		observations = append(observations, windowReadinessSubject{pull: *p, started: started})
	}
	if repaired {
		current, err := r.readinessRepo(ctx, repo.windowRepo, repo.trunk, numbers)
		if err != nil {
			return missing, err
		}
		repo.taskSubjects = current.taskSubjects
	}
	var full []int
	var fullRepairs map[int]windowReadinessRepair
	observations = slices.DeleteFunc(observations, func(subject windowReadinessSubject) bool {
		p := subject.pull
		held := repairs[p.Number]
		if !held.light || !repo.candidate(p) {
			return false
		}
		if fullRepairs == nil {
			fullRepairs = make(map[int]windowReadinessRepair)
		}
		held.light, held.head, held.baseRef = false, p.Head, p.BaseRef
		fullRepairs[p.Number] = held
		full = append(full, p.Number)
		return true
	})
	uncovered, err := r.storeReadinessSubjects(ctx, repo, observations, cost)
	maps.Copy(missing, uncovered)
	if err == nil && len(full) != 0 {
		uncovered, err = r.readTargetedReadinessBatch(ctx, repo, full, fullRepairs, cost)
		maps.Copy(missing, uncovered)
	}
	return missing, err
}

func (r *WindowReconcile) reserveReadinessHeadRepair(ctx context.Context, repo string, held windowReadinessRepair, started time.Time) error {
	_, err := duty.ExecFenced(ctx, r.pool, `
		insert into pull_request_window_facts as f (repo, number, head_sha, github_readiness_fence)
		values ($1, $2, $3, jsonb_build_object('head_repair_at', $4::timestamptz,
			'head_repair_head', $3::text, 'head_repair_base_ref', $5::text))
		on conflict (repo, number) do update
		set github_readiness_fence = coalesce(f.github_readiness_fence, '{}') || excluded.github_readiness_fence
		where coalesce((f.github_readiness_fence->>'head_repair_at')::timestamptz, '-infinity') < $4
			and not coalesce(
				(f.github_readiness->>'read_at')::timestamptz > $4
				and f.github_readiness->>'head' = $3 and f.github_readiness->>'base_ref' = $5
				and f.github_readiness_fence->>'incomplete' is distinct from 'true'
				and f.github_readiness_fence->>'retry' is distinct from 'true', false)`,
		repo, held.number, held.head, started, held.baseRef)
	return err
}

func (r *WindowReconcile) repairReadinessHead(ctx context.Context, repo windowReadinessRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	repositoryID, repoErr := p.Repository.DatabaseID.Int64()
	pullID, pullErr := p.PullDatabaseID.Int64()
	mode := headReadMode{ownPullRequest: true, readinessReadAt: &started, accept: func(rest PullRequestHead) bool {
		return rest.Number == p.Number && strings.EqualFold(rest.State, p.State) &&
			(repoErr != nil || repositoryID <= 0 || rest.PullRepositoryID == repositoryID) &&
			(pullErr != nil || pullID <= 0 || rest.PullRequestID == pullID) &&
			(rest.State != "open" || rest.HeadSHA == p.Head && rest.BaseRef == p.BaseRef)
	}}
	read, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, nil,
		repo.gitHubName(), p.Number, started, mode)
	if err != nil || !read.answered {
		return false, errors.Join(err, read.refusal)
	}
	var current bool
	err = r.pool.QueryRow(ctx, `
		select coalesce((select upper(state) = $3
			and (state <> 'open' or head_sha = $4 and base_ref = $5)
		from pull_request_heads h where lower(h.repo) = $1 and h.number = $2
		order by `+windowReadinessHeadOrder+` limit 1), false)`,
		repo.full, p.Number, p.State, p.Head, p.BaseRef).Scan(&current)
	if current {
		cost.headsRepaired++
	}
	return current, err
}
