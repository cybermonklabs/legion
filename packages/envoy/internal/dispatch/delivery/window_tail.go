package delivery

import (
	"context"
	"fmt"
	"time"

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

func ReadWindowTail(ctx context.Context, db windowStore, repo string, caps mergewindow.QueueCaps, now time.Time) (WindowTail, error) {
	tx, err := db.BeginTx(ctx, windowSnapshotTx)
	if err != nil {
		return WindowTail{}, fmt.Errorf("open the read-only transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	return ReadWindowTailIn(ctx, tx, repo, caps, now)
}

// ReadWindowTailIn is ReadWindowTail through q, which holds the one snapshot its reads need, so a
// caller can read more of that snapshot beside the tail.
func ReadWindowTailIn(ctx context.Context, q store.Queryer, repo string, caps mergewindow.QueueCaps, now time.Time) (WindowTail, error) {
	read, err := ReadWindow(ctx, q, repo)
	if err != nil {
		return WindowTail{}, fmt.Errorf("read the window of %s: %w", repo, err)
	}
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
