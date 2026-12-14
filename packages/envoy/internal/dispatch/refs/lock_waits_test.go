package refs

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A window write's lock of its input relations waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.WriteBatch.QueueLockWait, queueWindows): a truncate or a migration ahead holds them
// through its whole transaction (storetest.RequireLockWaitsPastTheRolesDefault). The holder takes
// issues, as a truncate of it does: the first relation the lock names, and one that no other
// statement of the write names. A holder of embeddings, which the windows statement names, would
// hold that statement in its prepare, which the batch sends before the lock runs, under the default.
// The write leaves its owner with no window.
func TestTheWindowWritesLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	owner := uuid.NewString()
	truncating := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `lock table issues in access exclusive mode`)
		return err
	}
	write := func(ctx context.Context, tx pgx.Tx) error {
		return writeWindows(ctx, tx, DocumentWindowKind, owner, nil, blockState{query: `select 'v1'::text as block_state`})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "a window write's input relations (queueWindows)", Hold: truncating, Wait: write},
	})
}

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

// ClearExcerpts' lock of a document's mention rows waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.WriteBatch.QueueLockWait): a reconciliation of the previous build holds the rows through
// its whole update (storetest.RequireLockWaitsPastTheRolesDefault).
func TestTheExcerptsOweLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	ctx := context.Background()
	database := storetest.Open(t)
	const document = "00000000-0000-4000-8000-0000000c1ea5"
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'WAIT-1')
	`, document); err != nil {
		t.Fatalf("seed a mention row of the document: %v", err)
	}
	owe := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			ClearExcerpts(b, document)
			return nil
		})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a document's mention rows (ClearExcerpts)", Hold: owe, Wait: owe},
	})
}
