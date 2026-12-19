package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// writeMarksIn chooses the owners' lock in its variable owners and hands it to lockMarkThreads.
func (s *server) writeMarksIn(ctx context.Context, shared bool) error {
	tx, _ := s.pool.Begin(ctx)
	owners := store.LockOwnersShared
	if !shared {
		owners = store.LockOwners
	}
	return lockMarkThreads(ctx, tx, owners)
}

// lockMarkThreads hands the lock it is handed on to lockInboxReadOwners.
func lockMarkThreads(ctx context.Context, tx pgx.Tx, owners func(context.Context, store.OwnerLocker, ...string) error) error {
	return lockInboxReadOwners(ctx, tx, owners)
}
