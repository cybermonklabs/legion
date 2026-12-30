package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// FillWorkflowStepOrder indexes runs stored before the workflow step triggers were installed.
// The cursor commits with each batch so another migrate or boot can resume it. The triggers
// cover writes on either side of the cursor. The fill locks the batch's nodes before updating
// the issue counts, in the same order as a writer that holds a node while it waits for its count.
func (s *Store) FillWorkflowStepOrder(ctx context.Context) error {
	locking := s.locking.ForRun()
	for {
		var done bool
		err := locking.RetryTableLockTimeouts(ctx, "the workflow step order fill", "workflow_nodes", func(ctx context.Context) error {
			return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local lock_timeout = '500ms'`); err != nil {
					return err
				}
				var after string
				if err := tx.QueryRow(ctx, `select after_id, done from public.workflow_step_fill where singleton for update`).Scan(&after, &done); err != nil || done {
					return err
				}
				rows, err := tx.Query(ctx, `select id from public.workflow_nodes where kind = 'step' and id > $1 order by id limit 128 for no key update`, after)
				if err != nil {
					return err
				}
				ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					return err
				}
				done = len(ids) == 0
				if !done {
					if _, err := tx.Exec(ctx, `select public.workflow_sync_step(id) from unnest($1::text[]) as batch(id)`, ids); err != nil {
						return err
					}
					after = ids[len(ids)-1]
				}
				_, err = tx.Exec(ctx, `update public.workflow_step_fill set after_id = $1, done = $2 where singleton`, after, done)
				return err
			})
		})
		if err != nil {
			return fmt.Errorf("fill workflow step order: %w", err)
		}
		if done {
			return nil
		}
	}
}
