//go:build testhooks

package store_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestAnIdleConnectionThatIsTakenIsTheLastUseOfItByTheStore(t *testing.T) {
	t.Parallel()
	loanIsTheLastUse(t, func(ctx context.Context, pool *store.Pool) (lent int, err error) {
		for _, conn := range pool.AcquireAllIdle(ctx) {
			lent = lentBackend(conn)
			conn.Release()
		}
		return lent, nil
	})
}
