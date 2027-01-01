package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
			var next time.Time
			served := duty.Exclusive(ctx, r.logger, leases, windowReadinessRepairLease, time.Time{}, 0, func(ctx context.Context) {
				var err error
				next, err = r.refreshGitHubReadiness(ctx)
				if err != nil && ctx.Err() == nil {
					// An incomplete read leaves the facts it did not cover owed, and a later run or the
					// readiness sweep reads them again: only another failure is an ERROR.
					level := slog.LevelError
					if readinessIncompleteOnly(err) {
						level = slog.LevelWarn
					}
					r.logger.Log(ctx, level, "dispatch: merge window readiness repair", "error", err)
				}
			})
			if !served {
				return r.clock.Now().Add(windowWakeGap)
			}
			return next
		},
	})
	return ordinary
}

// refreshGitHubReadiness reads again the GitHub facts each repository owes, and answers when to run
// again: after windowWakeGap where more stays owed than one run reads, or a landing member's read
// did not cover it; after windowReadinessRetryAfter where a repository's facts are owed before the
// window's first complete read has stored its default branch; and never (zero) otherwise.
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
			// No pull request is a candidate without the trunk (windowReadinessRepo.candidate), so no
			// read could cover one: the facts stay owed until the window's read stores the trunk.
			r.logger.Warn("dispatch: merge window readiness repair waits for the window's first read of the repository",
				"repo", full)
			waits = true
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
	var next time.Time
	if waits {
		next = r.clock.Now().Add(windowReadinessRetryAfter)
	}
	if more {
		next = r.clock.Now().Add(windowWakeGap)
	}
	return next, errors.Join(errs...)
}

// readinessIncompleteOnly reports whether err holds nothing but errReadinessIncomplete: each error
// that it joins or wraps, at any depth, ends in errReadinessIncomplete.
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

// windowReadinessRetryAfter is how long the readiness repair waits to run again when it cannot read
// a repository's due facts yet: before the window's first complete read stores the repository's
// default branch, no pull request is a candidate (windowReadinessRepo.candidate), so a read could
// cover none of them.
const windowReadinessRetryAfter = time.Minute
