package boardrank

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Lock takes project's board rank lock until tx ends. Its key is hashtext of the project's name,
// so two project names can share one key. An ordinary move and a create take it, as every earlier
// release does, before the owner locks. The wait lifts the session's default statement_timeout
// while keeping any bound the transaction set of its own (store.ExecLockWait), since another move
// or create of the project holds the lock through its own transaction.
func Lock(ctx context.Context, tx pgx.Tx, project string) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, project); err != nil {
		return fmt.Errorf("lock the board rank of project %s: %w", project, err)
	}
	return nil
}

// tryStatement tries the distinct board rank keys of the projects $1 once each, in ascending
// numeric key order, and stops at the first it is not granted, which is its one row: the least
// project name that gives it and the key. No row means every key was granted.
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

// Contended is the first board rank key TryRankKeys was not granted. The writer rolls back the
// whole attempt, owners and dependency locks included, waits for the key alone (WaitKey) and plans
// again.
type Contended struct {
	Project string
	Key     int64
}

func (c *Contended) Error() string {
	return fmt.Sprintf("board rank key %d of project %s is held", c.Key, c.Project)
}

// TryRankKeys is the last lock step of a move between equal neighbours, after the writer's owner
// locks: it tries each distinct rank key of projects once, ascending, and answers *Contended at
// the first it is not granted. It never waits for a rank key while the transaction holds owners,
// so it forms no cycle with an earlier release's writer, which takes its rank lock before its
// owners; and of two such moves whose keys meet, the one granted the lowest shared key is granted
// each key after it, so both finish.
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

// WaitKey waits for the board rank key of contended alone, in a transaction of its own that holds
// no owner or dependency lock, and releases it before it returns. The writer calls it only after
// the attempt that met the key has rolled back. ctx bounds the wait.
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
