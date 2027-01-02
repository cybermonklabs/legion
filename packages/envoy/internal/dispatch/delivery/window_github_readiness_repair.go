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

const windowReadinessLandingMembers = `select (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = $1 and st.ended_at is null and st.verdict in ('passed', 'lands')`

type windowReadinessRepair struct {
	number int
	trunk  string
	due    bool
}

// windowReadinessDue selects, with its columns number, landing, trunk, read_at, due and
// unanswered_until, the facts rows of repository $1 that the readiness repair owes a read at $2 or
// that wait for one. Owed are the open pull requests whose facts an invalidation or a ruleset wake
// made unread, and those whose read stayed uncovered or got no conflict result, or that wait as a
// landing member, and whose asked time (retry_at) has come. A landing member is owed too where its
// conflict is unknown, its read is behind the base or it answered at another commit than the
// default branch's head, but after a read that left it so at its head, target branch and base, with
// no move of the default branch since, it waits for the asked time of that read
// (windowLandingRetry). A row whose last read GitHub did not answer at its head waits for
// unanswered_until (windowUnansweredRetry) unless an invalidation, a ruleset wake or, for a landing
// member, a move of the default branch came after that read. due marks the rows owed and not
// waiting; the others, which are read where they take a spare place of a batch, have due false, and
// unanswered_until where only that wait holds them.
const windowReadinessDue = `with landing as (` + windowReadinessLandingMembers + `)
	select f.number, l.number is not null as landing, coalesce(w.default_branch, '') as trunk, r.read_at,
		(o.owed or o.landing_owed and not o.landing_waits) and not o.unanswered_waits as due,
		case when (o.owed or o.landing_owed and not o.landing_waits) and o.unanswered_waits
			then (f.github_readiness_fence->>'unanswered_until')::timestamptz end as unanswered_until
	from pull_request_window_facts f
	join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
	left join merge_window_repositories w on w.repo = f.repo
	left join landing l on l.number = f.number and l.head = h.head_sha
	cross join lateral (select (f.github_readiness->>'read_at')::timestamptz as read_at,
		(select max(p.recorded_at) from merge_window_readiness_policy_fences p where p.repo = f.repo) as policy_at,
		(f.github_readiness_fence->>'unanswered_read')::timestamptz as unanswered_read,
		coalesce(l.number is not null and h.base_ref = w.default_branch, false) as landing_trunk) r
	cross join lateral (select
		coalesce(f.github_readiness_invalidated_at >= coalesce(r.read_at, '-infinity')
			or r.policy_at >= coalesce(r.read_at, '-infinity')
			or f.github_readiness_fence->>'retry' = 'true'
				and coalesce((f.github_readiness_fence->>'retry_at')::timestamptz, '-infinity') <= $2, false) as owed,
		coalesce(r.landing_trunk and (f.github_readiness->>'conflict' = 'UNKNOWN'
			or f.github_readiness->>'base' is distinct from w.base_sha
			or f.github_readiness->>'base_behind_read' = 'true'), false) as landing_owed,
		coalesce((f.github_readiness_fence->>'landing_owed')::int > 0
			and f.github_readiness_fence->>'head' = h.head_sha
			and f.github_readiness->>'head' = h.head_sha
			and f.github_readiness->>'base_ref' = h.base_ref
			and not coalesce(w.base_moved_at > r.read_at, false), false) as landing_waits,
		coalesce((f.github_readiness_fence->>'unanswered')::int > 0
			and f.github_readiness_fence->>'unanswered_head' = h.head_sha
			and (f.github_readiness_fence->>'unanswered_until')::timestamptz > $2
			and not coalesce(f.github_readiness_invalidated_at > r.unanswered_read, false)
			and not coalesce(r.policy_at > r.unanswered_read, false)
			and not (r.landing_trunk and coalesce(w.base_moved_at > r.unanswered_read, false)), false) as unanswered_waits) o
	where f.repo = $1 and (o.owed or o.landing_owed)`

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
					level := slog.LevelError
					if readinessIncompleteOnly(err) {
						level = slog.LevelWarn
					}
					r.logger.Log(ctx, level, "dispatch: merge window readiness repair", "error", err)
				}
			})
			soon := r.clock.Now().Add(windowWakeGap)
			if !served || !next.IsZero() && next.Before(soon) {
				return soon
			}
			return next
		},
	})
	return ordinary
}

