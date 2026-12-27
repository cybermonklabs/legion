package snippets

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lockSnippets locks the snippets through a lock-wait helper.
func lockSnippets(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `lock table snippets in exclusive mode`) // allowed: through store.ExecLockWait
}
