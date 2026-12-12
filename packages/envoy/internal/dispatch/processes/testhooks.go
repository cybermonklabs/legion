package processes

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// AcquireForTestHook takes the registry's existing connection for the transaction-log test hook.
// The caller releases it before LiveWindow, so a heartbeat can resume. It creates no pool and
// changes neither admission nor the heartbeat's bounds. Only a process with test hooks enabled
// gives the API this method (cmd/dispatch's buildAppContext).
func (r *Registration) AcquireForTestHook(ctx context.Context) (*pgxpool.Conn, error) {
	return r.pool.Acquire(ctx)
}
