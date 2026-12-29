package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type WindowTail struct {
	Repo         string      `json:"repo"`
	QueueReadAt  *time.Time  `json:"queue_read_at"`
	GitHubReadAt *time.Time  `json:"github_read_at"`
	MadeAt       time.Time   `json:"made_at"`
	QueueEntries int         `json:"queue_entries"`
	QueueCap     int         `json:"queue_cap"`
	Refused      string      `json:"refused"`
	Building     []TailEntry `json:"building"`
	Remove       []TailEntry `json:"remove"`
}

type TailEntry struct {
	Place       int    `json:"place"`
	Number      int    `json:"number"`
	Head        string `json:"head"`
	Group       string `json:"group"`
	State       string `json:"state"`
	AgainstHeld bool   `json:"against_held"`
}

// WindowQueue is a recorded read of a repository's merge queue, front first. ReadAt is nil before its first read.
type WindowQueue struct {
	ReadAt  *time.Time
	Entries []mergewindow.QueueEntry
}

// ReadWindowQueue reads the newest complete queue for an already-admitted repository in q's snapshot.
func ReadWindowQueue(ctx context.Context, q store.Queryer, repo string) (WindowQueue, error) {
	var queue WindowQueue
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsMergeReports, func(q store.Queryer) error {
		var at time.Time
		var entries []windowQueueEntry
		err := q.QueryRow(ctx, `select read_at,entries from merge_bot_queue_reads
			where repo=$1 and entries is not null order by read_at desc limit 1`, repo).Scan(&at, &entries)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		queue.ReadAt = &at
		queue.Entries = make([]mergewindow.QueueEntry, len(entries))
		for i, entry := range entries {
			queue.Entries[i] = mergewindow.QueueEntry{Number: entry.Number, Position: entry.Position, Head: entry.Head,
				Group: entry.Group, State: entry.State, AgainstHeld: entry.AgainstHeld}
		}
		return nil
	})
	if err != nil {
		return WindowQueue{}, fmt.Errorf("read the merge queue of %s: %w", repo, err)
	}
	return queue, nil
}

func ReadWindowTail(ctx context.Context, db windowStore, repo string, caps mergewindow.QueueCaps, now time.Time) (WindowTail, error) {
	tx, err := db.BeginTx(ctx, windowSnapshotTx)
	if err != nil {
		return WindowTail{}, fmt.Errorf("open the read-only transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	return ReadWindowTailIn(ctx, tx, repo, caps, now)
}

// ReadWindowTailIn reads the tail in the snapshot held by q.
func ReadWindowTailIn(ctx context.Context, q store.Queryer, repo string, caps mergewindow.QueueCaps, now time.Time) (WindowTail, error) {
	queue, err := ReadWindowQueue(ctx, q, repo)
	if err != nil {
		return WindowTail{}, err
	}
	return ReadWindowTailOf(ctx, q, repo, queue, caps, now)
}

// ReadWindowTailOf plans from queue and the other window facts in q's snapshot. A zero WindowQueue is a never-read queue.
func ReadWindowTailOf(ctx context.Context, q store.Queryer, repo string, queue WindowQueue, caps mergewindow.QueueCaps, now time.Time) (WindowTail, error) {
	var read WindowRead
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsMergeReports, func(q store.Queryer) error {
		var err error
		read, err = readWindowBesideQueue(ctx, q, windowPullRequests, repo, mergewindow.ApprovalCheck{}, false)
		return err
	})
	if err != nil {
		return WindowTail{}, fmt.Errorf("read the window of %s: %w", repo, err)
	}
	read.Queue, read.QueueReadAt = queue.Entries, queue.ReadAt
	snapshot := caps.Apply(mergewindow.BuildSnapshot(WindowSnapshotInput(read, repo), now))
	plan := mergewindow.TailRemovals(snapshot)
	tail := WindowTail{
		Repo: repo, MadeAt: now.UTC(), QueueEntries: len(snapshot.Queue), QueueCap: snapshot.QueueCap,
		Refused: plan.Refused, Building: tailEntries(plan.Building), Remove: tailEntries(plan.Remove),
	}
	if read.QueueReadAt != nil {
		at := read.QueueReadAt.UTC()
		tail.QueueReadAt = &at
	}
	if read.Repository != nil {
		at := read.Repository.ReadAt.UTC()
		tail.GitHubReadAt = &at
	}
	return tail, nil
}

func tailEntries(places []mergewindow.QueuePlace) []TailEntry {
	entries := make([]TailEntry, 0, len(places))
	for _, p := range places {
		entries = append(entries, TailEntry{Place: p.Place, Number: p.Number, Head: p.Head, Group: p.Group, State: p.State, AgainstHeld: p.AgainstHeld})
	}
	return entries
}
