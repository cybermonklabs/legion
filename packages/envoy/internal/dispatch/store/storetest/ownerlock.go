package storetest

import "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"

// OwnerLockStatement and OwnersLockShared are the statements that an exclusive and a shared take
// of owner locks run (store.LockOwner, store.LockOwners and store.LockOwnersShared), for a test
// that finds a session waiting on one in pg_stat_activity. The registry keeps its statement text
// unexported, so a test reads it from a take.
var (
	OwnerLockStatement, _ = advisorystore.OwnerLocks(advisorystore.Exclusive, nil, 0, 0).SQL()
	OwnersLockShared, _   = advisorystore.OwnerLocks(advisorystore.Shared, nil, 0, 0).SQL()
)
