package upkeep

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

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
