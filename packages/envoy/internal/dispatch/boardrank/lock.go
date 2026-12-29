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

// Lock takes project's board rank lock (advisorystore.IssueRank). A patch's move takes it before
// its owner locks, but for a move between equal neighbours, which tries its keys after them
// (TryRankKeys).
func Lock(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := advisorystore.LockIssueRank(project).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock the board rank of project %s: %w", project, err)
	}
	return nil
}

// LockRankWrite holds the renumber key shared for the rest of a transaction that writes a board
// rank: an issue create, a move that gives no other issue a new rank, a restored rank. A board move
// that gives other issues new ranks holds that key alone (TryRenumber), so no write of any project
// takes a rank among the ranks such a move reads and rewrites: the project keys it holds cover
// only the projects of the issues it moves. Both take the key through its row in the advisory lock
// registry (advisorystore.IssueRankRenumber), so the registry times each wait and hold and records
// the take for the lock order.
func LockRankWrite(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.LockIssueRankRenumber().Exec(ctx, tx); err != nil {
		return fmt.Errorf("hold the board renumber key shared: %w", err)
	}
	return nil
}

// TryRenumber takes the renumber key alone without waiting (LockRankWrite), or answers a *Contended
// whose Renumber is set, which names that key.
func TryRenumber(ctx context.Context, tx pgx.Tx) error {
	rows, err := advisorystore.TryIssueRankRenumber().Query(ctx, tx)
	contended := &Contended{Renumber: true}
	if err == nil {
		_, err = pgx.CollectOneRow(rows, func(row pgx.CollectableRow) (struct{}, error) {
			return struct{}{}, row.Scan(&contended.Key)
		})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("try the board renumber key: %w", err)
	}
	return contended
}

// Contended is a board rank key that a try was not granted, and Key is its value: the rank key of
// Project (TryRankKeys), or, where Renumber is set, the board's renumber key (TryRenumber), which
// belongs to no project.
type Contended struct {
	Project  string
	Key      int64
	Renumber bool
}

func (c *Contended) Error() string {
	if c.Renumber {
		return fmt.Sprintf("the board's renumber key %d is held", c.Key)
	}
	return fmt.Sprintf("board rank key %d of project %s is held", c.Key, c.Project)
}

func TryRankKeys(ctx context.Context, tx pgx.Tx, projects []string) error {
	rows, err := advisorystore.TryIssueRanks(projects).Query(ctx, tx)
	var contended *Contended
	if err == nil {
		contended, err = pgx.CollectOneRow(rows, func(row pgx.CollectableRow) (*Contended, error) {
			c := &Contended{}
			return c, row.Scan(&c.Project, &c.Key)
		})
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("try the board rank keys of projects %s: %w", strings.Join(projects, ", "), err)
	}
	return contended
}

func WaitKey(ctx context.Context, pool *store.Pool, contended *Contended) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := advisorystore.LockIssueRank(contended.Project).Exec(ctx, tx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if contended.Renumber {
			return fmt.Errorf("wait for the board's renumber key %d: %w", contended.Key, err)
		}
		return fmt.Errorf("wait for the board rank key %d of project %s: %w", contended.Key, contended.Project, err)
	}
	return nil
}
