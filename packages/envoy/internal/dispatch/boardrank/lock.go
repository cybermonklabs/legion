package boardrank

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func Lock(ctx context.Context, tx pgx.Tx, project string) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, project); err != nil {
		return fmt.Errorf("lock the board rank of project %s: %w", project, err)
	}
	return nil
}

const tryStatement = `with recursive keys as (
		select min(p) as p, hashtext('issue-rank:' || p)::bigint as k,
			row_number() over (order by hashtext('issue-rank:' || p)::bigint) as n
		from unnest($1::text[]) as p group by k
	), tries as (
		select keys.*, pg_try_advisory_xact_lock(k) as granted from keys where n = 1
		union all
		select keys.*, pg_try_advisory_xact_lock(keys.k)
		from tries join keys on keys.n = tries.n + 1 where tries.granted
	)
	select p, k from tries where not granted`

type Contended struct {
	Project string
	Key     int64
}

func (c *Contended) Error() string {
	return fmt.Sprintf("board rank key %d of project %s is held", c.Key, c.Project)
}

func TryRankKeys(ctx context.Context, tx pgx.Tx, projects []string) error {
	contended := &Contended{}
	err := tx.QueryRow(ctx, tryStatement, projects).Scan(&contended.Project, &contended.Key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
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
	if err := lockKey(ctx, tx, contended.Key); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("wait for the board rank key %d of project %s: %w", contended.Key, contended.Project, err)
	}
	return nil
}

// lockKey takes the board rank key key until tx ends, waiting past the role's default
// statement_timeout while keeping any bound the transaction set of its own (store.ExecLockWait):
// the move that holds it keeps it through its whole transaction.
func lockKey(ctx context.Context, tx pgx.Tx, key int64) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock($1::bigint)`, key)
}
