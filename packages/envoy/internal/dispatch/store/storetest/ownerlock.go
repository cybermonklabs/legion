package storetest

import "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"

// OwnerLockStatement and OwnersLockShared are the timed owner-lock statements visible in pg_stat_activity.
var (
	OwnerLockStatement, _ = advisorystore.OwnerLocks(advisorystore.Exclusive, nil).SQL()
	OwnersLockShared, _   = advisorystore.OwnerLocks(advisorystore.Shared, nil).SQL()
)
