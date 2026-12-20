package store

import "context"

// Upsert is UpsertWithin with no deadline of its own.
func (r *Registry) Upsert(item Interest, topics []string) (Interest, error) {
	return r.UpsertWithin(context.Background(), item, topics)
}

// UpsertWithin stores item.SessionID's interest row for a test of this package as a registration
// of item naming topics stores it (registerPlanned), as storetest.UpsertWithin does for every other
// package's tests, which cannot reach a test file of this one.
func (r *Registry) UpsertWithin(ctx context.Context, item Interest, topics []string) (Interest, error) {
	return registerPlanned(ctx, r, item, topics)
}
