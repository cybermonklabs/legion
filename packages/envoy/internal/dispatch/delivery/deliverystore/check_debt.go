package deliverystore

import (
	"context"
	"errors"
)

// ErrCheckDebtNotConfigured reports a missing checks-owned debt writer.
var ErrCheckDebtNotConfigured = errors.New("delivery store: checks debt capability is not configured")

// CheckDebt marks checks-owned debt with one statement on db, a caller's transaction or the store's
// pool, as store.RunOn places it.
// RecordedPullRequest includes parent rows read through the recorded repository, retaining duplicates.
type CheckDebt interface {
	PullRequest(context.Context, any, string, int) error
	RecordedPullRequest(context.Context, any, string, int) error
	OpenHeads(context.Context, any) error
}
