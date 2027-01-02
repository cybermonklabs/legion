package upkeep

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Gate is search upkeep's gate as ReadGate reads it. Until the permanent switch
// (search_upkeep_switched), while the kept triggers (kepttriggers/drop.sql) stand and a process of a
// build from before search upkeep runs, marking is off: a write records no mark, and the worker
// deletes the waiting marks without applying them.
type Gate struct {
	On           bool
	KeptTriggers bool

	older    bool
	marking  bool
	canStart bool
}

const keptTrigger = `public.search_upkeep_kept_triggers_stand()`

func KeptTriggers(ctx context.Context, tx pgx.Tx) (bool, error) {
	var kept bool
	err := tx.QueryRow(ctx, `select `+keptTrigger).Scan(&kept)
	return kept, err
}

// HoldUpkeepSwitchSQL keeps a removal of the older upkeep from committing until its transaction ends: a removal holds
// the exclusive lock that this mode conflicts with, and an activation's insert does not. A repeatable-read transaction
// that reads under it takes it before the statement that takes its snapshot. The coverage read sends it in the settings
// of its begin (store.Pool.BeginSet), in front of the statement that on a request pool gives the transaction its reader;
// the counts fill sends it as a statement of its own before its first read (fillCounts). lock table takes no snapshot,
// so what the transaction then reads is no older than the last removal, where a query that waited would read from
// before it.
const HoldUpkeepSwitchSQL = `lock table public.search_upkeep_switched in row share mode`

func holdUpkeepSwitch(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, HoldUpkeepSwitchSQL); err != nil {
		return fmt.Errorf("hold the older search upkeep in place: %w", err)
	}
	return nil
}

// HoldKeptTriggers answers whether the older upkeep stands, and where it does keeps all of it in place
// until tx, which is read committed, ends. A caller asks before it locks or reads any table a removal
// locks, since the removal waits for those tables under the lock this waits for. The switch is
// permanent, so a false answer needs no lock and a later KeptTriggers that is true in tx is held too.
func HoldKeptTriggers(ctx context.Context, tx pgx.Tx) (bool, error) {
	kept, err := KeptTriggers(ctx, tx)
	if err != nil || !kept {
		return false, err
	}
	if err := store.ExecLockWait(ctx, tx, HoldUpkeepSwitchSQL); err != nil {
		return false, fmt.Errorf("hold the older search upkeep in place: %w", err)
	}
	return KeptTriggers(ctx, tx)
}

func LockActiveState(ctx context.Context, tx pgx.Tx) (bool, error) {
	var active bool
	err := tx.QueryRow(ctx, `select marking and activated_at is not null
		from search_upkeep_state where id for share`).Scan(&active)
	return active, err
}

const gateQuery = `select activated_at is not null, marking,
	older_seen_at is null or older_seen_at <= now() - interval '150 seconds', ` + keptTrigger + `
	from search_upkeep_state where id`

type gateDB interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

func ReadGate(ctx context.Context, db gateDB) (Gate, error) {
	ctx, cancel := context.WithTimeout(ctx, gateTimeout)
	defer cancel()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Gate{}, fmt.Errorf("begin the search upkeep gate read: %w", err)
	}
	defer rollback(ctx, tx)
	g, err := ReadGateInTx(ctx, tx)
	if err != nil {
		return Gate{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Gate{}, fmt.Errorf("finish the search upkeep gate read: %w", err)
	}
	return g, nil
}

func ReadGateInTx(ctx context.Context, tx pgx.Tx) (Gate, error) {
	var g Gate
	if err := tx.QueryRow(ctx, gateQuery).Scan(&g.On, &g.marking, &g.canStart, &g.KeptTriggers); err != nil {
		return Gate{}, fmt.Errorf("read search upkeep state: %w", err)
	}
	live, err := processes.Live(ctx, tx)
	if err != nil {
		return Gate{}, err
	}
	for _, p := range live {
		if !p.SearchUpkeep {
			g.older = true
			break
		}
	}
	if g.KeptTriggers && g.older {
		g.On, g.canStart = false, false
	}
	return g, nil
}
