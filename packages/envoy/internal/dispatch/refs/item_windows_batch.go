package refs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WriteItemsWindows is WriteItemWindows for every item of ids, each a comment, a message or an
// ask of kind, in the caller's transaction. Only the seed calls it (cmd/dispatch-seed), which
// writes the windows of a batch of comments or asks with the batch: no server path calls it, and
// a server writes one item's windows at a time (WriteItemWindows).
//
// It sends the statements WriteItemWindows sends for each item, pipelined into four round trips
// for the whole of ids rather than four for each item:
//
//  1. the read of each item's owner (sourceOwnerQuery);
//  2. the lock of every owner found, one statement for all of them (store.LockOwners);
//  3. for each item found, the read of its text (itemWindowTextStatement, or askForPartsStatement
//     for an ask) and the read of its block rows (storedItemBlocksStatement);
//  4. one write batch (store.RunWrite) holding, for each item still found, in ids' order, what
//     writeWindows queues for it (queueWindowsBounded: the window input tables' lock, the owner's
//     search upkeep slot, the lock of its windows, the bounded statement that writes them and the
//     delete of its dropped queued windows), or, for an item whose stored text no longer splits
//     into the blocks the index holds, its mark owed a block index (markItemBlocksOwedStatement).
//
// The one statement it sends that WriteItemWindows does not is step 3's read of the block rows of
// an item whose text read finds it gone, which reads nothing and writes nothing. The reads of
// every item come before the writes of any: no item's windows write changes another item's
// owner, text or block rows, so each read finds what WriteItemWindows reads for that item.
// TestWriteItemsWindowsWritesWhatWriteItemWindowsWrites holds the two to the same rows.
//
// written reports, for each of ids, what WriteItemWindows reports for it: whether its windows
// were written.
func WriteItemsWindows(ctx context.Context, tx pgx.Tx, kind ItemKind, ids []string) ([]bool, error) {
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	ownerQuery, ok := sourceOwnerQuery(string(kind))
	if !ok {
		return nil, fmt.Errorf("read the owners of %d %s items: not a reference source", len(ids), kind)
	}
	written := make([]bool, len(ids))
	if len(ids) == 0 {
		return written, nil
	}
	items := make([]windowedItem, len(ids))

	owners := &pgx.Batch{}
	for index, id := range ids {
		item := &items[index]
		owners.Queue(ownerQuery, id).QueryRow(func(row pgx.Row) error {
			var issueKey, artifactID *string
			switch err := row.Scan(&issueKey, &artifactID); {
			case errors.Is(err, pgx.ErrNoRows):
				return nil
			case err != nil:
				return fmt.Errorf("read the owner of %s %s: %w", kind, id, err)
			}
			item.found, item.owner = true, store.OwnerOf(issueKey, artifactID)
			return nil
		})
	}
	if err := tx.SendBatch(ctx, owners).Close(); err != nil {
		return nil, err
	}

	var locks []store.Owner
	locked := map[store.Owner]struct{}{}
	for _, item := range items {
		if !item.found || item.owner == nil {
			continue
		}
		if _, held := locked[*item.owner]; !held {
			locked[*item.owner] = struct{}{}
			locks = append(locks, *item.owner)
		}
	}
	if err := store.LockOwners(ctx, tx, locks...); err != nil {
		return nil, err
	}

	reads := &pgx.Batch{}
	for index, id := range ids {
		item := &items[index]
		if !item.found {
			continue
		}
		item.found = false
		item.queueTextRead(reads, kind, tables, id)
		reads.Queue(storedItemBlocksStatement(tables), id).Query(func(rows pgx.Rows) error {
			var err error
			item.stored, _, err = scanStoredItemBlocks(rows, kind, id)
			return err
		})
	}
	if len(reads.QueuedQueries) > 0 {
		if err := tx.SendBatch(ctx, reads).Close(); err != nil {
			return nil, err
		}
	}

	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for index, id := range ids {
			item := items[index]
			if !item.found {
				continue
			}
			blockIDs, aligned := alignedItemBlockIDs(item.stored, item.blocks)
			if !aligned {
				b.Queue(fmt.Sprintf("mark %s %s owed a block index", kind, id), markItemBlocksOwedStatement(tables), id)
				continue
			}
			if err := queueWindowsBounded(b, kind.WindowKind(), kind.WindowOwnerKey(id),
				itemWindows(item.context, item.blocks, blockIDs), clearItemWindowsOwed(tables, id),
				windowsStatementTimeout); err != nil {
				return err
			}
			written[index] = true
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return written, nil
}

// windowedItem is what WriteItemsWindows reads of one item: whether it is found, its owner, the
// blocks its stored text splits into with the context they are embedded under, and its block
// rows.
type windowedItem struct {
	found   bool
	owner   *store.Owner
	blocks  []itemblocks.Block
	context string
	stored  []itemblocks.Stored
}

// queueTextRead queues on b itemWindowText's read of item id, which sets found where the item
// stands.
func (item *windowedItem) queueTextRead(b *pgx.Batch, kind ItemKind, tables itemTables, id string) {
	if kind == ItemAsk {
		b.Queue(askForPartsStatement(), id).QueryRow(func(row pgx.Row) error {
			read, err := scanAskForParts(row, id)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				return nil
			case err != nil:
				return fmt.Errorf("read the parts of ask %s: %w", id, err)
			}
			item.found, item.blocks, item.context = true, AskParts(read.ask), read.ask.Question
			return nil
		})
		return
	}
	b.Queue(itemWindowTextStatement(tables), id).QueryRow(func(row pgx.Row) error {
		var body, title string
		switch err := row.Scan(&body, &title); {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("read the text of %s %s for its windows: %w", kind, id, err)
		}
		item.found, item.blocks, item.context = true, itemblocks.Split(body), title
		return nil
	})
}
