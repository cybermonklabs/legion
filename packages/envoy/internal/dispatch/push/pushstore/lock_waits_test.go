package pushstore

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// An enrollment and the sender's comparison wait for the push waits' lock, and an enrollment for
// its subscriber's person row, past the role's default statement_timeout and give their
// transaction back the bound in force before (store.ExecLockWait): the transaction ahead holds
// each lock until it commits (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestThePushLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	const login = "subscriber@example.test"
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email) values ($1)`, login); err != nil {
		t.Fatalf("insert the subscriber's person row: %v", err)
	}
	person := func(ctx context.Context, tx pgx.Tx) error { return lockPerson(ctx, tx, login) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the push waits (LockWaits)", Hold: LockWaits, Wait: LockWaits},
		{Name: "a subscriber's person row (lockPerson)", Hold: person, Wait: person},
	})
}
