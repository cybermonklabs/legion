package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockCopiedRows(ctx context.Context, tx pgx.Tx, name, whereSQL string) error {
	batch := &pgx.Batch{}
	store.QueueLockWait(batch, "", "select 1 from "+name+" t where "+whereSQL+" order by t.ctid for no key update of t")
	batch.Queue("select t.ctid::text from " + name + " t where " + whereSQL + " order by t.ctid")
	return nil
}

func lockCopiedRowSources(ctx context.Context, tx pgx.Tx, name, parent, on string) error {
	return store.ExecLockWait(ctx, tx, "select 1 from "+name+" t join "+parent+" p on "+on+" where t.ctid = any($1::text[]::tid[]) for key share of p")
}

func lockCopiedRowsWithoutHelper(ctx context.Context, tx pgx.Tx, name, whereSQL string) error {
	_, err := tx.Exec(ctx, "select 1 from "+name+" t where "+whereSQL+" order by t.ctid for no key update of t") // want `^lockwaits: .* lockCopiedRowsWithoutHelper runs .* through tx\.Exec, which is not a lock-wait helper$`
	return err
}
