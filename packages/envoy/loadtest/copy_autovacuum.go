package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	copyStepAutovacuumOff = "autovacuum off"
	copyStepAutovacuumOn  = "autovacuum on"
)

// pauseAutovacuum turns autovacuum off on each table that does not itself say whether it runs there, and
// records those tables. Beside the writers it would take the disk for pages that vacuumLarge freezes after
// the last replica. A TOAST table follows its table's setting, and a partitioned table takes none.
// PostgreSQL still vacuums a table whose oldest transaction passes autovacuum_freeze_max_age.
func (mp *copyMultiplier) pauseAutovacuum(ctx context.Context) error {
	if _, err := mp.runRecordedStep(ctx, copyStepAutovacuumOff, "", 0, func(tx pgx.Tx) ([]byte, error) {
		rows, err := tx.Query(ctx, `select c.relname::text from pg_class c
			where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
			  and not exists (select from pg_options_to_table(c.reloptions) where option_name = 'autovacuum_enabled') order by 1`)
		if err != nil {
			return nil, err
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		for _, table := range tables {
			if _, err := tx.Exec(ctx, "alter table public."+quoteIdent(table)+" set (autovacuum_enabled = false)"); err != nil {
				return nil, fmt.Errorf("%s: %w", table, err)
			}
		}
		return json.Marshal(tables)
	}); err != nil {
		return fmt.Errorf("turn autovacuum off while the replicas are written: %w", err)
	}
	return nil
}

// resumeAutovacuum ends that pause. It follows vacuumLarge: from the last replica on, autovacuum would
// read and write each of the large tables beside the index builds.
func (mp *copyMultiplier) resumeAutovacuum(ctx context.Context) error {
	if _, err := mp.runStep(ctx, copyStepAutovacuumOn, "", 0, func(tx pgx.Tx) error {
		tables, err := autovacuumPaused(ctx, tx, mp.progress.copyID)
		if err != nil {
			return err
		}
		for _, table := range tables {
			if _, err := tx.Exec(ctx, "alter table public."+quoteIdent(table)+" reset (autovacuum_enabled)"); err != nil {
				return fmt.Errorf("%s: %w", table, err)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("turn autovacuum on again: %w", err)
	}
	return nil
}

// autovacuumPaused names the tables on which a copy's pause of autovacuum still stands.
func autovacuumPaused(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, copyID string) ([]string, error) {
	rows, err := q.Query(ctx, `select c.relname::text from public.loadtest_copy_progress p
			cross join lateral jsonb_array_elements_text(p.record) paused (name)
			join pg_class c on c.relname = paused.name and c.relnamespace = 'public'::regnamespace
		where p.copy_id = $1 and p.step = $2
		  and exists (select from pg_options_to_table(c.reloptions) where option_name = 'autovacuum_enabled') order by 1`, copyID, copyStepAutovacuumOff)
	if err != nil {
		return nil, fmt.Errorf("read on which tables the copy's pause of autovacuum stands: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read on which tables the copy's pause of autovacuum stands: %w", err)
	}
	return tables, nil
}
