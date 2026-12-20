package store

import (
	"context"
	"errors"
	"fmt"
)

// seedPlanAttempts bounds the plans one Upsert makes, as storetest's planAttempts does: a plan
// read from a cache behind the bucket is refused its write, and the next is read from the leader.
const seedPlanAttempts = 3

// Upsert is UpsertWithin with no deadline of its own.
func (r *Registry) Upsert(item Interest, topics []string) (Interest, error) {
	return r.UpsertWithin(context.Background(), item, topics)
}

// UpsertWithin stores item.SessionID's interest row for a test of this package as a registration
// of item naming topics stores it (PlanInterest, UpsertPlanned), as storetest.UpsertWithin does
// for every other package's tests, which cannot reach a test file of this one.
func (r *Registry) UpsertWithin(ctx context.Context, item Interest, topics []string) (Interest, error) {
	plan, err := r.PlanInterest(ctx, item.SessionID, topics)
	for attempt := 1; ; attempt++ {
		if err != nil {
			return Interest{}, err
		}
		row, err := r.UpsertPlanned(ctx, item, plan)
		if !errors.Is(err, ErrInterestPlanConflict) {
			return row, err
		}
		if attempt == seedPlanAttempts {
			return Interest{}, fmt.Errorf("store %s's interest row: %w after %d plans", item.SessionID, err, seedPlanAttempts)
		}
		plan, err = r.PlanInterestAfterConflict(ctx, item.SessionID, topics)
	}
}
