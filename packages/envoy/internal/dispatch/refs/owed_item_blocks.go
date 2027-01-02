package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// OwedItemBlock is one comment or ask owed a block index: its state row's owed_at is
// set, by the trigger on a write no block-aware build indexed (a build without the index wrote
// it, during the roll or after a rollback), or by rebuild-refs.
type OwedItemBlock struct {
	Kind ItemKind
	ID   string
}

// OwedItemBlocks lists at most limit comments and asks owed a block index, oldest owed_at first,
// and locks nothing. Each table's read goes through its partial index on owed_at. It lists no
// message: every stored message is a comment with the same id, which owes an index of its own text.
func OwedItemBlocks(ctx context.Context, q store.Queryer, limit int) ([]OwedItemBlock, error) {
	rows, err := q.Query(ctx, `
		select kind, id from (
			(select 'comment' as kind, comment_id::text as id, owed_at from comment_block_state
			 where owed_at is not null order by owed_at limit $1)
			union all
			(select 'ask', ask_id::text, owed_at from ask_block_state
			 where owed_at is not null order by owed_at limit $1)
		) owed
		order by owed_at, kind, id limit $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list the items owed a block index of their blocks: %w", err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OwedItemBlock, error) {
		var item OwedItemBlock
		err := row.Scan(&item.Kind, &item.ID)
		return item, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the items owed a block index of their blocks: %w", err)
	}
	return owed, nil
}

// IndexOwedItemBlocks indexes one owed comment or ask in a transaction of its own and
// reports whether it indexed it. It takes the item's owner lock (readSourceUnderOwner), the lock
// every writer of the item takes, and reads the item in the statement after it, so a write
// committed while it waited is seen; a direct post, whose conversation is no owner, has no such
// lock, so it takes the post's row (LockCommentOwners), which keeps it apart from the forms drain
// of the same post (TestADrainOfADirectPostWaitsForItsRow). It takes no row of an item an owner
// holds: a row lock would assign the transaction a transaction id to hold through everything it
// reads and plans, and what it would exclude beyond the owner lock is a writer of the item row
// that takes no owner lock, which no writer a server runs is: api's lock table holds behind a
// held owner lock the serving writers of these rows that open their own transaction
// (TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites), those that write inside a
// transaction their caller opened rest on the lock that caller took, which that table does not
// drive, and the writers that take none are named with why they take none (LockItemOwner).
// Reading and planning come first and its writes follow back to back (IndexItemIfOwed). A new
// block and a new mention take the time the item's text was written, read the same way for all
// kinds: the row's coalesce(edited_at, created_at). An item a write site indexed since it was
// listed is no longer owed and is left alone; one deleted since, before the lock or while it waited, took its
// state row with it (on delete cascade), so nothing is owed.
//
// It runs from the block-index reconciliation (docs.(*Service).ReconcileBlockIndex) and indexes
// through IndexItemIfOwed, which indexes nothing unless the item's index is owed, so every
// mention it records is of text an earlier write already appended an event for. A block mention
// takes the source_seq of the item's own refs row for its target at the item's first indexing
// (PlanItemIndex) and none otherwise, and no ?since= read lists a row with none until a later
// write of the item stamps it (Stamp). Its index is the item's whole text - the blocks, then the
// item's own references, an ask's question's after its parts - so it settles what the forms queue
// holds for the item after every delete it made (RefsFormsOwed), which rebuild-refs leaves owed
// until this index runs.
func IndexOwedItemBlocks(ctx context.Context, begin func(context.Context) (pgx.Tx, error), item OwedItemBlock, origins text.Origins) (bool, error) {
	tables, err := item.Kind.tables()
	if err != nil {
		return false, err
	}
	tx, err := begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	read := `select true from ` + tables.items + ` where id = $1::uuid`
	var present bool
	found, err := readSourceUnderOwner(ctx, tx, string(item.Kind), item.ID, read, &present)
	if err != nil || !found {
		return false, err
	}
	indexed, err := IndexItemIfOwed(ctx, tx, item.Kind, item.ID, origins)
	if err != nil {
		return false, err
	}
	return indexed, tx.Commit(ctx)
}

// LockItemOwner takes the lock of the owner of comment or ask itemID - its issue, or
// the document a comment or an ask on a document hangs on - which every writer of the item
// takes, and returns it with whether the item is still there: one deleted since it was listed took
// its state row with it (on delete cascade), so nothing is owed of it. A direct post, whose
// conversation is no owner, has none: it takes the post's row instead (LockCommentOwners), the
// lock its drains (readSourceUnderOwner) and its api writers (lockDirectPost) take.
//
// It is the lock every writer of a comment, an ask or one of their block-state rows
// takes before it writes that row, inside and outside this package: the window arm here
// (WriteItemWindows), the serving routes through their own helpers (api's lockedComment and
// lockCommentOwner, docs' lockArtifactOwner), and the anchor artifact spelling fill, which
// takes it here, one row at a time (docs.respellAnchorArtifact). A writer that reads what it writes reads
// it in a statement after this one, never in the same one.
//
// It takes no row lock of an item an owner holds. main took the item's row `for no key update`
// where this lock now stands, which gives the transaction a transaction id to hold through
// everything it then reads and plans; an advisory lock gives it none (store.LockOwner,
// IndexOwedItemBlocks). The reads this lock guards come in the statements after it, so each sees
// what the lock's previous holder committed.
//
// What main's row lock covered and this lock does not: the row lock excluded every writer of
// that row, whether or not that writer held the owner's lock, where an advisory lock excludes
// exactly the writers that take it. So this lock rests on an invariant of the whole server -
// every writer of a comment, an ask or one of their block-state rows takes that
// item's owner lock first. TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites (api's
// item_row_owner_lock_test.go) holds the serving writers its table lists to it: it takes an item's
// owner lock, or a direct post's row, in a transaction of its own and requires each to queue behind
// it with nothing written yet. Nothing finds a writer the table leaves out. The writers that write
// inside a transaction their caller opened - docs' helpers that a version write, a settlement or a
// route calls, this package's block-index statements, the drain's settle and the stamp - take no
// lock of their own: they rest on the lock that caller took, which that table does not drive.
//
// Five writers take no owner lock, in three exceptions, and cost this one nothing:
// cmd/dispatch-seed's three item loaders fill a database before any server is started on it;
// api's WriteBroadcast writes new direct posts, whose conversation is no owner (store.OwnerOf) and
// which no other writer reaches before it commits, while a writer of a direct post that stands
// takes the post's row; and RebuildAll raises the owed markers of every comment and ask so the
// index re-derives them, and writes no item row and no other column of a state row. Every other
// writer holds the owner this takes, by taking it itself or through the lock its caller took.
//
// A new writer of one of those rows takes this lock before it reads what it writes:
// store.HoldOwner or store.LockOwner on store.OwnerOf(the row's issue key, its artifact id), as
// this function, api's lockedComment and lockCommentOwner and docs' lockArtifactOwner each take
// it, and then reads in the statement after it. Where it opens its own transaction, it goes on
// the lock table.
func LockItemOwner(ctx context.Context, tx pgx.Tx, kind ItemKind, itemID string) (store.OwnerLock, bool, error) {
	owner, found, err := sourceOwner(ctx, tx, string(kind), itemID)
	if err != nil || !found {
		return store.OwnerLock{}, false, err
	}
	if owner == nil {
		if kind != ItemComment {
			return store.OwnerLock{}, true, nil
		}
		return store.OwnerLock{}, true, LockCommentOwners(ctx, tx, []string{itemID})
	}
	lock, err := store.HoldOwner(ctx, tx, *owner)
	return lock, true, err
}

// currentItemBlockIDs is the id the index holds for each of blocks, the item's stored text as it
// splits now, paired as api's indexedBlocks pairs them: the item's current block rows in
// body order, one for each block, each standing at that block's identity hash. aligned is false
// where they do not pair - another count of blocks, or a block whose hash moved - which says the
// rows were written from another reading of the text than this one.
func currentItemBlockIDs(ctx context.Context, tx pgx.Tx, kind ItemKind, tables itemTables, itemID string, blocks []itemblocks.Block) ([]string, bool, error) {
	stored, _, err := storedItemBlocks(ctx, tx, kind, tables, itemID)
	if err != nil {
		return nil, false, err
	}
	ids := make([]string, 0, len(blocks))
	for index, block := range blocks {
		if index >= len(stored) || stored[index].Position != index || stored[index].Hash != block.Hash {
			return nil, false, nil
		}
		ids = append(ids, stored[index].ID)
	}
	// A block the text no longer holds, which storedItemBlocks lists after the current ones.
	if len(stored) > len(blocks) && stored[len(blocks)].Position >= 0 {
		return nil, false, nil
	}
	return ids, true, nil
}

// markItemBlocksOwed marks the item owed a block index, keeping the time it has been owed since
// when it already is, so the owed arm takes it oldest first as it takes every other.
func markItemBlocksOwed(ctx context.Context, tx pgx.Tx, kind ItemKind, tables itemTables, itemID string) error {
	if _, err := tx.Exec(ctx, `
		insert into `+tables.state+` (`+tables.item+`, owed_at)
		select id, now() from `+tables.items+` where id = $1::uuid
		on conflict (`+tables.item+`) do update set owed_at = coalesce(`+tables.state+`.owed_at, excluded.owed_at)
	`, itemID); err != nil {
		return fmt.Errorf("mark %s %s owed a block index: %w", kind, itemID, err)
	}
	return nil
}
