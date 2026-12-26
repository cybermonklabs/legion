package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const ownerLockGateContractMigration = "20261226053908_owner_lock_gate_contract.up.sql"

// ErrOwnerLockGateContractNotDrained reports that transactions capable of executing the
// retired owner-lock body have not been proved to have ended before contraction.
var ErrOwnerLockGateContractNotDrained = errors.New("the retired owner-lock gate's transactions have not drained")

type ownerLockGateTransaction struct {
	PID        int32
	VirtualXID string
}

func (t ownerLockGateTransaction) String() string {
	return fmt.Sprintf("(%d, %s)", t.PID, t.VirtualXID)
}

const ownerLockGateTransactions = `
	select distinct l.pid, l.virtualxid
	from pg_catalog.pg_locks l
	join pg_catalog.pg_stat_activity a on a.pid = l.pid
	where l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted
		and l.pid <> pg_catalog.pg_backend_pid()
		and a.datid = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())
	order by l.pid, l.virtualxid`

func (s *Store) requireOwnerLockGateContractDrain(ctx context.Context, tx pgx.Tx) error {
	clk := s.clk()
	ctx, cancel := clk.WithTimeout(ctx, pgmigrate.IndexBuildLockTimeout)
	defer cancel()
	var remaining []ownerLockGateTransaction
	refuse := func(err error) error {
		return fmt.Errorf("%w: remaining (pid, virtualxid) pairs %v: %w", ErrOwnerLockGateContractNotDrained, remaining, err)
	}
	var retired bool
	if err := tx.QueryRow(ctx, `select exists (select from public.schema_migrations where version = 20261221082654)`).Scan(&retired); err != nil {
		return refuse(fmt.Errorf("read the committed gate-retirement version: %w", err))
	}
	if !retired {
		return refuse(errors.New("gate retirement 20261221082654 is not recorded"))
	}
	if _, err := tx.Exec(ctx, `select pg_catalog.pg_stat_clear_snapshot()`); err != nil {
		return refuse(fmt.Errorf("clear the activity snapshot: %w", err))
	}
	rows, err := tx.Query(ctx, ownerLockGateTransactions)
	if err != nil {
		return refuse(fmt.Errorf("capture the transaction cohort: %w", err))
	}
	remaining, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ownerLockGateTransaction, error) {
		var member ownerLockGateTransaction
		err := row.Scan(&member.PID, &member.VirtualXID)
		return member, err
	})
	if err != nil {
		return refuse(fmt.Errorf("read the transaction cohort: %w", err))
	}
	pids := make([]int32, 0, len(remaining))
	virtualXIDs := make([]string, 0, len(remaining))
	for len(remaining) != 0 {
		if err := clk.Sleep(ctx, time.Second); err != nil {
			return refuse(err)
		}
		pids, virtualXIDs = pids[:0], virtualXIDs[:0]
		for _, member := range remaining {
			pids = append(pids, member.PID)
			virtualXIDs = append(virtualXIDs, member.VirtualXID)
		}
		rows, err := tx.Query(ctx, `
			select distinct l.pid, l.virtualxid
			from pg_catalog.pg_locks l
			join unnest($1::integer[], $2::text[]) cohort(pid, virtualxid)
				on cohort.pid = l.pid and cohort.virtualxid = l.virtualxid
			where l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted
			order by l.pid, l.virtualxid`, pids, virtualXIDs)
		if err != nil {
			return refuse(fmt.Errorf("observe the captured transactions: %w", err))
		}
		next, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ownerLockGateTransaction, error) {
			var member ownerLockGateTransaction
			err := row.Scan(&member.PID, &member.VirtualXID)
			return member, err
		})
		if err != nil {
			return refuse(fmt.Errorf("read the captured transactions: %w", err))
		}
		remaining = next
	}
	if err := ctx.Err(); err != nil {
		return refuse(err)
	}
	return nil
}
