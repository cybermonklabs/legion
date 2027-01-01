//go:build testhooks

package delivery

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// CurrentDeployByPointer reads the row that deploys.current names, and no row where the pair has none.
func CurrentDeployByPointer(ctx context.Context, q store.Queryer, repo, program string) (model.Deploy, error) {
	return scanCurrent(q.QueryRow(ctx, `select `+deployColumns+` from deploys
		where repo = $1 and program = $2 and current`, repo, program))
}
