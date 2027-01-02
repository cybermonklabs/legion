package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const windowReadinessRepairLease = "merge-window-github-readiness-repair"

const windowReadinessHeadOrder = `h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C"`

const windowReadinessRefusedRetry = 15 * time.Second

// windowReadinessRetryBackoff is how long the readiness repair waits to read again facts whose read stayed
// uncovered after an invalidation, by the count of such reads in a row: a pull request no read
// covers, as one whose head has more check contexts than a read takes, is read less often each
// time, at least once an hour.
var windowReadinessRetryBackoff = retry.Backoff{Base: time.Minute, Cap: time.Hour}

var windowConflictRetry = retry.Backoff{Base: 5 * time.Second, Cap: windowReadinessSweepInterval}

// windowReadinessRetryAfter is how long the readiness repair waits to run again after a run that
// failed, as where a query failed, or whose read of facts it owes stored nothing, as where GitHub's
// batch did not answer the pull request or a check landed during the read.
const windowReadinessRetryAfter = time.Minute

var errReadinessRepairBudget = errors.New("readiness repair pass budget expired")

type readinessWriteContextKey struct{}

func readinessWriteContext(ctx context.Context) context.Context {
	if writes, ok := ctx.Value(readinessWriteContextKey{}).(context.Context); ok {
		return writes
	}
	return ctx
}

type readinessRepositoryBackoff struct {
	until, selected time.Time
}

const maxReadinessFailures = 9

// failed holds the repository for windowReadinessRetryAfter from now. selected is when the failed
// pass selected the reads it owed: a read due then waits for the hold, and a deadline of another
// pull request after it is kept (nextGitHubReadinessDeadline).
func (b readinessRepositoryBackoff) failed(now, selected time.Time) readinessRepositoryBackoff {
	b.until, b.selected = now.Add(windowReadinessRetryAfter), selected
	return b
}

const windowReadinessLanding = `from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.ended_at is null and st.verdict in ('passed', 'lands')`

const windowReadinessLandingMembers = `select (member->>'number')::int as number, member->>'head' as head
	` + windowReadinessLanding + ` and st.repo = $1`

var windowReadinessRepairHolds = `case when head_repair_at >= coalesce(invalidated_at, '-infinity')
			and (not landing or case when head_repair_base_sha is not null
				then head_repair_base_sha = coalesce(base_sha, '')
					and (base_sha is not null or head_repair_at >= coalesce(moved_at, '-infinity'))
				else head_repair_at >= coalesce(
					case when evidence->>'base' is distinct from base_sha then moved_at end, '-infinity') end)
			and coalesce(same_head_repair, head_repair_at >= coalesce(head_at, '-infinity'))
			then coalesce(head_repair_held_at, head_repair_at) + case when head_repair_sent is not true and (retry
					or invalidated_at >= coalesce(read_at, '-infinity') or fence_at >= coalesce(read_at, '-infinity'))
				then make_interval(secs => ` + fmt.Sprint(windowReadinessRetryAfter.Seconds()) + `) else $2::interval end end,
		-- A read that was not believed (recordWindowTaskBase) is repeated soon while the pull lands,
		-- after 15 s and then 30 s more, and every five minutes otherwise. The count holds for one head
		-- and one stored commit, and only reads refused while landing count, so a pull that starts to
		-- land after a refused read waits five minutes like any other. The wait holds while the evidence
		-- names another commit than the stored one, and otherwise until an event of the pull arrives
		-- after the refusal.
		case when refused_at is not null and refused_same_head and refused_base = coalesce(base_sha, '')
			and (evidence->>'base' is distinct from base_sha or refused_at > coalesce(invalidated_at, '-infinity'))
			then refused_at + case when landing and refused_quick between 1 and 2
				then $3::interval * refused_quick else $2::interval end end`

