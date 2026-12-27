package storetest

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// WithoutTriggers runs write in tx with no trigger of tables firing. session_replication_role =
// replica turns off every trigger but the ENABLE ALWAYS ones, so those of tables, as the catalog
// has them, are disabled for write and made ENABLE ALWAYS again after it. The setting ends with tx.
func WithoutTriggers(ctx context.Context, tx pgx.Tx, tables []string, write func() error) error {
	rows, err := tx.Query(ctx, `
		select format('alter table %s disable trigger %I', tgrelid::regclass, tgname),
		       format('alter table %s enable always trigger %I', tgrelid::regclass, tgname)
		from pg_trigger
		where tgrelid = any($1::text[]::regclass[]) and tgenabled = 'A' and not tgisinternal
		order by tgrelid, tgname
	`, tables)
	if err != nil {
		return fmt.Errorf("read the triggers that always fire on %v: %w", tables, err)
	}
	type alwaysTrigger struct{ Disable, Enable string }
	triggers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alwaysTrigger])
	if err != nil {
		return fmt.Errorf("read the triggers that always fire on %v: %w", tables, err)
	}
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		return fmt.Errorf("turn the triggers off: %w", err)
	}
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, trigger.Disable); err != nil {
			return fmt.Errorf("%s: %w", trigger.Disable, err)
		}
	}
	if err := write(); err != nil {
		return err
	}
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, trigger.Enable); err != nil {
			return fmt.Errorf("%s: %w", trigger.Enable, err)
		}
	}
	return nil
}
