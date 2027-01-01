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

// LockLast takes the lock of Lock for a write in its turn, after the last lock of an owner that the
// write takes (store.AdvisoryLock).
func LockLast(ctx context.Context, tx pgx.Tx, project string) error {
	lock := store.AdvisoryLock{Key: `hashtext('issue-rank:' || $1)`, Arg: project, Last: true}
	if err := store.LockAdvisoryTimed(ctx, tx, lock, advisorystore.LockIssueRank(project), advisorystore.TryIssueRanks([]string{project})); err != nil {
		return fmt.Errorf("lock the board rank of project %s: %w", project, err)
	}
	return nil
}

type Contended struct {
	Project string
	Key     int64
}

func (c *Contended) Error() string {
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
		return fmt.Errorf("wait for the board rank key %d of project %s: %w", contended.Key, contended.Project, err)
	}
	return nil
}
