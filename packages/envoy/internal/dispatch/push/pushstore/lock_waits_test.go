package pushstore

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// The push waits' lock and a subscription write's lock on its person's row wait for their holder
// past the role's default statement_timeout and give their transaction back the bound in force
// before (store.ExecLockWait): the sender's comparison and a subscription write hold the waits'
// lock, and the subscription write holds the person's row, through their whole transactions.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestThePushLocksWaitPastTheRolesDefault(t *testing.T) {
	const login = "push-lock-wait@example.test"
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `insert into people (email) values ($1)`, login); err != nil {
		t.Fatalf("record the person whose row the subscription's lock waits on: %v", err)
	}
	person := func(ctx context.Context, tx pgx.Tx) error { return lockPerson(ctx, tx, login) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the push waits (LockWaits)", Hold: LockWaits, Wait: LockWaits},
		{Name: "a subscription's person row (lockPerson)", Hold: person, Wait: person},
	})
}
