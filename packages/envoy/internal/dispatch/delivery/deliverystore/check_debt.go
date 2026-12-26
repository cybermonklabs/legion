package deliverystore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrCheckDebtNotConfigured reports a missing checks-owned debt writer.
var ErrCheckDebtNotConfigured = errors.New("delivery store: checks debt capability is not configured")

// CheckDebt marks checks-owned debt in the caller's classed transaction without opening or ending it.
// RecordedPullRequest includes parent rows read through the recorded repository, retaining duplicates.
type CheckDebt interface {
	PullRequest(context.Context, pgx.Tx, string, int) error
	RecordedPullRequest(context.Context, pgx.Tx, string, int) error
	OpenHeads(context.Context, pgx.Tx) error
}
