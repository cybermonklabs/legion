package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lockInboxReadOwners takes the owners' locks with the lock it is handed, on its transaction.
func lockInboxReadOwners(ctx context.Context, tx pgx.Tx, lock func(context.Context, store.OwnerLocker, ...string) error) error {
	return lock(ctx, tx, "A-1")
}
