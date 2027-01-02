package refs

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The index's lock of an item's present edition waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.WriteBatch.QueueLockWait): another index of the item ahead holds the row through its
// whole transaction (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheIndexsStateLockWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	var post string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (author, body, direct_session_id)
		values ('{"kind":"user","id":"alice"}', 'Held.', 'ses_lock_waits')
		returning id::text
	`).Scan(&post); err != nil {
		t.Fatalf("seed a direct post: %v", err)
	}
	tables, err := ItemComment.tables()
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := IndexItem(ctx, tx, ItemComment, post, "Held.", testOrigins, time.Now(), nil, nil)
		return err
	}); err != nil {
		t.Fatalf("index the post: %v", err)
	}
	index, err := ReadItemIndex(ctx, database.Pool, ItemComment, post)
	if err != nil {
		t.Fatalf("read the post's index: %v", err)
	}
	indexing := ItemIndexing{kind: ItemComment, tables: tables, itemID: post, index: index}
	state := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			indexing.queueEdition(b)
			return nil
		})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "an item's present edition (ItemIndexing.queueEdition)", Hold: state, Wait: state},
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

// LockCommentOwners' lock of the rows of the comments no owner holds, the direct posts, waits for
// its holder past the role's default statement_timeout and gives its transaction back the bound in
// force before (store.ExecLockWait): a write of the post's conversation ahead holds the row through
// its whole transaction (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheDirectPostsLockWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	var post string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (author, body, direct_session_id)
		values ('{"kind":"user","id":"alice"}', 'Held.', 'ses_lock_waits')
		returning id::text
	`).Scan(&post); err != nil {
		t.Fatalf("seed a direct post: %v", err)
	}
	owners := func(ctx context.Context, tx pgx.Tx) error { return LockCommentOwners(ctx, tx, []string{post}) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the rows of the comments no owner holds (LockCommentOwners)", Hold: owners, Wait: owners},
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
