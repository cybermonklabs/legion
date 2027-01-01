package storetest

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// RunScript sends script whole on a connection of pool, for a text that the pool itself refuses: one that
// begins or ends a transaction of its own (store.TransactionControlError), or that runs a DO block. A transaction that a failed
// script leaves open ends with its connection, which the pool then closes.
func RunScript(ctx context.Context, pool *store.Pool, script string) error {
	return pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		_, err := conn.Exec(ctx, script)
		return err
	})
}