var windowReadinessDue = `with open_pulls as (
	select distinct lower(repo) as repo, number from pull_request_heads
	where state = 'open' and lower(repo) = any($1)
), heads as (
	select distinct on (o.repo, o.number) o.repo, o.number,
		h.state, h.head_sha, h.base_ref, greatest(h.checked_at, h.event_at) as head_at,
		h.issue_key, h.attribution_complete, h.pull_repository_id, h.pull_request_id
	from open_pulls o join pull_request_heads h on lower(h.repo) = o.repo and h.number = o.number
	order by o.repo, o.number, ` + windowReadinessHeadOrder + `
), landing as (
	select distinct st.repo, (member->>'number')::int as number, member->>'head' as head
	` + windowReadinessLanding + ` and st.repo = any($1)
), census_events as (
	select w.repo, ev.first from merge_window_repositories w cross join lateral (` + windowReadinessEventCensus + `) ev
	where w.repo = any($1)
), observations as (
	select h.*, coalesce(w.default_branch, '') as trunk, w.github_readiness_empty_at as empty_at,
		coalesce(least(h.head_at, greatest(w.github_readiness_complete_at, w.github_readiness_empty_at)),
			w.read_at, '-infinity') as known_at,
		f.github_readiness as evidence, f.github_readiness_invalidated_at as invalidated_at,
		(f.github_readiness->>'read_at')::timestamptz as read_at,
		f.github_readiness_fence->>'retry' = 'true' as retry,
		(f.github_readiness_fence->>'retry_at')::timestamptz as retry_at,
		f.github_readiness_fence->>'incomplete' = 'true' as incomplete,
		(f.github_readiness_fence->>'head_repair_at')::timestamptz as head_repair_at,
		(f.github_readiness_fence->>'head_repair_held_at')::timestamptz as head_repair_held_at,
		f.github_readiness_fence->>'head_repair_base_sha' as head_repair_base_sha,
		f.github_readiness_fence->>'head_repair_sent' = 'true' as head_repair_sent,
		(f.github_readiness_fence->>'head_repair_head' = h.head_sha and
			f.github_readiness_fence->>'head_repair_base_ref' = h.base_ref) as same_head_repair,
		(f.github_readiness_fence->>'refused_at')::timestamptz as refused_at,
		coalesce((f.github_readiness_fence->>'refused_quick')::int, 0) as refused_quick,
		(f.github_readiness_fence->>'refused_head' = h.head_sha) as refused_same_head,
		f.github_readiness_fence->>'refused_base' as refused_base,
		workflow_task_readiness_base_tip(h.base_ref, tip.sha, tip.observed_at,
			w.default_branch, w.base_sha, greatest(w.read_at, w.base_moved_at)) as base_sha,
		case when h.base_ref = w.default_branch then w.base_sha else tip.sha end as moved_to,
		case when h.base_ref = w.default_branch then w.base_moved_at else tip.observed_at end as moved_at,
		w.repo is not null and coalesce(w.github_readiness_census_failures, 0) = 0 and (
			` + windowReadinessFirstPush + ` is not null or ce.first is not null
			or exists(select from merge_window_event_gaps g where ` + windowReadinessGapOwed + `)) as listing_owed,
		w.repo is not null and coalesce(w.github_readiness_census_failures, 0) = 0
			and coalesce(` + windowReadinessLastAttempt + `, '-infinity') <= statement_timestamp() - $4::interval as recovery_owed,
		coalesce(w.github_readiness_retry_at > statement_timestamp(), false) as census_backoff,
		` + windowReadinessLastAttempt + ` as census_at, w.github_readiness_retry_at as census_retry_at,
		coalesce(w.github_readiness_census_failures, 0) > 0 as census_failing,
		coalesce(f.github_readiness->>'non_candidate' = 'true' and f.github_readiness->>'review' = 'REVIEW_REQUIRED'
			and f.github_readiness#>'{rules,required}' not in ('[]'::jsonb, 'null'::jsonb)
			and f.github_readiness->>'repository_id' = h.pull_repository_id::text
			and f.github_readiness->>'pull_id' = h.pull_request_id::text
			and exists (select from workflow_task_readiness_repositories watched
				left join workflow_task_pull_requests b on b.repo = h.repo and b.number = h.number
				join issues i on i.key = coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end)
				where watched.repo = h.repo and i.closed_at is null
					and exists (select from workflow_task_slots s where s.issue_key = i.key)), false) as review_policy,
		f.repo is not null as has_facts,
		(select max(p.recorded_at) from merge_window_readiness_policy_fences p where p.repo = h.repo) as fence_at,
		l.number is not null as landing
	from heads h
	left join pull_request_window_facts f on f.repo = h.repo and f.number = h.number
	left join merge_window_repositories w on w.repo = h.repo
	left join census_events ce on ce.repo = h.repo
	left join workflow_task_readiness_base_tips tip on tip.repo = h.repo and tip.base_ref = h.base_ref
	left join landing l on l.repo = h.repo and l.number = h.number and l.head = h.head_sha
	where h.state = 'open' and h.head_sha <> '' and h.base_ref <> ''
), candidates as (
	select o.*, least(
		case when invalidated_at >= coalesce(read_at, '-infinity') then invalidated_at end,
		case when retry then coalesce(retry_at, '-infinity'::timestamptz) end,
		case when has_facts and fence_at >= coalesce(read_at, '-infinity') then fence_at end,
		case when landing and (evidence->>'base' is distinct from base_sha or base_ref = trunk and evidence->>'base_behind_read' = 'true'
			or (evidence->>'conflict' = 'UNKNOWN' and (base_ref = trunk or evidence->>'base_pushed' = 'true')))
			then '-infinity'::timestamptz end,
		case when landing and base_ref = trunk and evidence->>'base' is distinct from moved_to
			then coalesce(read_at, '-infinity') + $3::interval end,
		case when landing and evidence->>'conflict' = 'UNKNOWN' then read_at + $2::interval end,
		case when read_at is null then known_at + $2::interval end,
		case when not listing_owed and evidence->>'base' is distinct from moved_to
			and read_at >= moved_at and read_at < moved_at + $2::interval then read_at + $2::interval end,
		case when read_at is not null and
			(evidence->>'head' is distinct from head_sha or evidence->>'base_ref' is distinct from base_ref)
			then read_at + $2::interval end,
		case when retry is not true and (nullif(evidence->>'base', '') is null
			or nullif(evidence->>'review', '') is null or incomplete)
			then coalesce(read_at, known_at) + $2::interval end,
		case when retry then null
			when review_policy and census_backoff then
				case when read_at + $2::interval <= census_retry_at - $2::interval then read_at + $2::interval end
			when review_policy and not (listing_owed or recovery_owed or census_failing) and coalesce(read_at >= empty_at, true)
			then date_bin($2::interval, read_at, coalesce(census_at, timestamptz '2000-01-01 00:00:00+00')) + $2::interval end,
		case when retry is not true and not listing_owed and empty_at > coalesce(read_at, '-infinity') then empty_at + $2::interval end
	) as due_at from observations o
), due as (
	select repo, number, trunk, head_sha, base_ref, landing, read_at, head_repair_at, coalesce(base_sha, '') as base_sha,
		coalesce(evidence->>'non_candidate' = 'true' and evidence->>'head' = head_sha
			and evidence->>'base_ref' = base_ref and (invalidated_at is null or invalidated_at < read_at)
			and (evidence->>'base' is distinct from base_sha
				or evidence->>'mergeability_pending' = 'true'), false) as light,
		greatest(due_at, ` + windowReadinessRepairHolds + `,
			fence_at + make_interval(secs => ` + fmt.Sprint(mergewindow.RulesSettle.Seconds()) + `)) as due_at
	from candidates where due_at is not null
) `

