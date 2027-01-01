package mergewindow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// UndecidedEvents is the undecided journal events of repo, oldest first, as a pass reads them.
func UndecidedEvents(ctx context.Context, lease *pgxpool.Conn, repo string) ([]int64, error) {
	return (&Evaluator{}).undecided(ctx, lease, repo)
}

// DecideFree journals pull request number of repo as free at head, with no event to decide.
func DecideFree(ctx context.Context, lease *pgxpool.Conn, repo string, number int, head string, now time.Time) error {
	return (&Evaluator{}).decide(ctx, lease, repo, "prior",
		[]decision{{number: number, head: head, verdict: journalFree, holders: []HeadRef{}}}, nil, now, 1)
}

// DecideUnread journals pull request number of repo as waiting until until on a peer's read at
// head, and decides ids.
func DecideUnread(ctx context.Context, lease *pgxpool.Conn, repo string, number int, head string, until time.Time, ids []int64, now time.Time) error {
	return (&Evaluator{}).decide(ctx, lease, repo, "next",
		[]decision{{number: number, head: head, verdict: journalUnread, mergeable: MergeableYes, holders: []HeadRef{}, peerReadUntil: until}}, ids, now, 2)
}

// FillDecided decides ids of repo by the decisions the journal already holds.
func FillDecided(ctx context.Context, lease *pgxpool.Conn, repo string, ids []int64, now time.Time) error {
	return (&Evaluator{}).fillDecided(ctx, lease, repo, ids, now)
}
