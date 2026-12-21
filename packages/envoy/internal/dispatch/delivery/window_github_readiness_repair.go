package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const windowReadinessRepairLease = "merge-window-github-readiness-repair"

// Split the wake, not the census. Both loops get a coalesced notification, and the bounded
// event read does not need the census's lease, even while a census page is still on the wire.
func (r *WindowReconcile) splitReadinessWake(ctx context.Context, leases duty.Leases, wake <-chan struct{}) <-chan struct{} {
	ordinary, readiness := make(chan struct{}, 1), make(chan struct{}, 1)
	go func() {
		defer close(ordinary)
		defer close(readiness)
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
	go duty.RunWoken(ctx, duty.WokenLoop{Wake: readiness, MinGap: windowWakeGap, Clock: r.clock,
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

// refreshGitHubReadiness reads the oldest event-invalidated subjects by name. Like the ordinary
// targeted repair it advances no repository completeness clock, even when it answers every debt.
func (r *WindowReconcile) refreshGitHubReadiness(ctx context.Context) (bool, error) {
	ctx, cancel := r.clock.WithTimeout(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), windowPassTimeout)
	defer cancel()
	var cost windowPassCost
	var errs []error
	more := false
	for _, full := range r.repos {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rows, err := r.pool.Query(ctx, `select f.number from pull_request_window_facts f
			join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			where f.repo = $1 and f.github_readiness_invalidated_at >= (f.github_readiness->>'read_at')::timestamptz
			order by f.github_readiness_invalidated_at, f.number limit $2`, full, windowRepairReads+1)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(numbers) == 0 {
			continue
		}
		started, err := r.windowClock(ctx)
		if err != nil {
			return false, errors.Join(append(errs, err)...)
		}
		n := min(len(numbers), windowRepairReads)
		if err := r.readDirect(cost.requests.Observe(ctx, repo.full), repo, numbers[:n], &cost); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", full, err))
			continue
		}
		if err := r.endWindowRepairs(ctx, full, numbers[:n], started); err != nil {
			errs = append(errs, err)
		}
		more = more || len(numbers) > n
	}
	return more, errors.Join(errs...)
}
