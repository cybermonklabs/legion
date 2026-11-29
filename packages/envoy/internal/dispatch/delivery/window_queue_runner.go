package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	// windowReconcileLease is the lease every complete pass and every queue refresh runs under.
	windowReconcileLease = "merge-window-reconcile"
	// windowPassTimeout bounds one queue refresh: the 4 minutes a complete pass must stay within.
	windowPassTimeout = 4 * time.Minute
	// windowWakeGap is the least time from one queue refresh's start to the next one's, whatever
	// woke it: the moves of a busy queue fold into one read every two seconds.
	windowWakeGap = 2 * time.Second
)

// Run runs the reconcile until ctx ends, on this one goroutine and the one lease connection leases
// reserves for it, so the complete passes and the queue refreshes share one connection, one lease
// and one GraphQL pace (query, githubapp.GraphQLWait), and never run at once.
//
//   - A complete Pass at start and at each tick of WindowReconcileInterval, each under
//     duty.Exclusive with that period, as duty.RunLeased runs a loop: one process serves each
//     period however many run, and a process of the release before this one, which ran the pass
//     under the same lease name and period, shares the periods with it.
//   - Between them, on each wake (the hub's on MergeWindowQueueChannel, which a queue move
//     notifies, and which the hub also signals after each LISTEN), RefreshQueues under the same
//     lease with no period, no sooner than windowWakeGap after the last refresh began. A wake
//     during a pass or a refresh is kept, so a move a running read began too early for is read
//     after it. A refresh another process holds the lease for is tried again a gap later. A
//     refresh that fails is not tried again on its own: the next wake or the next complete pass
//     reads the queue.
func (r *WindowReconcile) Run(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	if r == nil || len(r.repos) == 0 {
		return
	}
	pass := func(ctx context.Context) {
		if err := r.Pass(ctx); err != nil {
			r.logger.Error("dispatch: merge window reconcile", "error", err)
		}
	}
	refresh := func(ctx context.Context) {
		if err := r.RefreshQueues(ctx); err != nil {
			r.logger.Error("dispatch: merge window queue refresh", "error", err)
		}
	}
	ticker := time.NewTicker(WindowReconcileInterval)
	defer ticker.Stop()
	duty.Exclusive(ctx, r.logger, leases, windowReconcileLease, time.Now(), WindowReconcileInterval, pass)
	var (
		owed      bool
		notBefore time.Time
		timer     *time.Timer
	)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		var fire <-chan time.Time
		if owed {
			if timer == nil {
				timer = time.NewTimer(time.Until(notBefore))
			} else {
				timer.Reset(time.Until(notBefore))
			}
			fire = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case due := <-ticker.C:
			duty.Exclusive(ctx, r.logger, leases, windowReconcileLease, due, WindowReconcileInterval, pass)
		case <-wake:
			owed = true
		case <-fire:
			started := time.Now()
			if duty.Exclusive(ctx, r.logger, leases, windowReconcileLease, time.Time{}, 0, refresh) {
				owed, notBefore = false, started.Add(windowWakeGap)
				continue
			}
			if ctx.Err() != nil {
				return
			}
			notBefore = time.Now().Add(duty.Jittered(windowWakeGap))
		}
	}
}

// RefreshQueues reads the merge queue of each repository of the reconcile that a queue move left
// due (pull_request_window_facts.queue_request), and nothing else: readQueue's read, which answers
// every move recorded before it began. A repository whose last refresh failed is not read again
// before its queue_retry_at, which the next complete pass clears. Run calls it under the lease; a
// caller that runs no Run, a test harness, may call it directly.
func (r *WindowReconcile) RefreshQueues(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, windowPassTimeout)
	defer cancel()
	var errs []error
	var cost windowPassCost
	for _, full := range r.repos {
		var due bool
		if err := r.pool.QueryRow(ctx, `
			select exists (select from pull_request_window_facts where repo = $1 and queue_request is not null)
			and not exists (select from pull_request_window_facts where repo = $1 and queue_retry_at > clock_timestamp())`, full).Scan(&due); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if !due {
			continue
		}
		owner, name, err := refs.SplitGitHubRepo(full)
		if err == nil {
			_, err = r.scanQueue(ctx, windowRepo{full: full, owner: owner, name: name}, &cost)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("merge window queue %s: %w", full, err))
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				break
			}
		}
	}
	if cost.queries > 0 {
		r.logger.Info("dispatch: merge window queue refresh", "failed", len(errs), "queries", cost.queries, "points", cost.points,
			"github_time", cost.github, "wait", cost.wait, "queue_entries_unread", cost.queueEntriesUnread)
	}
	return errors.Join(errs...)
}

// scanQueue is readQueue for a refresh. A read that fails marks the queue place of every row held
// as queued or waiting for a read unread, keeps each row's last answer, and holds the repository's
// refreshes off until the next complete pass, or GitHub's own wait after a rate limit if that is
// later.
func (r *WindowReconcile) scanQueue(ctx context.Context, repo windowRepo, cost *windowPassCost) (windowQueue, error) {
	read, err := r.readQueue(ctx, repo, cost)
	if err == nil {
		return read, nil
	}
	delay := WindowReconcileInterval
	if limit, limited := githubapp.AsRateLimit(err); limited {
		delay = max(delay, limit.Wait)
	}
	// A read cut short by its deadline still marks its rows; the write has a bound of its own.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, writeErr := r.pool.Exec(writeCtx, `
		update pull_request_window_facts
		set unread = `+unreadEdit("$2", "$3")+`,
			queue_retry_at = clock_timestamp() + $4::bigint * interval '1 millisecond'
		where repo = $1 and (queued or queue_request is not null)`,
		repo.full, windowNames(mergewindow.UnreadQueue), windowNames(), delay.Milliseconds())
	return read, errors.Join(err, writeErr)
}
