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

const renumberKey = `hashtext('issue-rank-renumber')::bigint`

// LockRankWrite holds the renumber key shared for the rest of a transaction that writes a board
// rank: an issue create, a move that gives no other issue a new rank, a restored rank. A board move
// that gives other issues new ranks holds that key alone (TryRenumber), so no write of any project
// takes a rank among the ranks such a move reads and rewrites: the project keys it holds cover
// only the projects of the issues it moves.
func LockRankWrite(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock_shared(`+renumberKey+`)`); err != nil {
		return fmt.Errorf("hold the board renumber key shared: %w", err)
	}
	return nil
}

// TryRenumber takes the renumber key alone without waiting (LockRankWrite), or answers a *Contended
// naming it, which the caller waits out with WaitKey before it tries the move again.
func TryRenumber(ctx context.Context, tx pgx.Tx) error {
	var key int64
	var granted bool
	if err := tx.QueryRow(ctx, `select k, pg_try_advisory_xact_lock(k) from (select `+renumberKey+` as k) renumber`).Scan(&key, &granted); err != nil {
		return fmt.Errorf("try the board renumber key: %w", err)
	}
	if !granted {
		return &Contended{Project: "issue creates of every project", Key: key}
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

func lockKey(ctx context.Context, tx pgx.Tx, key int64) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock($1::bigint)`, key)
}
