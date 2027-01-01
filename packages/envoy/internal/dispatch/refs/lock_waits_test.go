package refs

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// The index's lock of an item's block state row waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.WriteBatch.QueueLockWait): another index of the item ahead holds the row through its
// whole transaction (storetest.RequireLockWaitsPastTheRolesDefault). The item is a message of a
// conversation whose state row the index's own insert wrote and committed first, so the insert
// ahead of the lock finds the row and waits on nothing.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheIndexsStateLockWaitsPastTheRolesDefault(t *testing.T) {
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
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheExcerptsOweLockWaitsPastTheRolesDefault(t *testing.T) {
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

// A write of an item's windows waits for the window input tables past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.WriteBatch.QueueLockWait): a writer ahead holds the vectors table through its whole
// transaction (storetest.RequireLockWaitsPastTheRolesDefault). The windows' own statement keeps
// its bound of its own (windowsStatementTimeout).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheWindowWritesTableLockWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	hold := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `lock table embeddings in access exclusive mode`)
		return err
	}
	owner := uuid.NewString()
	windows := []itemblocks.Window{{IDSuffix: "b1", Covers: []string{"b1"}, Text: "A held window"}}
	write := func(ctx context.Context, tx pgx.Tx) error {
		return writeWindows(ctx, tx, DocumentWindowKind, owner, windows, blockState{query: `select 'v1'::text as block_state`})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "an item's window input tables (queueWindowsBounded)", Hold: hold, Wait: write},
	})
}
