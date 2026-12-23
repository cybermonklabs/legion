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

// windowReadinessRepairLease is the targeted reader's lease, separate from both census leases.
const windowReadinessRepairLease = "merge-window-github-readiness-repair"

// windowReadinessLandingMembers is the set of tested heads in stagings still landing.
// Only their open pull requests at those same heads get priority in repair.
const windowReadinessLandingMembers = `select (member->>'number')::int as number, member->>'head' as head
	from merge_bot_stagings st cross join lateral jsonb_array_elements(st.members) member
	where st.repo = $1 and st.ended_at is null and st.verdict in ('passed', 'lands')`

// windowReadinessRepair names a pull request due for repair and its repository's trunk.
type windowReadinessRepair struct {
	number  int
	landing bool
	trunk   string
}

// splitReadinessWake gives the ordinary and targeted loops a coalesced copy of each wake.
// The targeted loop does not need the census lease, even while a census page is on the wire.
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

// refreshGitHubReadiness reads subjects by number, giving a staging's tested members the
// first batch after a base move. A targeted read does not advance repository completeness.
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
			// A tested member can still have a pending mergeability computation. Check for
			// it again on the targeted lane instead of waiting for the next census.
			more = more || batch[0].landing
		}
		more = more || len(due) > n
	}
	r.logUnread(&cost)
	return more, errors.Join(errs...)
}
