package refs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The index's lock of an item's block state row waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.WriteBatch.QueueLockWait): another index of the item ahead holds the row through its
// whole transaction (storetest.RequireLockWaitsPastTheRolesDefault). The item is a message of a
// conversation whose state row the index's own insert wrote and committed first, so the insert
// ahead of the lock finds the row and waits on nothing.
func TestTheIndexsStateLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	ctx := context.Background()
	database := storetest.Open(t)
	var message string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, target)
		values (null, '{"kind":"user","id":"alice"}', 'Held.', 'session:ses_lock_waits')
		returning id::text
	`).Scan(&message); err != nil {
		t.Fatalf("seed a message: %v", err)
	}
	tables, err := ItemMessage.tables()
	if err != nil {
		t.Fatal(err)
	}
	indexing := ItemIndexing{kind: ItemMessage, tables: tables, itemID: message}
	state := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			indexing.queueStateLock(b)
			return nil
		})
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return state(ctx, tx) }); err != nil {
		t.Fatalf("write the message's block state: %v", err)
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "an item's block state (ItemIndexing.queueStateLock)", Hold: state, Wait: state},
	})
}
