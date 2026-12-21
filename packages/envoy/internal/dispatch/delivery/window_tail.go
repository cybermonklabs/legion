package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// WindowTail is the one removal of the tail of a repository's merge queue that comes when a queue
// cap first applies to it (mergewindow.TailRemovals), as ReadWindowTail reads it: what the plan
// was made from and when, and the entries it lists. `envoy-dispatch merge-window-tail` prints it
// and GET /api/v1/merge-window/repos/{owner}/{name}/tail answers it.
type WindowTail struct {
	// Repo is the repository, owner/name in lower case.
	Repo string `json:"repo"`
	// QueueReadAt is when the read of the merge queue the plan was made from began, nil where no
	// read of it is recorded.
	QueueReadAt *time.Time `json:"queue_read_at"`
	// GitHubReadAt is when the last complete readiness sweep began, nil where none is recorded.
	GitHubReadAt *time.Time `json:"github_read_at"`
	// MadeAt is when the plan was made, the moment the window's bounds on those reads are judged
	// from.
	MadeAt time.Time `json:"made_at"`
	// QueueEntries is how many entries the recorded queue holds, and QueueCap the repository's
	// effective cap, 0 where none is configured or the recorded base-branch required checks do not
	// include the exact name merge-window.
	QueueEntries int `json:"queue_entries"`
	QueueCap     int `json:"queue_cap"`
	// Refused is why the plan lists nothing, "" where it lists.
	Refused string `json:"refused"`
	// Building is each entry whose merge group GitHub is building, front first, and Remove each
	// entry to take out of the queue, tail first, the order to dequeue them in; each [] where
	// there is none, and both [] where the plan lists nothing.
	Building []TailEntry `json:"building"`
	Remove   []TailEntry `json:"remove"`
}

// TailEntry is one entry of a WindowTail's lists: its place in the queue, 1 at the front, and the
// entry as the queue read recorded it.
type TailEntry struct {
	Place int `json:"place"`
	// Number is the entry's pull request, 0 for an entry GitHub names no pull request for.
	Number int    `json:"number"`
	Head   string `json:"head"`
	// Group is the head commit of the merge group GitHub builds for the entry, "" where the read
	// recorded none.
	Group string `json:"group"`
	// State is the entry's state as GitHub names it, QUEUED for one it builds no merge group for.
	State string `json:"state"`
	// AgainstHeld is whether the entry was put in the queue against a held verdict of the window.
	AgainstHeld bool `json:"against_held"`
}

// ReadWindowTail plans the one removal of repo's queue tail (mergewindow.TailRemovals) at now,
// with repo's effective cap from caps and its recorded base-branch required checks (QueueCaps.Apply),
// from the window's facts ReadWindow reads in one read-only REPEATABLE READ transaction, as
// LoadWindowSnapshot reads them: one snapshot of the database for every statement of the read.
// With no configured cap, or without the exact name merge-window in those required checks, the
// effective cap is 0 and the plan lists no removal. It writes nothing and dequeues nothing.
func ReadWindowTail(ctx context.Context, db windowStore, repo string, caps mergewindow.QueueCaps, now time.Time) (WindowTail, error) {
	tx, err := db.BeginTx(ctx, windowSnapshotTx)
	if err != nil {
		return WindowTail{}, fmt.Errorf("open the read-only transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	read, err := readWindow(ctx, tx, windowTailPullRequests, repo, mergewindow.ApprovalCheck{}, false, true)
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
	if read.Repository != nil && read.Repository.GitHubReadinessCompleteAt != nil {
		at := read.Repository.GitHubReadinessCompleteAt.UTC()
		tail.GitHubReadAt = &at
	}
	return tail, nil
}

// tailEntries is places as a WindowTail lists them, in their order, and [] where there is none.
func tailEntries(places []mergewindow.QueuePlace) []TailEntry {
	entries := make([]TailEntry, 0, len(places))
	for _, p := range places {
		entries = append(entries, TailEntry{Place: p.Place, Number: p.Number, Head: p.Head, Group: p.Group, State: p.State, AgainstHeld: p.AgainstHeld})
	}
	return entries
}
