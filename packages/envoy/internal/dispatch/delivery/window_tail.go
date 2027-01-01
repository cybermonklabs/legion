package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type WindowTail struct {
	Repo         string
	QueueReadAt  *time.Time
	GitHubReadAt *time.Time
	MadeAt       time.Time
	QueueEntries int
	QueueCap     int
	Refused      string
	Building     []mergewindow.QueuePlace
	Remove       []mergewindow.QueuePlace
}

func ReadWindowTail(ctx context.Context, db store.Snapshots, repo string, caps mergewindow.QueueCaps, now time.Time) (WindowTail, error) {
	tx, err := db.Snapshot(ctx)
	if err != nil {
		return WindowTail{}, fmt.Errorf("open the read-only transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	read, err := readWindow(ctx, tx, windowPullRequests, repo, false)
	if err != nil {
		return WindowTail{}, fmt.Errorf("read the window of %s: %w", repo, err)
	}
	snapshot := caps.Apply(mergewindow.BuildSnapshot(WindowSnapshotInput(read, repo), now))
	plan := mergewindow.TailRemovals(snapshot)
	tail := WindowTail{
		Repo: repo, MadeAt: now.UTC(), QueueEntries: len(snapshot.Queue), QueueCap: snapshot.QueueCap,
		Refused: plan.Refused, Building: plan.Building, Remove: plan.Remove,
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
