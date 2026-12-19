package duty

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// takeTransactionLease tries for a lease for the rest of the transaction it runs in, without
// queueing behind its holder: takeLease's transaction-scoped form, under the same two keys, so a
// lease taken here and a lease of the same name taken for a pass (Exclusive) exclude each other,
// and LeaseHeld reads either.
const takeTransactionLease = `select pg_try_advisory_xact_lock($1, hashtext($2))`

// TryTransactionLease takes the lease named name for the rest of tx's transaction, and reports
// whether it took it. False is another session holding it, for a transaction of its own or for a
// pass, and it comes at once rather than once the holder lets go. The lease goes with the
// transaction's commit or rollback, or with its session if that ends first, so it takes no
// connection of the lease pool and nothing has to give it back.
//
// It takes a pgx.Tx, not the LeaseReader LeaseHeld takes, because the lease lasts only as long as
// the transaction it is taken in: on a pool or a bare connection the statement is a transaction of
// its own, which ends, and gives the lease back, before true is answered. tx is the transaction
// itself and not a savepoint in it (pgx.Tx.Begin on a transaction): a lock taken after a savepoint
// goes when the transaction rolls back to that savepoint.
//
// It is for work whose every unit is one transaction, where a unit that finds another process
// running the same work skips its turn rather than wait for it: the search items worker's batch
// (store.Store.TryDrainSearchItemsQueue). Its name is a lease name like the others, listed with
// them in store.LeasePoolSize's comment.
func TryTransactionLease(ctx context.Context, tx pgx.Tx, name string) (bool, error) {
	var took bool
	if err := tx.QueryRow(ctx, takeTransactionLease, leaseNamespace, name).Scan(&took); err != nil {
		return false, fmt.Errorf("try for the lease %s for a transaction: %w", name, err)
	}
	return took, nil
}
