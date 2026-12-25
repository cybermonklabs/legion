package apiwire

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Wire runs SQL built at run time on the wire connection under a pooled one,
// which a handler reaches through the store with no import of pgconn.
func Wire(ctx context.Context, pool *store.Pool, table string) {
	_ = pool.AcquireFunc(ctx, func(c *pgxpool.Conn) error {
		c.Conn().PgConn().Exec(ctx, "delete from "+table)                           // want `sqlowner place: .* func Wire:` `sqlowner dynamic: .* func Wire:.*not a compile-time string constant`
		c.Conn().PgConn().ExecParams(ctx, "delete from "+table, nil, nil, nil, nil) // want `sqlowner place: .* func Wire:` `sqlowner dynamic: .* func Wire:.*not a compile-time string constant`
		return nil
	})
}
