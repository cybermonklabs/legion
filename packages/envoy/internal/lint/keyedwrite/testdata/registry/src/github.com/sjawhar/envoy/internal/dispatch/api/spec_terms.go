package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// lockSpecTerms takes root's terms lock through q, which the keyed route hands the pool.
func lockSpecTerms(ctx context.Context, q queryer, root string) error {
	return advisorystore.LockSpecTerms(root).Scan(ctx, q, nil) // allowed: no row's statement writes
}

// lockSpecTermsWriting gives the take a write of its own (Embed), sent through q on the pool.
func lockSpecTermsWriting(ctx context.Context, q queryer, root string) error {
	return advisorystore.LockSpecTerms(root).Embed("insert into planted (id) values (1)").Scan(ctx, q, nil)
}

// lockInTransaction gives the take a write of its own, sent on a transaction.
func lockInTransaction(ctx context.Context, tx pgx.Tx, root string) error {
	return advisorystore.LockSpecTerms(root).Embed("insert into inside (id) values (1)").Scan(ctx, tx, nil) // allowed: the transaction runs it inside itself
}

// lockLater gives the take a write of its own and does not send it at once.
func lockLater(root string) advisorystore.Take {
	return advisorystore.LockSpecTerms(root).Embed("delete from later where root = $1", root)
}
