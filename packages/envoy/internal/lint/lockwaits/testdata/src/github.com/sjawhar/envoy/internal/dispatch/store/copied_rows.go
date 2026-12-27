package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func lockCopiedRows(b *pgx.Batch, name, where string, args ...any) {
	QueueLockWait(b, "", "select t.ctid::text from "+name+" t where "+where+" order by t.ctid for no key update of t", args...) // allowed: through QueueLockWait
}

func lockCopiedSources(ctx context.Context, tx pgx.Tx, name, parent, on string, places []string) error {
	return ExecLockWait(ctx, tx, "select 1 from "+name+" t join "+parent+" p on "+on+" where t.ctid = any($1::text[]::tid[]) for key share of p", places) // allowed: through ExecLockWait
}

func sendCopiedRows(ctx context.Context, tx pgx.Tx, name, where string) error {
	_, err := tx.Exec(ctx, "select t.ctid::text from "+name+" t where "+where+" order by t.ctid for no key update of t") // want `^lockwaits: internal/dispatch/store/copied_rows\.go sendCopiedRows runs select t\.ctid::text from t where order by t\.ctid for no key update of t through tx\.Exec, which is not a lock-wait helper$`
	return err
}
