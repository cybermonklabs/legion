//go:build testhooks

package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestNoIdleConnectionIsLentInsideATransaction(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	held, release := poolguard.HoldsConnection(t.Context())
	defer release()
	if conns := database.Pool.AcquireAllIdle(held); conns != nil {
		for _, conn := range conns {
			conn.Release()
		}
		t.Fatal("idle connections taken inside a transaction, want none")
	}
}
