package store

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const ownerLockGateContractMigration = "20261229070052_owner_lock_gate_contract.up.sql"

const ownerLockGateDrainPause = time.Second

var deferredIndexVersions = [...]int64{
	20261221100612, 20261221120305, 20261221211037,
	20261222175303, 20261222175305, 20261222175310,
}

const ownerLockGateRetiredByQuery = `
	select coalesce(min(later.applied_at), now())
	from public.schema_migrations retired
	left join public.schema_migrations later on later.applied_at > retired.applied_at
		and later.version <> all($1::bigint[])
	where retired.version = 20261221082654
	group by retired.version`

const ownerLockGateCallersQuery = `
	select caller
	from (
		select format('(%s, %s)', l.pid, l.virtualxid) as caller
		from pg_catalog.pg_locks l
		join pg_catalog.pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted
			and l.pid <> pg_backend_pid()
			and a.datname = current_database() and a.usesysid is not null
			and (a.xact_start is null or a.xact_start <= $1)
	) callers
	where $2::text[] is null or caller = any($2::text[])
	order by caller`

func (s *Store) awaitOwnerLockGateDrain(ctx context.Context, tx pgx.Tx) error {
	ctx, cancel := s.clk().WithTimeout(ctx, cmp.Or(s.locking.IndexBuildTimeout, pgmigrate.IndexBuildLockTimeout))
	defer cancel()
	var retiredBy time.Time
	if err := tx.QueryRow(ctx, ownerLockGateRetiredByQuery, pgx.QueryExecModeExec, deferredIndexVersions[:]).Scan(&retiredBy); err != nil {
		return fmt.Errorf("read by when migration 20261221082654, which retired the owner-lock gate, had committed: %w", err)
	}
	var callers []string
	undrained := func(err error) error {
		return fmt.Errorf("wait for the calls of the retired owner_lock body, which use what this migration drops: a transaction counts that began by %s or whose start PostgreSQL hides; (pid, virtualxid) of those open when last read: %v: %w", retiredBy.UTC().Format(time.RFC3339Nano), callers, err)
	}
	for {
		if _, err := tx.Exec(ctx, "select pg_stat_clear_snapshot()", pgx.QueryExecModeExec); err != nil {
			return undrained(err)
		}
		rows, err := tx.Query(ctx, ownerLockGateCallersQuery, pgx.QueryExecModeExec, retiredBy, callers)
		if err != nil {
			return undrained(err)
		}
		open, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return undrained(err)
		}
		if len(open) == 0 {
			return nil
		}
		if callers == nil {
			slog.Info("dispatch: the removal of the owner-lock gate waits for transactions that can still call it", "transactions", open)
		}
		callers = open
		if err := s.clk().Sleep(ctx, ownerLockGateDrainPause); err != nil {
			return undrained(err)
		}
	}
}
