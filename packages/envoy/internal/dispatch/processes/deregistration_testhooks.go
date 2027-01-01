//go:build testhooks

package processes

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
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

func (r *Registration) deleteRow(ctx context.Context) error {
	if !r.hooks.announce.Load() {
		return deregister(ctx, r.pool, r.ID)
	}
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := deregister(ctx, tx, r.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select pg_notify($1, $2)`, DeregisteredChannel, r.ID)
		return err
	})
}