type windowReadinessRepair struct {
	number                 int
	trunk                  string
	head, baseRef, baseSHA string
	light, landing         bool
}

func recordWindowReadinessRefusal(ctx context.Context, tx pgx.Tx, repo string, number int, at time.Time,
	repair windowReadinessRepair, repairing bool) error {
	if !repairing {
		return nil
	}
	_, err := tx.Exec(ctx, `
		update pull_request_window_facts f set github_readiness_fence = coalesce(f.github_readiness_fence, '{}'::jsonb) ||
			jsonb_build_object('refused_at', $3::timestamptz, 'refused_head', $4::text, 'refused_base', $5::text,
				'refused_quick', case when f.github_readiness_fence->>'refused_head' = $4
					and f.github_readiness_fence->>'refused_base' = $5
					then coalesce((f.github_readiness_fence->>'refused_quick')::int, 0) else 0 end
					+ case when $6::bool then 1 else 0 end)
		where f.repo = $1 and f.number = $2`, repo, number, at, repair.head, repair.baseSHA, repair.landing)
	return err
}

type readinessRepairProgress struct {
	more         bool
	waits        []string
	blocked      []string
	blockedSince map[string]time.Time
	served       []string
	resumeRepo   string
	exhausted    string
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
	retryAfter := make(map[string]readinessRepositoryBackoff)
	waitUntil := make(map[string]time.Time)
	var resumeRepo, exhausted string
	var exhaustedUntil time.Time
	eligible := func() []string {
		now := r.clock.Now()
		if !now.Before(exhaustedUntil) {
			exhausted = ""
		}
		return slices.DeleteFunc(slices.Clone(r.readiness), func(repo string) bool {
			return repo == exhausted
		})
	}
	loop := duty.WokenLoop{Wake: readiness, MinGap: windowWakeGap, Clock: r.clock,
		Pass: func(ctx context.Context) time.Time {
			var progress readinessRepairProgress
			var deadlineErr error
			var next time.Time
			served := duty.ExclusiveFenced(ctx, r.logger, leases, windowReadinessRepairLease, time.Time{}, 0, func(ctx context.Context) {
				repos := eligible()
				start := max(0, slices.Index(repos, resumeRepo))
				var err error
				progress, err = r.refreshGitHubReadinessPass(ctx, repos[start:])
				if err != nil && ctx.Err() == nil {
					level := slog.LevelError
					if readinessIncompleteOnly(err) {
						level = slog.LevelWarn
					}
					r.logger.Log(ctx, level, "dispatch: merge window readiness repair", "error", err)
				}
				if ctx.Err() != nil {
					return
				}
				for _, repo := range progress.served {
					delete(retryAfter, repo)
					delete(waitUntil, repo)
				}
				for _, repo := range progress.blocked {
					retryAfter[repo] = retryAfter[repo].failed(r.clock.Now(), progress.blockedSince[repo])
					delete(waitUntil, repo)
				}
				// A repository that waits for the window's first read failed nothing and read nothing
				// from GitHub: like a served one, it ends its failure backoff.
				for _, repo := range progress.waits {
					delete(retryAfter, repo)
					waitUntil[repo] = r.clock.Now().Add(windowReadinessRetryAfter)
				}
				resumeRepo = progress.resumeRepo
				if progress.exhausted != "" {
					delete(retryAfter, progress.exhausted)
					delete(waitUntil, progress.exhausted)
					exhausted, exhaustedUntil = progress.exhausted, r.clock.Now().Add(windowReadinessRetry)
				} else if resumeRepo == "" && !progress.more && len(retryAfter) == 0 {
					exhausted = ""
				}
				if resumeRepo != "" || progress.exhausted != "" {
					return
				}
				now := r.clock.Now()
				var held []string
				var heldFor []float64
				for repo, backoff := range retryAfter {
					if now.Before(backoff.until) {
						held, heldFor = append(held, repo), append(heldFor, now.Sub(backoff.selected).Seconds())
					}
				}
				next, deadlineErr = r.nextGitHubReadinessDeadline(ctx, slices.DeleteFunc(eligible(), func(repo string) bool {
					_, waits := waitUntil[repo]
					return waits
				}), held, heldFor)
				if deadlineErr != nil {
					r.logger.Error("dispatch: read the next readiness repair deadline", "error", deadlineErr)
				}
			})
			if !served {
				clear(retryAfter)
				clear(waitUntil)
				resumeRepo, exhausted = "", ""
				return r.clock.Now().Add(windowWakeGap)
			}
			if errors.Is(deadlineErr, context.Canceled) || errors.Is(deadlineErr, context.DeadlineExceeded) {
				return r.clock.Now().Add(windowWakeGap)
			}
			if deadlineErr != nil {
				next = r.clock.Now().Add(windowReadinessRetry)
			}
			if resumeRepo != "" || progress.exhausted != "" || progress.more {
				return r.clock.Now().Add(windowWakeGap)
			}
			if exhausted != "" && (next.IsZero() || exhaustedUntil.Before(next)) {
				next = exhaustedUntil
			}
			for _, retry := range retryAfter {
				if next.IsZero() || retry.until.Before(next) {
					next = retry.until
				}
			}
			for _, until := range waitUntil {
				if next.IsZero() || until.Before(next) {
					next = until
				}
			}
			if look := r.clock.Now().Add(windowReadinessRetry); next.IsZero() || next.After(look) {
				return look
			}
			return next
		},
	}
	r.hearReadinessRests(&loop, r.clock)
	go duty.RunWoken(ctx, loop)
	return ordinary
}

