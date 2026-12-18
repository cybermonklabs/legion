package dashboard // want `^lockwaits: internal/dispatch/dashboard holds a site of lockwaits\.HelperSites \(internal/dispatch/dashboard/dashboard\.go lockAssets\), and no test file of package dashboard itself declares a test whose name ends in PastTheRolesDefault`

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lockAssets locks the assets through a lock-wait helper.
func lockAssets(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `lock table dashboard_assets in exclusive mode`) // allowed: through store.ExecLockWait
}
