package refs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ItemWindows builds an item's windows. Pass one stored id per block, or nil to use
// empty ids when only the window text is needed.
func ItemWindows(context string, blocks []itemblocks.Block, ids []string) []itemblocks.Window {
	windowed := make([]itemblocks.WindowBlock, len(blocks))
	for i, block := range blocks {
		windowed[i] = itemblocks.WindowBlock{Type: block.Type, Text: block.Text}
		if ids != nil {
			windowed[i].ID = ids[i]
		}
	}
	return itemblocks.Windows(context, windowed)
}

// itemBlockState is the state of an item's blocks that its windows are stamped with
// (clearItemWindowsOwed): the sum of the body they were split from, over the kind's state table
// as s. An item with no sum recorded - one no block-aware build has indexed - stamps as the
// empty string.
//
// Nothing in the server reads the stamp back: windows_owed_at says which items are owed their
// windows (ItemsOwedWindows), and that marker replaced the comparison this stamp served. Two
// readers of it are left, which is why the write still makes it. Migration 20261107203841 reads
// it once, to mark every item whose windows were already stale when the column arrived, and the
// release before this one decides owedness from it, so a rollback finds the stamp it has always
// read (20261107194001.up.sql, "Rolling deploy").
const itemBlockState = `coalesce(s.body_sha256, '')`

// clearItemWindowsOwed is the query the one write of an item's windows runs for its stamp: it
// keeps the state the item's state row already holds, which is the state the blocks those
// windows cover are indexed at, and clears windows_owed_at. It is an update rather than a read
// so that clearing that marker and writing the windows it stands for are one statement, which
// is the whole of the marker's rule (ItemsOwedWindows).
func clearItemWindowsOwed(tables itemTables, itemID string) blockState {
	return blockState{
		query: `update ` + tables.state + ` s set windows_owed_at = null
		        where s.` + tables.item + ` = $5::uuid returning ` + itemBlockState + ` as block_state`,
		args: []any{itemID},
	}
}

// WriteItemWindows writes the windows of comment or ask itemID's blocks, and nothing
// else, in the caller's transaction: it is to an item what DocumentWindows is to a
// document. Two callers run it: the block-index tick's window arm, for an item whose text was
// written, and the seed, which writes each item's windows with the item (cmd/dispatch-seed). It
// takes the item's owner lock, the lock every writer of the item takes (LockItemOwner), reads
// under it the text the item's blocks were split from - its stored body and its issue's title
// in one statement, or an ask's parts (AskParts, itemWindowText) - pairs it with the item's
// current block rows, and sends the one statement that writes the windows under those ids,
// stamping the state the blocks are in beside them and clearing the marker that listed it in
// that same statement (clearItemWindowsOwed, writeWindows). It writes no block row and no
// reference: the index of this item's blocks stands, and only its windows are missing, so
// everything it reads is read before it holds a transaction id. A comment with no issue and no
// document has no window, since its conversation alone may read its text and a window's text goes to
// the embedding service: the store lets none owe one (comment_block_state_owner), and this writes it
// none and removes any that it holds.
//
// It is the one writer of an item's windows, and the delete of a post is the one other remover
// of them (TombstoneItem). An index of the item's blocks records the blocks and leaves the
// windows that stand for them to this arm (ItemIndexing.Queue), so every set of windows an item
// holds was written here: with the item for a seeded one, and one reconciliation tick behind the
// write of its text otherwise.
//
// It reports whether it wrote them. An item gone since it was listed is no longer anyone's to
// window. An item whose stored text no longer splits into the blocks the index holds - a parser
// that reads the same body otherwise, a body written since by a build that did not index it -
// is windowed by no shortcut: windows under those ids would cover blocks the item does not
// hold, so it is marked owed a block index instead (markItemBlocksOwed) and the next tick's
// owed arm indexes it whole, windows included.
func WriteItemWindows(ctx context.Context, tx pgx.Tx, kind ItemKind, itemID string) (bool, error) {
	tables, err := kind.tables()
	if err != nil {
		return false, err
	}
	owner, found, err := LockItemOwner(ctx, tx, kind, itemID)
	if err != nil || !found {
		return false, err
	}
	if kind == ItemComment && owner == (store.OwnerLock{}) {
		return true, writeWindows(ctx, tx, kind.WindowKind(), kind.WindowOwnerKey(itemID), nil, clearItemWindowsOwed(tables, itemID))
	}
	blocks, windowContext, found, err := itemWindowText(ctx, tx, kind, tables, itemID)
	if err != nil || !found {
		return false, err
	}
	ids, aligned, err := currentItemBlockIDs(ctx, tx, kind, tables, itemID, blocks)
	if err != nil {
		return false, err
	}
	if !aligned {
		return false, markItemBlocksOwed(ctx, tx, kind, tables, itemID)
	}
	return true, writeWindows(ctx, tx, kind.WindowKind(), kind.WindowOwnerKey(itemID),
		ItemWindows(windowContext, blocks, ids), clearItemWindowsOwed(tables, itemID))
}