func readinessPassNeedsBackoff(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(joined.Unwrap(), readinessPassNeedsBackoff)
	}
	return err != nil && !errors.Is(err, errReadinessIncomplete)
}

func (r *WindowReconcile) nextPendingGitHubReadiness(ctx context.Context) (time.Time, error) {
	return r.nextGitHubReadinessDeadline(ctx, r.readiness, nil, nil)
}

// nextGitHubReadinessDeadline returns when the repair next owes a read in repos. A repository in
// held failed a read heldFor seconds before now and waits for its hold: only a deadline after the
// failed pass selected its reads counts there, as another pull request's conflict retry, and a read
// that was due at the selection waits for the hold.
func (r *WindowReconcile) nextGitHubReadinessDeadline(ctx context.Context, repos, held []string, heldFor []float64) (time.Time, error) {
	if len(repos) == 0 {
		return time.Time{}, nil
	}
	var seconds *float64
	err := r.pool.QueryRow(ctx, windowReadinessDue+`
		select extract(epoch from min(greatest(due_at, statement_timestamp())) - statement_timestamp())::float8
		from due left join unnest($5::text[], $6::float8[]) held(repo, seconds) on lower(held.repo) = due.repo
		where due_at is not null and (held.repo is null or due_at > statement_timestamp() - make_interval(secs => held.seconds))`,
		repos, windowReadinessRetry, windowReadinessRefusedRetry, windowColdReadAge, held, heldFor).Scan(&seconds)
	if err != nil || seconds == nil {
		return time.Time{}, err
	}
	return r.clock.Now().Add(max(time.Duration(*seconds*float64(time.Second)), windowWakeGap)), nil
}

