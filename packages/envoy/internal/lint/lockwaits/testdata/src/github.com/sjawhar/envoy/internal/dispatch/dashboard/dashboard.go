package dashboard

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// lockAssets locks the assets through a lock-wait helper.
func lockAssets(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `lock table dashboard_assets in exclusive mode`) // allowed: through store.ExecLockWait
}
