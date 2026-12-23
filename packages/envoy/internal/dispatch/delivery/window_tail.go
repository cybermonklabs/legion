package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WindowTail is the one removal of the tail of a repository's merge queue that comes when a queue
// cap first applies to it (mergewindow.TailRemovals), as ReadWindowTail reads it: what the plan
// was made from and when, and the entries it lists. `envoy-dispatch merge-window-tail` prints it
// and GET /api/v1/merge-window/repos/{owner}/{name}/tail answers it.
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

// TailEntry is one entry of a WindowTail's lists: its place in the queue, 1 at the front, and the
// entry as the queue read recorded it.
type TailEntry struct {
	Place       int    `json:"place"`
	Number      int    `json:"number"`
	Head        string `json:"head"`
	Group       string `json:"group"`
	State       string `json:"state"`
	AgainstHeld bool   `json:"against_held"`
}

// ReadWindowTail plans the one removal of repo's queue tail (mergewindow.TailRemovals) at now,
// with repo's effective cap from caps and its recorded base-branch required checks (QueueCaps.Apply),
// from the window's facts ReadWindow reads in one read-only REPEATABLE READ transaction, as
// LoadWindowSnapshot reads them: one snapshot of the database for every statement of the read.
// With no configured cap, or without the exact name merge-window in those required checks, the
// effective cap is 0 and the plan lists no removal. It writes nothing and dequeues nothing.
func ReadWindowTail(ctx context.Context, db windowStore, repo string, caps mergewindow.QueueCaps, now time.Time) (WindowTail, error) {
	tx, err := store.SnapshotOn(ctx, db)
	if err != nil {
		return WindowTail{}, fmt.Errorf("open the read-only transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	read, err := ReadWindow(ctx, tx, repo)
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