func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) (time.Time, error) {
	progress, err := r.refreshGitHubReadinessPass(ctx, r.readiness)
	var next time.Time
	if len(progress.waits) != 0 {
		next = r.clock.Now().Add(windowReadinessRetryAfter)
	}
	if progress.more || progress.resumeRepo != "" {
		next = r.clock.Now().Add(windowWakeGap)
	}
	return next, err
}

func (r *WindowReconcile) refreshGitHubReadinessPass(ctx context.Context, repos []string) (readinessRepairProgress, error) {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeoutCause(outer, windowPassTimeout, errReadinessRepairBudget)
	defer cancel()
	writes, stopWrites := r.clock.WithTimeout(outer, windowPassTimeout+2*time.Second)
	defer stopWrites()
	ctx = context.WithValue(ctx, readinessWriteContextKey{}, writes)
	cost := windowPassCost{lane: githubapp.GraphQLTargeted, queryShare: windowReadinessEventShare}
	var errs []error
	var progress readinessRepairProgress
	for i, full := range repos {
		if outer.Err() != nil {
			break
		}
		if ctx.Err() != nil {
			progress.resumeRepo = full
			break
		}
		selected := r.clock.Now()
		more, waits, err := r.repairReadinessRepository(ctx, full, &cost)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", full, err))
		}
		if outer.Err() != nil {
			break
		}
		if errors.Is(context.Cause(ctx), errReadinessRepairBudget) && (err != nil || more) {
			if i == 0 && len(r.readiness) > 1 {
				progress.exhausted = full
				i++
			}
			if i < len(repos) {
				progress.resumeRepo = repos[i]
			}
			break
		}
		if waits {
			progress.waits = append(progress.waits, full)
		} else if readinessPassNeedsBackoff(err) {
			progress.blocked = append(progress.blocked, full)
			if progress.blockedSince == nil {
				progress.blockedSince = make(map[string]time.Time)
			}
			progress.blockedSince[full] = selected
		} else {
			progress.served = append(progress.served, full)
			progress.more = progress.more || more
		}
	}
	r.logUnread(&cost)
	if requests := cost.requests.Counts(); len(requests) > 0 {
		r.logger.Info("dispatch: merge window readiness repair requests", "failed", len(errs),
			"queries", cost.queries, "points", cost.points, "requests", requests)
	}
	if failure := readinessReadFailed(&cost); failure != nil {
		errs = append(errs, failure)
	}
	return progress, errors.Join(errs...)
}

