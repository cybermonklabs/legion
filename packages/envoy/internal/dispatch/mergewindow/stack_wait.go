package mergewindow

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func unreadStacksSince(s Snapshot, prior map[int]time.Time, now time.Time) map[int]time.Time {
	var stacks map[int]time.Time
	for _, p := range s.PullRequests {
		if stackReadNow(&p) {
			continue
		}
		if stacks == nil {
			stacks = map[int]time.Time{}
		}
		stacks[p.Number] = now
		if since, known := prior[p.Number]; known {
			stacks[p.Number] = since
		}
	}
	return stacks
}

func runningStacks(unread, prior map[int]time.Time) map[int]time.Time {
	var running map[int]time.Time
	for n, since := range unread {
		if _, known := prior[n]; known {
			if running == nil {
				running = map[int]time.Time{}
			}
			running[n] = since
		}
	}
	return running
}

type unreadStacks struct {
	Input string            `json:"input"`
	Since map[int]time.Time `json:"since"`
}

func (u unreadStacks) continuing(state passState) map[int]time.Time {
	if u.Input == "" || u.Input != state.pending && u.Input != state.completed {
		return nil
	}
	return u.Since
}

func storedUnreadStacks(ctx context.Context, lease *pgxpool.Conn, repo string) (unreadStacks, error) {
	var stored unreadStacks
	if err := lease.QueryRow(ctx, `select coalesce(unread_stacks, '{}') from merge_window_passes where repo = $1`, repo).Scan(&stored); err != nil &&
		!errors.Is(err, pgx.ErrNoRows) {
		return unreadStacks{}, err
	}
	return stored, nil
}

func endUnreadStacks(s Snapshot, since map[int]time.Time, now time.Time, wait time.Duration) (Snapshot, time.Time) {
	var wake time.Time
	s.PullRequests = slices.Clone(s.PullRequests)
	for k := range s.PullRequests {
		p := &s.PullRequests[k]
		p.StackUnreadEnded = false
		from, unread := since[p.Number]
		if !unread || stackReadNow(p) {
			continue
		}
		if end := from.Add(wait); now.Before(end) {
			wake = sooner(wake, end)
			continue
		}
		p.StackUnreadEnded = true
	}
	return s, wake
}
