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

// Lock takes project's board rank lock until tx ends (advisorystore.IssueRank). Its key is hashtext
// of the project's name, so two project names can share one key. An ordinary move and a create
// take it, as every earlier release does, before the owner locks. The wait lifts the session's
// default statement_timeout while keeping any bound the transaction set of its own, as every
// registry take that waits does (advisorystore's lockwait.go), since another move or create of the
// project holds the lock through its own transaction.
func Lock(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := advisorystore.LockIssueRank(project).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock the board rank of project %s: %w", project, err)
	}
	return nil
}

// Contended is the first board rank key TryRankKeys was not granted, and Project the least project
// name of the move that gives it. The writer rolls back the whole attempt, owners and dependency
// locks included, waits for the key alone (WaitKey) and plans again.
type Contended struct {
	Project string
	Key     int64
}

func (c *Contended) Error() string {
	return fmt.Sprintf("board rank key %d of project %s is held", c.Key, c.Project)
}

// TryRankKeys is the last lock step of a move between equal neighbours, after the writer's owner
// locks: it tries each distinct rank key of projects once, ascending, and answers *Contended at
// the first it is not granted (advisorystore.TryIssueRanks). It never waits for a rank key while
// the transaction holds owners, so it forms no cycle with an earlier release's writer, which takes
// its rank lock before its owners; and of two such moves whose keys meet, the one granted the
// lowest shared key is granted each key after it, so both finish.
func TryRankKeys(ctx context.Context, tx pgx.Tx, projects []string) error {
	rows, err := advisorystore.TryIssueRanks(projects).Query(ctx, tx)
	if err == nil {
		var contended *Contended
		contended, err = pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByPos[Contended])
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err == nil {
			return contended
		}
	}
	return fmt.Errorf("try the board rank keys of projects %s: %w", strings.Join(projects, ", "), err)
}

// WaitKey waits for the board rank key of contended alone, in a transaction of its own that holds
// no owner or dependency lock, and releases it before it returns. It takes the key as Lock takes
// contended.Project's, whose key it is. The writer calls it only after the attempt that met the key
// has rolled back. ctx bounds the wait.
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