func (r *WindowReconcile) repairReadinessRepository(ctx context.Context, full string, cost *windowPassCost) (more, waits bool, err error) {
	repo, err := settingRepo(full)
	if err != nil {
		return false, false, err
	}
	rows, err := r.pool.Query(ctx, windowReadinessDue+`
		select number, trunk, head_sha, base_ref, base_sha, light, landing from due where due_at <= statement_timestamp()
		order by landing desc, head_repair_at nulls first, read_at nulls first, number limit $5`,
		[]string{full}, windowReadinessRetry, windowReadinessRefusedRetry, windowColdReadAge, windowRepairReads+1)
	if err != nil {
		return false, false, err
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessRepair, error) {
		var p windowReadinessRepair
		err := row.Scan(&p.number, &p.trunk, &p.head, &p.baseRef, &p.baseSHA, &p.light, &p.landing)
		return p, err
	})
	if err != nil || len(due) == 0 {
		return false, false, err
	}
	if due[0].trunk == "" {
		r.warnReadinessWait(full)
		return false, true, nil
	}
	r.endReadinessWait(full)
	n := min(len(due), windowRepairReads)
	var numbers [windowRepairReads]int
	repairs := make(map[int]windowReadinessRepair, n)
	for i, p := range due[:n] {
		numbers[i], repairs[p.number] = p.number, p
	}
	scope, err := r.readinessRepo(ctx, repo, due[0].trunk, numbers[:n])
	if err != nil {
		return false, false, err
	}
	for number := range scope.taskSubjects {
		if held, ok := repairs[number]; ok && held.light {
			held.light = false
			repairs[number] = held
		}
	}
	ctx = cost.requests.Observe(ctx, repo.full)
	if slices.ContainsFunc(numbers[:n], func(number int) bool { return !repairs[number].light }) {
		r.readinessRulesFirst(ctx, scope, numbers[:n], cost)
	}
	var errs []error
	var missed []windowReadinessMiss
	hold := func(err error) error {
		if len(missed) == 0 {
			return err
		}
		writes := readinessWriteContext(ctx)
		holds := []error{err}
		for _, miss := range missed {
			if errors.Is(context.Cause(writes), context.DeadlineExceeded) {
				var cancel context.CancelFunc
				writes, cancel = r.clock.WithTimeout(context.WithoutCancel(writes), windowReadinessStampTimeout)
				defer cancel()
			}
			holds = append(holds, r.reserveReadinessHeadRepair(writes, repo.full, miss.repair, miss.started, false))
		}
		return errors.Join(holds...)
	}
	for start := 0; start < n; start += windowReadinessCheckBatch {
		if err := ctx.Err(); err != nil {
			return false, false, hold(errors.Join(errors.Join(errs...), err))
		}
		end := min(n, start+windowReadinessCheckBatch)
		batchMissed, err := r.readReadinessRepairs(ctx, scope, numbers[start:end], repairs, cost)
		missed = append(missed, batchMissed...)
		if err != nil {
			errs = append(errs, err)
			if readinessPassNeedsBackoff(err) {
				return false, false, hold(errors.Join(errs...))
			}
		}
	}
	return len(due) > n, false, hold(errors.Join(errs...))
}

type windowReadinessMiss struct {
	repair  windowReadinessRepair
	started time.Time
}

func (r *WindowReconcile) readReadinessRepairs(ctx context.Context, repo windowReadinessRepo, numbers []int,
	repairs map[int]windowReadinessRepair, cost *windowPassCost) ([]windowReadinessMiss, error) {
	started, err := r.windowClock(ctx)
	if err != nil {
		return nil, err
	}
	uncovered, batchErr := r.readTargetedReadinessBatch(ctx, repo, numbers, repairs, cost)
	var missed []windowReadinessMiss
	for _, number := range numbers {
		if _, miss := uncovered[number]; miss {
			missed = append(missed, windowReadinessMiss{repair: repairs[number], started: started})
		}
	}
	if batchErr != nil {
		return missed, batchErr
	}
	if ctx.Err() != nil && len(uncovered) != 0 {
		return missed, ctx.Err()
	}
	return missed, readinessCoverageError(uncovered)
}

func (r *WindowReconcile) readTargetedReadinessBatch(ctx context.Context, repo windowReadinessRepo, numbers []int,
	repairs map[int]windowReadinessRepair, cost *windowPassCost) (map[int]error, error) {
	missing, late, err := r.readTargetedReadinessFacts(ctx, repo, numbers, repairs, cost)
	if err != nil || len(late) == 0 {
		return missing, err
	}
	again, still, err := r.readTargetedReadinessFacts(ctx, repo, late, repairs, cost)
	maps.Copy(missing, again)
	for _, n := range still {
		missing[n] = fmt.Errorf("the rules #%d's facts answer could not be read before them", n)
	}
	return missing, err
}

