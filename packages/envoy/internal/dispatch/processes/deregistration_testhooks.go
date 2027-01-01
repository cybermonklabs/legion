//go:build testhooks

package processes

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DeregisteredChannel carries the registration ID after the process drains, even if pruning removed
// its row earlier. Only a registration told AnnounceDeregistration sends it: the test hooks' fanout
// (api/core test_hooks_fanout.go) is its one listener, so a process with its test hooks off
// deregisters with the delete alone.
const DeregisteredChannel = "dispatch_server_deregistered"

// registrationHooks is what a registration holds for the test hooks: whether Deregister notifies
// DeregisteredChannel. The production build's is empty (deregistration_nohooks.go).
type registrationHooks struct {
	announce atomic.Bool
}

// AnnounceDeregistration makes Deregister notify DeregisteredChannel with the registration's ID
// in the transaction of its delete. Only a process whose test hooks are on calls it.
func (r *Registration) AnnounceDeregistration() { r.hooks.announce.Store(true) }

func (h *registrationHooks) deletesOn(pool *pgxpool.Pool) execer {
	if !h.announce.Load() {
		return pool
	}
	return announcedDelete{pool}
}

type announcedDelete struct{ pool *pgxpool.Pool }

func (d announcedDelete) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	var deleted pgconn.CommandTag
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var err error
		if deleted, err = tx.Exec(ctx, sql, args...); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `select pg_notify($1, $2)`, DeregisteredChannel, args[0])
		return err
	})
	return deleted, err
}
