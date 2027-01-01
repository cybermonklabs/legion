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

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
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

func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) (time.Time, error) {
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	cost := windowPassCost{lane: githubapp.GraphQLTargeted, queryShare: windowReadinessEventShare}
	var errs []error
	more, waits := false, false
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
	if failure := readinessReadFailed(&cost); failure != nil {
		errs = append(errs, failure)
	}
	var next time.Time
	if waits {
		next = r.clock.Now().Add(windowReadinessRetryAfter)
	}
	if more {
		next = r.clock.Now().Add(windowWakeGap)
	}
	return next, errors.Join(errs...)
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

const windowReadinessRetryAfter = time.Minute