// refreshGitHubReadiness reads again the GitHub facts each repository owes, and answers when to run
// again: soon where more stays owed than one run reads, or a landing member it read stays owed; at
// the end of the settle margin of a ruleset wake (mergewindow.RulesSettle) where one waits for it,
// since no read stores facts until then (storeReadinessSubject); at the earliest time a pull request
// asked for (Retry) whose read stayed uncovered after an invalidation, got no conflict result or
// left a landing member owed, whose facts stay owed with no wake to come, later after each such read
// in a row (windowReadinessRetry, windowConflictRetry, windowLandingRetry), or whose read GitHub did
// not answer (windowUnansweredRetry); windowReadinessRetryAfter after a run that failed, or whose
// read of facts it owes stored nothing; and never (zero) where nothing is owed. Rows that wait for
// their time take the spare places of the last batch a run sends for the owed ones, and cause no
// batch themselves.
func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) (time.Time, error) {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	cost := windowPassCost{lane: githubapp.GraphQLTargeted, queryShare: windowReadinessEventShare}
	var errs []error
	more, waits := false, false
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
		rows, err := r.pool.Query(ctx, `select number, trunk, due from (`+windowReadinessDue+`) d
			order by due desc, landing desc, read_at nulls first, number limit $3`, full, now, windowRepairReads+1)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowReadinessRepair, error) {
			var p windowReadinessRepair
			err := row.Scan(&p.number, &p.trunk, &p.due)
			return p, err
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		ready := slices.IndexFunc(due, func(p windowReadinessRepair) bool { return !p.due })
		if ready < 0 {
			ready = len(due)
		}
		n := min(len(due), windowRepairReads, (ready+windowReadinessCheckBatch-1)/windowReadinessCheckBatch*windowReadinessCheckBatch)
		if n == 0 {
			if err := r.readinessRetryAt(ctx, full, now, &settleAt); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if due[0].trunk == "" {
			r.warnReadinessWait(full)
			waits = true
			continue
		}
		r.endReadinessWait(full)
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
		sent := 0
		for start := 0; start < n; start += windowReadinessCheckBatch {
			end := min(n, start+windowReadinessCheckBatch)
			uncovered, err := r.readReadinessBatch(cost.requests.Observe(ctx, repo.full), scope, numbers[start:end], nil, &cost)
			if err == nil {
				err = readinessCoverageError(uncovered)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", full, err))
				if errors.Is(err, errReadinessIncomplete) {
					sent = end
					continue
				}
				break
			}
			sent = end
		}
		more = more || ready > windowRepairReads
		if err := r.readinessRetryAt(ctx, full, now, &settleAt); err != nil {
			errs = append(errs, err)
		}
		// A read that stored nothing, as where a check landed during the read, leaves its facts due
		// with no later asked time and no count of reads to wait by: the repair runs again one wake
		// gap later for a landing member it read, and windowReadinessRetryAfter later for others.
		// One that GitHub did not answer waits for its own time.
		var owed, landing bool
		if err := r.pool.QueryRow(ctx, `select coalesce(bool_or(d.due), false), coalesce(bool_or(d.due and d.landing and d.number = any($3)), false)
			from (`+windowReadinessDue+`) d`, full, now, numbers[:sent]).Scan(&owed, &landing); err != nil {
			errs = append(errs, err)
		} else if owed {
			settleAt = earlierOf(settleAt, r.clock.Now().Add(windowReadinessRetryAfter))
		}
		more = more || landing
	}
	r.logUnread(&cost)
	if waits {
		settleAt = earlierOf(settleAt, r.clock.Now().Add(windowReadinessRetryAfter))
	}
	if more {
		settleAt = earlierOf(settleAt, r.clock.Now().Add(windowWakeGap))
	}
	if slices.ContainsFunc(errs, func(err error) bool { return !errors.Is(err, errReadinessIncomplete) }) {
		settleAt = earlierOf(settleAt, r.clock.Now().Add(windowReadinessRetryAfter))
	}
	if failure := readinessReadFailed(&cost); failure != nil {
		errs = append(errs, failure)
	}
	return settleAt, errors.Join(errs...)
}

// readinessRetryAt moves settleAt to the earliest time after since, the time the run selected the
// facts it owes by, that an open pull request of full whose read stayed uncovered after an
// invalidation, or got no conflict result, asked to be read again (windowReadinessFence.RetryAt), or
// that one whose read GitHub did not answer waits for (windowReadinessFence.UnansweredUntil). A
// time not after since was due at the selection: the run read that pull request, or it stays due
// (windowReadinessRetryAfter, windowWakeGap).
func (r *WindowReconcile) readinessRetryAt(ctx context.Context, full string, since time.Time, settleAt *time.Time) error {
	var at *time.Time
	if err := r.pool.QueryRow(ctx, `select least((select min((f.github_readiness_fence->>'retry_at')::timestamptz)
		from pull_request_window_facts f
		join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
		where f.repo = $1 and f.github_readiness_fence->>'retry' = 'true'
			and (f.github_readiness_fence->>'retry_at')::timestamptz > $2),
		(select min(d.unanswered_until) from (`+windowReadinessDue+`) d))`, full, since).Scan(&at); err != nil {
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

// windowLandingRetry is how long the readiness repair waits to read again a landing pull request
// whose read left it owed (no conflict result, or one at another commit than the default branch's
// head), by the count of such reads in a row at the same head, target branch and base. GitHub sends
// no event when it finishes computing a test merge, so the repair asks: the first waits are the wake
// gap's, so an answer that comes within seconds is read when it would be without waits, and they
// double to a minute for one that takes longer.
var windowLandingRetry = retry.Backoff{Base: windowWakeGap, Cap: time.Minute}

// windowUnansweredRetry is how long the readiness repair waits to read again a pull request whose
// read GitHub did not answer, as where it left the pull request's alias out of the batch or failed
// it, by the count of such reads in a row at the same head.
var windowUnansweredRetry = retry.Backoff{Base: 30 * time.Second, Cap: 10 * time.Minute}

// windowReadinessRetryAfter is how long the readiness repair waits to run again after a run that
// failed, as where a query failed, or whose read of facts it owes stored nothing, as where a check
// landed during the read.
const windowReadinessRetryAfter = time.Minute

func earlierOf(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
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
	scope := windowReadinessRepo{windowRepo: repo, mergedReviews: make(map[int]*mergewindow.GitHubReadiness), wakesRepair: true}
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
