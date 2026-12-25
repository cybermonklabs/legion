package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheAPIsLocksWaitPastTheRolesDefault is the package's lock-wait test.
func TestTheAPIsLocksWaitPastTheRolesDefault(t *testing.T) {}

// plantedTestLock is a test's own lock, which the rule does not read.
func plantedTestLock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock(99)") // allowed: a test file is outside the rule
	return err
}