func (r *WindowReconcile) readTargetedReadinessFacts(ctx context.Context, repo windowReadinessRepo, numbers []int,
	repairs map[int]windowReadinessRepair, cost *windowPassCost) (map[int]error, []int, error) {
	pulls, started, err := r.queryReadinessBatch(ctx, repo.windowRepo, numbers, repairs, cost)
	if err != nil {
		return nil, nil, err
	}
	observations := make([]windowReadinessSubject, 0, len(numbers))
	missing := map[int]error{}
	var late []int
	repaired := false
	var confirmationErr error
	for _, number := range numbers {
		p, held := pulls[number], repairs[number]
		if p == nil || p.State != "OPEN" || p.Head != held.head || p.BaseRef != held.baseRef {
			if p == nil {
				missing[number] = fmt.Errorf("the batch did not answer #%d", number)
				continue
			}
			if !repo.canRepairHead(*p) {
				missing[number] = fmt.Errorf("the batch did not answer the state, head and base of #%d", number)
				continue
			}
			if confirmationErr != nil {
				continue
			}
			current, sent, err := r.repairReadinessHead(ctx, repo, *p, started, cost)
			if sent {
				if writeErr := r.reserveReadinessHeadRepair(readinessWriteContext(ctx), repo.full, held, started, true); writeErr != nil {
					confirmationErr = errors.Join(err, writeErr)
					continue
				}
			}
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil || !sent || errors.Is(err, errReadinessHeadNotStored) {
				confirmationErr = errors.Join(err, ctx.Err())
				continue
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
		if ref := windowReadinessRulesRef(*p); ref != "" && !held.light && (repo.candidate(*p) || repo.readsReviewCheckPolicy(*p)) {
			if _, read := cost.readinessRules[windowReadinessRuleKey{repo.full, ref}]; !read {
				r.readinessRules(ctx, repo, ref, cost)
				late = append(late, number)
				continue
			}
		}
		observations = append(observations, windowReadinessSubject{pull: *p, started: started})
	}
	if repaired {
		current, err := r.readinessRepo(readinessWriteContext(ctx), repo.windowRepo, repo.trunk, numbers)
		if err != nil {
			return missing, late, err
		}
		repo.taskSubjects = current.taskSubjects
	}
	var full []int
	var fullRefs []string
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
		if held.baseRef != p.BaseRef {
			held.baseSHA = ""
		}
		held.light, held.head, held.baseRef = false, p.Head, p.BaseRef
		fullRepairs[p.Number] = held
		full = append(full, p.Number)
		if ref := windowReadinessRulesRef(p); ref != "" {
			fullRefs = append(fullRefs, ref)
		}
		return true
	})
	repo.repairs = repairs
	uncovered, err := r.storeReadinessSubjects(ctx, repo, observations, cost)
	maps.Copy(missing, uncovered)
	err = errors.Join(confirmationErr, err)
	if err == nil && len(full) != 0 {
		if err = ctx.Err(); err == nil {
			for _, ref := range fullRefs {
				r.readinessRules(ctx, repo, ref, cost)
			}
			uncovered, err = r.readTargetedReadinessBatch(ctx, repo, full, fullRepairs, cost)
			maps.Copy(missing, uncovered)
		}
	}
	return missing, late, err
}

func (r *WindowReconcile) reserveReadinessHeadRepair(ctx context.Context, repo string, held windowReadinessRepair, started time.Time, sent bool) error {
	holding, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	tag, err := duty.ExecFenced(ctx, r.pool, `
		insert into pull_request_window_facts as f (repo, number, head_sha, github_readiness_fence)
		values ($1, $2, $3, jsonb_build_object('head_repair_at', $4::timestamptz,
			'head_repair_head', $3::text, 'head_repair_base_ref', $5::text, 'head_repair_base_sha', $6::text,
			'head_repair_sent', $7::boolean, 'head_repair_held_at', $8::timestamptz))
		on conflict (repo, number) do update
		set github_readiness_fence = coalesce(f.github_readiness_fence, '{}') || excluded.github_readiness_fence
		where coalesce((f.github_readiness_fence->>'head_repair_at')::timestamptz, '-infinity') < $4
			and not coalesce(
				(f.github_readiness->>'read_at')::timestamptz > $4
				and f.github_readiness->>'head' = $3 and f.github_readiness->>'base_ref' = $5
				and f.github_readiness_fence->>'incomplete' is distinct from 'true', false)`,
		repo, held.number, held.head, started, held.baseRef, held.baseSHA, sent, holding)
	if err == nil && tag.RowsAffected() != 0 {
		r.heardReadinessAsked(held.number, holding)
	}
	return err
}

var errReadinessHeadNotStored = errors.New("the confirmed head of the pull request was not stored")

func (r *WindowReconcile) repairReadinessHead(ctx context.Context, repo windowReadinessRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, bool, error) {
	repositoryID, repoErr := p.Repository.DatabaseID.Int64()
	pullID, pullErr := p.PullDatabaseID.Int64()
	var sent bool
	mode := headReadMode{ownPullRequest: true, readinessReadAt: &started, payloadSent: &sent, accept: func(rest PullRequestHead) bool {
		return rest.Number == p.Number && strings.EqualFold(rest.State, p.State) &&
			(repoErr != nil || repositoryID <= 0 || rest.PullRepositoryID == repositoryID) &&
			(pullErr != nil || pullID <= 0 || rest.PullRequestID == pullID) &&
			(rest.State != "open" || rest.HeadSHA == p.Head && rest.BaseRef == p.BaseRef)
	}}
	read, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, nil,
		repo.gitHubName(), p.Number, started, mode)
	if err != nil || !read.answered {
		if read.notStored {
			err = fmt.Errorf("%w: %w", errReadinessHeadNotStored, err)
		}
		return false, sent, errors.Join(err, read.refusal)
	}
	var current bool
	err = r.pool.QueryRow(readinessWriteContext(ctx), `
		select coalesce((select upper(state) = $3
			and (state <> 'open' or head_sha = $4 and base_ref = $5)
		from pull_request_heads h where lower(h.repo) = $1 and h.number = $2
		order by `+windowReadinessHeadOrder+` limit 1), false)`,
		repo.full, p.Number, p.State, p.Head, p.BaseRef).Scan(&current)
	if current {
		cost.headsRepaired++
	}
	return current, sent, err
}

