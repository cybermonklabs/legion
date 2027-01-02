package refs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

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
