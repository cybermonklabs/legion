package pushstore

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestThePushLocksWaitPastTheRolesDefault(t *testing.T) {
	const login = "push-lock-wait@example.test"
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `insert into people (email) values ($1)`, login); err != nil {
		t.Fatalf("record the person whose row the subscription's lock waits on: %v", err)
	}
	person := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			queuePersonLock(b, login)
			return nil
		})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the push waits (LockWaits)", Hold: LockWaits, Wait: LockWaits},
		{Name: "a subscription's person row (queuePersonLock)", Hold: person, Wait: person},
	})
}