func (r *WindowReconcile) warnReadinessWait(full string) {
	r.readinessWaitMu.Lock()
	defer r.readinessWaitMu.Unlock()
	now := r.clock.Now()
	if warned, ok := r.readinessWaitWarned[full]; ok && now.Before(warned.Add(windowReadinessRetryAfter)) {
		return
	}
	if r.readinessWaitWarned == nil {
		r.readinessWaitWarned = make(map[string]time.Time)
	}
	r.readinessWaitWarned[full] = now
	r.logger.Warn("dispatch: merge window readiness repair waits for the window's first read of the repository", "repo", full)
}

func (r *WindowReconcile) endReadinessWait(full string) {
	r.readinessWaitMu.Lock()
	defer r.readinessWaitMu.Unlock()
	delete(r.readinessWaitWarned, full)
}

func readinessReadFailed(cost *windowPassCost) error {
	pulls := slices.SortedFunc(maps.Keys(cost.unread), func(a, b PullRequestKey) int {
		return cmp.Or(strings.Compare(a.Repo, b.Repo), cmp.Compare(a.Number, b.Number))
	})
	for _, pull := range pulls {
		for _, fact := range slices.Sorted(maps.Keys(cost.unread[pull])) {
			cause := cost.unread[pull][fact]
			if !errors.As(cause.err, new(windowReadFailure)) {
				continue
			}
			return readinessUnreadFailure{pull: pull, fact: fact, cause: cause}
		}
	}
	return nil
}

type readinessUnreadFailure struct {
	pull  PullRequestKey
	fact  string
	cause windowUnreadCause
}

func (f readinessUnreadFailure) Error() string {
	text := fmt.Sprintf("%s#%d %s: %s", f.pull.Repo, f.pull.Number, f.fact, f.cause.message)
	for i := 0; i+1 < len(f.cause.fields); i += 2 {
		if f.cause.fields[i] == "upstream_status" {
			return fmt.Sprintf("%s (GitHub answered %v)", text, f.cause.fields[i+1])
		}
	}
	return text
}

func (f readinessUnreadFailure) Unwrap() error { return f.cause.err }

func readinessIncompleteOnly(err error) bool {
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		inner := e.Unwrap()
		for _, err := range inner {
			if !readinessIncompleteOnly(err) {
				return false
			}
		}
		return len(inner) != 0
	case interface{ Unwrap() error }:
		return readinessIncompleteOnly(e.Unwrap())
	}
	return errors.Is(err, errReadinessIncomplete)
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
		  and (f.github_readiness_invalidated_at >= (f.github_readiness->>'read_at')::timestamptz
		       or (f.github_readiness->>'read_at')::timestamptz <= clock_timestamp() - make_interval(secs => $3))
		  and exists (
			select from workflow_run_reports r
			join issues i on i.key = r.issue_key and i.closed_at is null
			join workflow_run_launches l using (issue_key, run_id, launch)
			join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
			join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key
			    and (s.attempt = a.id or s.attempt is null and s.result_attempt = a.id)
			cross join lateral (
				select coalesce(nullif(a.task->>'type', ''), a.task->'launch_role_types'->>(l.launch::text)) as kind
			) task_type
			where r.issue_key = coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end)
			  and r.task_decision = 'waiting' and r.verdict = 'pass' and r.state in ('accepted', 'applied')
			  and r.commit_id = h.head_sha and r.commit_id = l.placement->>'revision'
			  and lower(l.placement->>'repository') = f.repo
			  and coalesce(l.placement->>'pull_request', '0') in ('0', f.number::text)
			  and (not l.retired or s.attempt is null) and s.closed_at is null and not s.cancelled
			  and (a.task->>'role' = 'reviewer' or task_type.kind in ('review', 'reviewing')
			       or (a.task->'attests' not in ('[]'::jsonb, 'null'::jsonb) and
			           (a.task->>'role' in ('implementer', 'joiner') or task_type.kind in ('implementation', 'joining'))))
			  and coalesce(a.task->>'role', '') not in ('acceptance', 'tester')
			  and task_type.kind is distinct from 'testing')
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
