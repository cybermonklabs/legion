// Package storetest stores a session's interest row for a test as a registration stores it: a
// plan of the row (store.Registry.PlanInterest) written under the revision it was read at
// (store.Registry.UpsertPlanned). No production writer other than a registration creates a row,
// so a test that needs one stored makes it the same way.
package storetest

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/store"
)

// planAttempts bounds the plans one Upsert makes. A plan read from a cache behind the bucket is
// refused its write (store.ErrInterestPlanConflict), and the next plan is read from the bucket's
// leader (store.Registry.PlanInterestAfterConflict), so a second refusal is a writer racing the
// test.
const planAttempts = 3

// Upsert is UpsertWithin with no deadline of its own.
func Upsert(reg *store.Registry, item store.Interest, topics []string) (store.Interest, error) {
	return UpsertWithin(context.Background(), reg, item, topics)
}

// UpsertWithin stores item.SessionID's interest row as a registration of item naming topics
// stores it: topics merged into the row the bucket holds, a row this build cannot decode
// replaced, and the row as it now stands returned. A plan the bucket refused is made again from
// the bucket's leader, up to planAttempts times.
func UpsertWithin(ctx context.Context, reg *store.Registry, item store.Interest, topics []string) (store.Interest, error) {
	plan, err := reg.PlanInterest(ctx, item.SessionID, topics)
	for attempt := 1; ; attempt++ {
		if err != nil {
			return store.Interest{}, err
		}
		row, err := reg.UpsertPlanned(ctx, item, plan)
		if !errors.Is(err, store.ErrInterestPlanConflict) {
			return row, err
		}
		if attempt == planAttempts {
			return store.Interest{}, fmt.Errorf("store %s's interest row: %w after %d plans", item.SessionID, err, planAttempts)
		}
		plan, err = reg.PlanInterestAfterConflict(ctx, item.SessionID, topics)
	}
}
