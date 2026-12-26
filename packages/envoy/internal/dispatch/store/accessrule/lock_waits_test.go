package accessrule

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// RecordReachedProjects takes each person's session-owner lock (advisorystore.LockSessionOwners),
// which waits for its holder past the role's default statement_timeout and gives its transaction
// back the bound in force before, as every take of the advisory lock registry that waits does
// (advisorystore's lockwait.go): another change to one of those people's projects holds the lock
// through its whole transaction (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheReachedProjectsLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	reached := func(ctx context.Context, tx pgx.Tx) error {
		return RecordReachedProjects(ctx, tx, []string{"WAIT"}, []string{"reached@example.test"})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a person's sessions (RecordReachedProjects)", Hold: reached, Wait: reached},
	})
}
