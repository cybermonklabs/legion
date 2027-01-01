package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// IdleConnections takes the connections that pool holds idle, and fails t where the pool refuses one. The caller releases them.
func IdleConnections(t testing.TB, ctx context.Context, pool *store.Pool) []*pgxpool.Conn {
	t.Helper()
	idle, err := idleConnections(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	return idle
}

func idleConnections(ctx context.Context, pool *store.Pool) ([]*pgxpool.Conn, error) {
	var idle []*pgxpool.Conn
	for pool.Stat().IdleConns() > 0 {
		connection, err := pool.Acquire(ctx)
		if err != nil {
			for _, taken := range idle {
				taken.Release()
			}
			return nil, fmt.Errorf("take an idle connection of the pool: %w", err)
		}
		idle = append(idle, connection)
	}
	return idle, nil
}