// itemWindowText is the blocks the item's stored text splits into, in order, and the context
// they are embedded under, read as the item's own index reads the text (PlanItemIndex,
// PlanAskParts): a comment's body under its issue's title, so a reader
// searching for what the issue is about reaches the reply written under it, and an ask's parts
// under its question, which is what gives an option and an answer their meaning - "eu, for
// latency" is found by a reader asking which region was chosen only through the question it
// answers. A comment on a document stands on no issue and has no context: its blocks are embedded
// with their own text alone. found is false when the item is gone.
//
// A comment's two texts are one statement rather than two reads of the same row
// by the same key: this path runs once per comment and ask write now that no write of
// the text writes its own windows, and the seed pays it per item. Neither read takes a row
// lock, which would give the transaction a transaction id to hold through everything it then
// reads and plans: the caller holds the item's owner lock, which every writer of the item takes
// (WriteItemWindows, LockItemOwner), and the reads come in the statements after it, so each
// sees what the lock's previous holder committed.
//
// main read the comment's row `for no key update` here, which held it against
// every writer of that row, one holding no owner lock included. This read holds it against the
// writers that take the owner's lock, and what holds a serving writer of that row to taking it
// is api's lock table, which queues each of them behind a held owner lock (LockItemOwner,
// TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites). A new writer of the row takes
// that lock, or the text read here can move under the windows written from it.
func itemWindowText(ctx context.Context, tx pgx.Tx, kind ItemKind, tables itemTables, itemID string) ([]itemblocks.Block, string, bool, error) {
	if kind == ItemAsk {
		read, found, err := askForParts(ctx, tx, itemID)
		if err != nil || !found {
			return nil, "", false, err
		}
		return AskParts(read.ask), read.ask.Question, true, nil
	}
	var body, title string
	switch err := tx.QueryRow(ctx, `
		select t.body, coalesce(i.title, '') from `+tables.items+` t
		left join issues i on i.key = t.issue_key
		where t.id = $1::uuid
	`, itemID).Scan(&body, &title); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, "", false, nil
	case err != nil:
		return nil, "", false, fmt.Errorf("read the text of %s %s for its windows: %w", kind, itemID, err)
	}
	return itemblocks.Split(body), title, true, nil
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

