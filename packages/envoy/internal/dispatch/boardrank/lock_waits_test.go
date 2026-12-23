package boardrank

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A project's board rank lock waits past the role's default statement_timeout and gives its
// transaction back the bound in force before, as every registry take that waits does
// (advisorystore's lockwait.go): another move or create of the project holds it through its whole
// transaction (storetest.RequireLockWaitsPastTheRolesDefault). WaitKey takes the same lock, for the
// project Contended names.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheBoardRankLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	project := func(ctx context.Context, tx pgx.Tx) error { return Lock(ctx, tx, "WAIT") }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a project's board rank (Lock)", Hold: project, Wait: project},
	})
}
