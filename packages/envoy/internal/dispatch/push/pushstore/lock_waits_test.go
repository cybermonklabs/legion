package pushstore

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// Each push lock that waits does so past the role's default statement_timeout and gives its
// transaction back the bound in force before (store.ExecLockWait): the sender's comparison or
// another enrollment holds the push waits lock, and another registration of the same person holds
// that person's row, each through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestThePushLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	const login = "alice@example.test"
	if _, err := database.Pool.Exec(context.Background(), `insert into people (email, member_kind) values ($1, 'full')`, login); err != nil {
		t.Fatal(err)
	}
	person := func(ctx context.Context, tx pgx.Tx) error { return lockPerson(ctx, tx, login) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the push waits (LockWaits)", Hold: LockWaits, Wait: LockWaits},
		{Name: "a registering person's row (lockPerson)", Hold: person, Wait: person},
	})
}
