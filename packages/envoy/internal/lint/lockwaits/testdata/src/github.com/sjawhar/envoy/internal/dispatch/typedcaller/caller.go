package typedcaller

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/typedstore"
)

func Use(ctx context.Context, tx pgx.Tx) {
	typedstore.Lock.ExecLockWait(ctx, tx)
	typedstore.Lock.Exec(ctx, tx) // want `^lockwaits: internal/dispatch/typedcaller/caller\.go passes typedstore\.Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to typedstore\.Lock\.Exec, which is not a lock-wait helper$`
}
