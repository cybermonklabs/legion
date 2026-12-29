package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// WindowMembershipBarrier retains virtual transaction identities until their drain commits.
// A restart recaptures conservatively; elapsed time cannot certify old function bodies.
type WindowMembershipBarrier struct {
	writers  []string
	captured bool
}

// DrainWindowMembershipWriters runs only after migrations commit and never waits within a tick.
// Hidden activity is treated as a writer, not as absence. Reading locks before prepared
// transactions also covers a captured transaction that prepares between the two observations.
func DrainWindowMembershipWriters(ctx context.Context, pool *Pool, barrier *WindowMembershipBarrier) (bool, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
		return false, err
	}
	var drained bool
	if err := tx.QueryRow(ctx, `select writers_drained_at is not null
		from embedding_window_membership_repair where id for update`).Scan(&drained); err != nil {
		return false, err
	}
	if drained {
		return true, tx.Commit(ctx)
	}
	if !barrier.captured {
		if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
			return false, err
		}
		if err := tx.QueryRow(ctx, `select coalesce(array_agg(l.virtualxid), '{}')
			from pg_catalog.pg_locks l left join pg_catalog.pg_stat_activity a on a.pid = l.pid
			where l.pid <> pg_backend_pid()
			and (a.pid is null or (a.datname = current_database() and `+ClientBackend+`))
			and l.locktype = 'virtualxid' and l.granted and l.mode = 'ExclusiveLock'`).Scan(&barrier.writers); err != nil {
			return false, fmt.Errorf("capture earlier window writers: %w", err)
		}
		barrier.captured = true
	}
	if err := tx.QueryRow(ctx, `select case when exists (
		select from pg_catalog.pg_locks where locktype = 'virtualxid' and granted
		and mode = 'ExclusiveLock' and virtualxid = any($1::text[])) then false
		else not exists (select from pg_catalog.pg_prepared_xacts where database = current_database()) end`,
		barrier.writers).Scan(&drained); err != nil {
		return false, err
	}
	if drained {
		if _, err := tx.Exec(ctx, `update embedding_window_membership_repair
			set writers_drained_at = clock_timestamp() where id`); err != nil {
			return false, err
		}
	}
	return drained, tx.Commit(ctx)
}
