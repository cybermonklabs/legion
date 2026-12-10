package upkeep

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// Gate reports whether the upkeep queue and counts are ready and whether the
// release before's upkeep triggers still stand.
type Gate struct {
	On           bool
	KeptTriggers bool

	older    bool
	marking  bool
	canStart bool
}

// keptTrigger reads whether the release before's issue enqueue trigger still stands, through the
// one probe of pg_trigger the window writes make too (migration 20261202065246).
const keptTrigger = `public.search_upkeep_kept_triggers_stand()`

// KeptTriggers reports whether the issue enqueue trigger of the release before still stands.
func KeptTriggers(ctx context.Context, tx pgx.Tx) (bool, error) {
	var kept bool
	err := tx.QueryRow(ctx, `select `+keptTrigger).Scan(&kept)
	return kept, err
}

// LockActiveState checks whether upkeep is active and holds the state row through commit.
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

// ReadGate reads the fleet and the state at one snapshot. Call it again before each batch
// or read that depends on the gate; a previous observation cannot authorize a later one.
func ReadGate(ctx context.Context, db gateDB) (Gate, error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Gate{}, fmt.Errorf("begin the search upkeep gate read: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	g, err := ReadGateInTx(ctx, tx)
	if err != nil {
		return Gate{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Gate{}, fmt.Errorf("finish the search upkeep gate read: %w", err)
	}
	return g, nil
}

// ReadGateInTx reads the gate inside an existing transaction so a repeatable-read
// caller can choose which state to read at that same snapshot.
func ReadGateInTx(ctx context.Context, tx pgx.Tx) (Gate, error) {
	var g Gate
	if err := tx.QueryRow(ctx, gateQuery).Scan(&g.On, &g.marking, &g.canStart, &g.KeptTriggers); err != nil {
		return Gate{}, fmt.Errorf("read search upkeep state: %w", err)
	}
	// A live process with no row in server_process_search_upkeep is of the release before
	// (processes.Process.SearchUpkeep); a row whose process is gone reads as nothing.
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
	// The contract schema cannot serve the release before and has no fallback read.
	if g.KeptTriggers && g.older {
		g.On, g.canStart = false, false
	}
	return g, nil
}