// ItemsOwedWindows lists the id of at most limit comments, messages or asks of kind whose
// blocks the index holds - an item can hold none, and such a one is listed too - and whose
// windows do not stand for those blocks, in id order past after (empty: from the start), for
// the block-index tick's window arm. An item written before meaning search moved to windows
// has blocks and no window, and so has one whose write failed between the two. One a build
// without this change re-indexed during the deploy is the harder case: it keeps the windows of
// its old text, so holding a window says nothing.
//
// The read is of the kind's own marker, windows_owed_at (migration 20261107194001), which is
// the question written down rather than asked of state:
//
//   - the trigger on every write of the text an item's blocks are split from sets it, beside
//     the block index's owed_at (item_blocks_owe). It is set in the trigger so that the
//     release before this one marks the item too: that release writes the text, indexes the
//     blocks and clears owed_at without naming this column, which is the rolling-deploy case,
//     and it cannot clear a marker it does not know.
//   - rebuild-refs sets it with owed_at (RebuildAll), and migration 20261107203841 set it
//     once for every item whose windows were already stale when the column arrived, which no
//     later write would have marked.
//   - the one statement that writes an item's windows clears it, beside the stamp of the
//     state those windows were written from (writeWindows, clearItemWindowsOwed), so the clear
//     and the windows cannot come apart. An index of the item's blocks writes no window and
//     clears nothing of this arm's (queueRecordIndexed), so every item an index records is
//     left here for this arm, which windows it one tick behind. That statement's own
//     `dropped` is the only delete of a window row in the server; a route that removes one
//     otherwise marks its owner here, or this read will not see it.
//
// owed_at is no answer to this question: it marks the items owed a block index, which is
// nearly the complement of the items whose windows do not stand for the blocks the index
// already holds, so reading it would hand this arm the block arm's backlog and leave a drifted
// item unwindowed for ever.
//
// Which marked rows are this arm's is the question the lateral join answers, as the documents'
// does (documentsOwedWindowsQuery): an item the block index has reached - its state row
// carries the sum of the text it was indexed from - and an item holding a current block, which
// an index older than that sum left behind. An item indexed to no block at all is the first
// kind and not the second: a comment whose body is empty, which api's WriteComment takes
// when the comment carries a suggestion, and an item whose last block an edit removed, whose
// block rows all read `position is null`. The arm windows such an item to no window, which
// deletes the windows its old text left and clears the marker in the one statement
// (WriteItemWindows, writeWindows); the semi-join this replaced dropped it, and since that
// statement is the only one that clears the marker, it stayed marked for ever - an entry in
// the partial index every later pass paid a probe for and no pass could ever remove
// (INFRA-988).
//
// An item that is neither - one an older build wrote, marked for both arms at once, indexed by
// no block-aware build and holding no block yet - is not this arm's: windows under no block
// are not its to write, the block arm indexes it whole, windows included, and that index marks
// it here again.
func ItemsOwedWindows(ctx context.Context, q store.Queryer, kind ItemKind, after string, limit int) ([]string, error) {
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, itemsOwedWindowsQuery(tables), uuidAfter(after), limit)
	if err != nil {
		return nil, fmt.Errorf("list the %ss whose windows do not stand for their blocks: %w", kind, err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the %ss whose windows do not stand for their blocks: %w", kind, err)
	}
	return items, nil
}

// itemsOwedWindowsQuery is the statement ItemsOwedWindows sends for the kind whose tables are
// tables: $1 is the id its batch starts after and $2 the most ids it answers. The tests read
// the statement from here rather than from a copy of it (item_windows_owed_test.go).
//
// The driving rows are the marked rows of the kind's state table, read through its partial
// index on windows_owed_at, whose key is the item's id: the index holds the owed rows alone,
// in the order the batch pages by, so the keyset cursor and the limit are both the index's own
// and the read costs what the arm has to do rather than what the deployment has stored.
//
// The blocks are read through a lateral join rather than as `s.body_sha256 is not null or
// exists (…)`: an EXISTS under an OR is a correlated subplan the planner runs per marked row,
// which the plan test refuses, while the join is one probe for each marked row read, as the
// semi-join before it was, and the inner limit stops it at the first current block row.
//
// The two readings this replaced both walked the whole state table to decide owedness from
// state: the two correlated `not exists` probes under an `or`, 13.7 s a pass over the
// load-test deployment's 511,595 comment state rows for an answer of no rows, and the same
// predicate as anti-joins, 2.92 s a pass with 472 MB of temporary files written (INFRA-988).
func itemsOwedWindowsQuery(tables itemTables) string {
	return `
		select s.` + tables.item + `::text
		from ` + tables.state + ` s
		left join lateral (
			select 1 from ` + tables.blocks + ` b
			where b.` + tables.item + ` = s.` + tables.item + ` and b.position is not null
			limit 1
		) held (block) on true
		where s.windows_owed_at is not null
		  and s.` + tables.item + ` > $1::uuid
		  and (s.body_sha256 is not null or held.block is not null)
		order by s.` + tables.item + ` limit $2
	`
}
