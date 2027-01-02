package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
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
// stayed uncovered or got no conflict result and whose asked time (retry_at) has come, and the landing
// members whose read is behind the base, answered at an older commit than it saw, or left their
// conflict unknown.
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
			or f.github_readiness->>'base_behind_read' = 'true'
			or f.github_readiness->>'conflict' = 'UNKNOWN'))`

const wakeReadinessRepairOfOpenedHead = `select pg_notify('` + MergeWindowRefreshChannel + `', '') where exists (
	select from merge_window_repositories w
	join pull_request_window_facts f on f.repo = w.repo and f.number = $2
	join pull_request_heads h on h.repo = $1 and h.number = $2 and h.state = 'open'
	where lower(w.repo) = lower($1) and f.github_readiness_fence->>'retry' = 'true')`

// splitReadinessWake gives each wake of wake to the ordinary loop, which it answers, and to the
// readiness repair it starts under leases, and each wake of evidence (cievents.WindowEvidenceChannel)
// to the readiness repair alone. A nil evidence gives none.
func (r *WindowReconcile) splitReadinessWake(ctx context.Context, leases duty.Leases, wake, evidence <-chan struct{}) <-chan struct{} {
	ordinary, readiness := make(chan struct{}, 1), make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-evidence:
				if !ok {
					evidence = nil
					continue
				}
				select {
				case readiness <- struct{}{}:
				default:
				}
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

// refreshGitHubReadiness first compares with the CI record the reads whose heads' CI evidence changed
// since it last compared them (compareReadinessWithCI), and makes those that are behind unread. It
// then reads again the GitHub facts each repository owes, and answers when to run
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
		if err := r.compareReadinessWithCI(ctx, full); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", full, err))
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

// compareReadinessWithCI compares with the CI record the readiness read of each open pull request of
// full whose read holds its head's checks and rules, while the CI lane serves, where the CI evidence
// generation of the read's head (ci_window_evidence_stamp) is above the one the repair last compared
// the read with (windowReadinessFence.CI). The CI intake and its replay raise that generation, and
// wake the repair (cievents.WindowEvidenceChannel), in the transaction that records the evidence, so
// neither a process that stops after that commit nor a replayed message leaves a read owed that no
// pass compares. Each comparison reads the record in a snapshot of its own (readWindowRecord) and
// then takes the facts row's lock alone (compareReadinessAt), in the repair, not in the CI intake.
func (r *WindowReconcile) compareReadinessWithCI(ctx context.Context, full string) error {
	if r.ci == nil {
		return nil
	}
	rows, err := r.pool.Query(ctx, `select f.number, f.github_readiness->>'head'
		from pull_request_window_facts f
		join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
		cross join lateral ci_window_evidence_stamp(f.repo, f.github_readiness->>'head') e
		where f.repo = $1 and jsonb_typeof(f.github_readiness->'head_checks') = 'object'
			and jsonb_typeof(f.github_readiness->'rules') = 'object' and (select serving from ci_lane_serving)
			and e.generation > case when f.github_readiness_fence->'ci'->>'head' = f.github_readiness->>'head'
				then coalesce((f.github_readiness_fence->'ci'->>'generation')::bigint, 0) else 0 end
		order by f.number`, full)
	if err != nil {
		return fmt.Errorf("select the readiness reads whose CI record changed: %w", err)
	}
	type compared struct {
		number int
		head   string
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (compared, error) {
		var c compared
		err := row.Scan(&c.number, &c.head)
		return c, err
	})
	if err != nil {
		return fmt.Errorf("select the readiness reads whose CI record changed: %w", err)
	}
	var errs []error
	for _, c := range owed {
		record, view, err := readWindowRecord(ctx, r.pool, r.ci, full, c.head, r.verdictAppID)
		if err == nil && record.Known {
			err = r.compareReadinessAt(ctx, full, c.number, c.head, view)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("compare the readiness read of #%d at %s with its CI record: %w", c.number, c.head, err))
		}
	}
	return errors.Join(errs...)
}

// compareReadinessAt compares the readiness read of pull request number of repo, where it still holds
// head, with view, the window's view of head's CI record, under the facts row's lock. Where the read
// is behind the view (readinessChecksNotBehind), it drops the read's head checks, makes the facts
// unread for the repair's read that follows, and wakes the merge window's evaluator, as a checks
// event of the main intake does (invalidateWindowReadiness). Either way it keeps view's generation
// as the one compared, unless a comparison kept the same or a later one first.
func (r *WindowReconcile) compareReadinessAt(ctx context.Context, repo string, number int, head string, view cievents.WindowChecks) error {
	var stamp struct {
		Generation int64 `json:"generation"`
	}
	if err := json.Unmarshal(view.Evidence, &stamp); err != nil {
		return fmt.Errorf("decode the evidence stamp of the CI record: %w", err)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var o *mergewindow.GitHubReadiness
	var fence *windowReadinessFence
	if err := tx.QueryRow(ctx, `select github_readiness, github_readiness_fence from pull_request_window_facts
		where repo = $1 and number = $2 and github_readiness->>'head' = $3 for update`, repo, number, head).Scan(&o, &fence); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if fence == nil {
		fence = &windowReadinessFence{Head: head}
	}
	if fence.CI != nil && fence.CI.Head == head && fence.CI.Generation >= stamp.Generation {
		return nil
	}
	fence.CI = &windowReadinessCIRead{Head: head, Generation: stamp.Generation}
	behind := o != nil && !readinessChecksNotBehind(o.HeadChecks, o.Rules, nil, encoded)
	if behind {
		o.HeadChecks = nil
	}
	if _, err := tx.Exec(ctx, `update pull_request_window_facts set github_readiness_fence = $4,
			github_readiness = case when $5 then $3 else github_readiness end,
			github_readiness_invalidated_at = case when $5 then clock_timestamp() else github_readiness_invalidated_at end
		where repo = $1 and number = $2`, repo, number, o, fence, behind); err != nil {
		return err
	}
	if behind {
		if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, mergewindow.MergeWindowChannel); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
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
