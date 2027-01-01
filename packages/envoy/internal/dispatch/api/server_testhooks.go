//go:build testhooks

package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func everyRouteDeps() core.Deps { return core.Deps{TestHooks: core.TestHooks{Enabled: true}} }

// A test process's hold or rollback of every delivery write (TestHooks.BeforeDeliveryCommit) is
// the server's own seam, with the write's transaction dropped: the setting that sets it names
// the post alone.
func (s *server) wireDeliveryCommitHook() {
	if hook := s.Deps.TestHooks.BeforeDeliveryCommit; hook != nil {
		s.Hooks.BeforeDeliveryCommit = func(ctx context.Context, _ pgx.Tx, write core.DeliveryWrite) error {
			return hook(ctx, write.PostKind, write.PostID)
		}
	}
}
