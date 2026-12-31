package accessrule

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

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
