package boardrank

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// Lock takes the board rank lock of each project (advisorystore.IssueRank) for a write in its turn,
// after the last lock of an owner that the write takes (store.AdvisoryLock).
func Lock(ctx context.Context, tx pgx.Tx, projects ...string) error {
	waits, tries := make([]advisorystore.Take, len(projects)), make([]advisorystore.Take, len(projects))
	for index, project := range projects {
		waits[index], tries[index] = advisorystore.LockIssueRank(project), advisorystore.TryIssueRanks([]string{project})
	}
	if err := store.LockAdvisoriesLast(ctx, tx, `hashtext('issue-rank:' || $1)`, projects, waits, tries); err != nil {
		return fmt.Errorf("lock the board ranks of projects %s: %w", strings.Join(projects, ", "), err)
	}
	return nil
}

// LockRankWrite holds the board renumber key shared for the rest of a transaction that writes a board
// rank: an issue create, a move that gives no other issue a new rank, a restored rank. It takes the
// key in the write's turn, right after the board rank locks of its projects (Lock), and only tries
// it, as it tries them. A board move that gives other issues new ranks holds that key alone
// (TryRenumber), so no write of any project takes a rank among the ranks such a move reads and
// rewrites: the board rank locks it holds cover only the projects of the issues it moves. Both take
// the key through its row in the advisory lock registry (advisorystore.IssueRankRenumber), so the
// registry times each wait and hold and records the take for the lock order.
func LockRankWrite(ctx context.Context, tx pgx.Tx) error {
	lock := store.AdvisoryLock{Key: `hashtext($1)::bigint`, Arg: renumberKey, Last: true}
	if err := store.LockRegistered(ctx, tx, lock, advisorystore.LockIssueRankRenumber(), advisorystore.Shared); err != nil {
		return fmt.Errorf("hold the board renumber key shared: %w", err)
	}
	return nil
}

const renumberKey = "issue-rank-renumber"

// ErrRenumberHeld refuses a board move that gives other issues new ranks while another write holds
// the board renumber key (TryRenumber). The move rolls back and tries again later, with no lock
// request: a request that waited for the key alone would stop every other write of a board rank
// until it was granted.
var ErrRenumberHeld = errors.New("another write of a board rank holds the board renumber key")

// TryRenumber takes the board renumber key alone without waiting (LockRankWrite), right after the
// board rank locks of the move's projects, or answers ErrRenumberHeld.
func TryRenumber(ctx context.Context, tx pgx.Tx) error {
	granted, err := advisorystore.TryIssueRankRenumber().Try(ctx, tx)
	if err != nil {
		return fmt.Errorf("try the board renumber key: %w", err)
	}
	if !granted {
		return ErrRenumberHeld
	}
	return nil
}
