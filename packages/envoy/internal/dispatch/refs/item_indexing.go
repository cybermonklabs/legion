package refs

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ItemIndexing is one body's index of an item's blocks and their mentions, planned
// against what the index holds (PlanItemIndex), so the targets it moves are known before anything
// is written, and written by Queue, which puts its statements on a write phase's batch and does
// nothing else.
type ItemIndexing struct {
	kind   ItemKind
	tables itemTables
	itemID string
	at     time.Time
	// madeAt is what a new block records as its making time: `at`, or null at the first indexing
	// of a comment or an ask already edited, whose blocks' making time was never recorded.
	madeAt              *time.Time
	revision, nextBlock int
	bodySHA256          string
	// changed reports that this body's blocks differ from the indexed ones, so the index takes a
	// new revision and writes them; an index that finds them unchanged writes no block row.
	changed       bool
	written, kept []itemBlockRow
	removed       []string
	pairs         []blockPair
	dropped       []blockPair
	firstIndexing bool
	// replyShown reports that a block the item's index held before this one changes what a reply
	// naming it shows (ReplyBlocks): its text, its type or its excerpt changes, or it is removed or
	// restored. A block this index makes for the first time is named by no reply yet, since a reply
	// reads the block it names from the index (api's namedReplyBlock), so an index that only adds
	// blocks, as an ask's answer does, raises no comment list (queueReplyListsRaise).
	replyShown bool
	moved      []Target
	// current is the excerpt of each block the body holds, by block id: what a reply naming one
	// of them reads of the index before it is written (Block).
	current map[string]string
	// index is what the item's block index held when this one was planned against it, which Held
	// carries forward into what it leaves.
	index ItemIndex
	// settleForms says the statement that records the item indexed settles what the forms queue
	// holds for the item too (SettlingForms), and settleGrammar what the whole grammar's queue
	// holds for it (SettlingGrammar).
	settleForms, settleGrammar bool
}

// PlanItemIndex plans the index of body, written at `at` (the created_at of an insert, the
// edited_at of an edit), as the current revision of the blocks of comment itemID, against index,
// what its block index holds (ReadItemIndex): the blocks, their ids, the links their mentions
// write, the excerpt each block stores, cut around the dashboard URLs of origins, the server's
// (BlockExcerpt), and the targets they move, which the caller's event counts
// (ItemIndexing.Moved). It reads nothing, and it is where the excerpts are cut: a writer plans in
// its read phase, before its write phase holds a transaction id, and queues the plan there
// (ItemIndexing.Queue). An ask's parts are planned from their own reading of its blocks through
// the same core (PlanAskParts, planItemBlocks).
//
// The caller holds the item's owner - its advisory lock (store.LockOwner), which the
// reconciliation takes too (IndexOwedItemBlocks) - and the index's first queued statement takes
// the item's state row (inserting it when missing, then `for no key update`), so the index of one
// item is written by one transaction at a time. A direct post has no owner, and no site rewrites
// one, so every writer of its index plans the same index from the same body.
//
// The body splits into blocks (itemblocks.Split) and each takes an id: when carried is given, its
// base revision is the comment's stored revision and the item is a comment, each block takes the
// id of the carried span starting in it (itemblocks.Carry, after itemblocks.ReadCarried refuses an
// id that is not a current block, an id named twice, or a From outside the body or out of order,
// with a *itemblocks.CarriedError naming the field); otherwise, and for a carried edit made
// against another revision, the ids follow the text (itemblocks.Align over every block the item
// ever held, removed ones included). A new block takes made_at = at, except at the first indexing
// of a comment already edited, whose blocks' making time was never recorded (null); a new, changed
// (identity hash) or restored block takes the new revision as changed_revision and `at` as
// changed_at; an unchanged one moves only its position, type and excerpt; a current block the body
// no longer holds is removed (position null, removed_at = at). A comment records the text of each
// new, changed or restored block, and null for each removed one, in comment_block_texts at the new
// revision.
//
// Revisions: a comment's revision counts its indexed revisions, 1 the first indexing. A call bumps
// it by one when it is the first indexing, when body differs byte for byte from the body last
// indexed (body_sha256), or when the blocks changed (a parser that reads the same body otherwise);
// a call that finds none of those writes no block and no text row and keeps the revision.
//
// Every call reconciles the item's block mentions from located (text.ExtractAt(body, …)): each
// mention to the block whose [From, To) holds its offset, one row per (block, target), so a
// reindex with a new grammar re-reads them even when the body is unchanged. A new row takes `at`,
// or at the item's first indexing its own refs row's created_at and source_seq for that target;
// Stamp gives the others their event. A direct post holds its mentions as any comment does, and
// no backlink count reads them (QueueBacklinkCounts). The call stores the revision, the next block
// number and itemblocks.BodySHA256(body) and clears owed_at.
func PlanItemIndex(
	index ItemIndex,
	kind ItemKind,
	itemID, body string,
	origins text.Origins,
	at time.Time,
	located []text.Located,
	carried *CarriedEdit,
) (ItemIndexing, error) {
	return planItemBlocks(index, kind, itemID, at, itemBodySource(kind, body, origins, located, carried))
}

// NeverIndexed is the index ReadItemIndex reads of an item no index holds yet, such as one whose
// insert the calling transaction has just made: never indexed, with no block and no block mention,
// and its first block numbered 1. A plan against it numbers the item's blocks as its create did.
func NeverIndexed() ItemIndex {
	return ItemIndex{state: itemState{nextBlock: 1}, stored: []itemblocks.Stored{}}
}

// planItemBlocks plans the index of source, read at `at`, of item itemID against index, what its
// block index holds: the blocks, their ids, the maker each records, the links their mentions
// write and the targets they move. It reads nothing and writes nothing; what it plans is written
// by Queue.
func planItemBlocks(
	index ItemIndex,
	kind ItemKind,
	itemID string,
	at time.Time,
	source itemBlockSource,
) (ItemIndexing, error) {
	tables, err := kind.tables()
	if err != nil {
		return ItemIndexing{}, err
	}
	state, stored := index.state, index.stored
	indexing := ItemIndexing{
		kind: kind, tables: tables, itemID: itemID, at: at,
		bodySHA256: source.bodySum, firstIndexing: !state.indexed, index: index,
	}
	counter := state.nextBlock
	for _, block := range stored {
		if number, ok := blockNumber(block.ID); ok && number >= counter {
			counter = number + 1
		}
	}

	next := source.blocks
	ids, counter, err := source.ids(stored, next, state.revision, counter)
	if err != nil {
		return ItemIndexing{}, err
	}

	byID := make(map[string]itemblocks.Stored, len(stored))
	for _, block := range stored {
		byID[block.ID] = block
	}
	indexing.changed = !state.indexed || state.bodySHA256 != indexing.bodySHA256
	indexing.current = make(map[string]string, len(next))
	for position, block := range next {
		row := itemBlockRow{
			id: ids[position], position: position, nodeType: block.Type, sum: block.Hash,
			excerpt: BlockExcerpt(block.Text, source.origins), text: block.Text,
		}
		if position < len(source.madeBy) {
			row.madeBy = source.madeBy[position]
		}
		indexing.current[row.id] = row.excerpt
		previous, held := byID[row.id]
		delete(byID, row.id)
		if held && previous.Position >= 0 && previous.Hash == row.sum {
			indexing.kept = append(indexing.kept, row)
			if previous.Position != position || previous.Type != block.Type {
				indexing.changed = true
			}
			if excerpt, read := index.excerpts[row.id]; previous.Type != block.Type || read && excerpt != row.excerpt {
				indexing.replyShown = true
			}
			continue
		}
		indexing.written = append(indexing.written, row)
		indexing.changed = true
		indexing.replyShown = indexing.replyShown || held
	}
	for _, block := range stored {
		if _, untaken := byID[block.ID]; untaken && block.Position >= 0 {
			indexing.removed = append(indexing.removed, block.ID)
			indexing.changed = true
			indexing.replyShown = true
		}
	}

	indexing.revision, indexing.nextBlock = state.revision, counter
	if indexing.changed {
		indexing.revision++
		indexing.madeAt = &at
		if !state.indexed && state.edited {
			indexing.madeAt = nil
		}
	}

	// The links the body drops, in the order the index listed them, then those it adds, in the
	// order the insert writes them: the targets the delete and the insert move.
	indexing.pairs = source.pairs(next, ids)
	// An item's links carry no block types, so a pair is its key (blockPairKey) and no link is
	// kept while its types change, as a document's typed block attribute can be.
	written := make(map[blockPairKey]struct{}, len(indexing.pairs))
	for _, pair := range indexing.pairs {
		written[pair.key()] = struct{}{}
	}
	stillHeld := make(map[blockPairKey]struct{}, len(index.held))
	for _, link := range index.held {
		pair := blockPairKey{blockID: link.blockID, kind: link.kind, target: link.target}
		stillHeld[pair] = struct{}{}
		if _, still := written[pair]; !still {
			indexing.dropped = append(indexing.dropped, blockPair{blockID: link.blockID, kind: link.kind, target: link.target})
			indexing.moved = append(indexing.moved, pair.target)
		}
	}
	for _, pair := range indexing.pairs {
		if _, already := stillHeld[pair.key()]; !already {
			indexing.moved = append(indexing.moved, pair.target)
		}
	}
	// A link a block keeps shows that block's excerpt in its target's referenced-by panel, so a
	// block that keeps its id while its excerpt changes names the targets of the links it holds,
	// as a document's reworded block does; a change past the excerpt's runes names none.
	newExcerpts := make(map[string]string, len(indexing.written))
	for _, row := range indexing.written {
		newExcerpts[row.id] = row.excerpt
	}
	for _, pair := range indexing.pairs {
		if previous, held := index.excerpts[pair.blockID]; held {
			if excerpt, rewritten := newExcerpts[pair.blockID]; rewritten && excerpt != previous {
				indexing.moved = append(indexing.moved, pair.target)
			}
		}
	}
	return indexing, nil
}

// Moved is the targets of the block mentions the index inserts or deletes, and of those it keeps
// in a block whose excerpt it changes.
func (i ItemIndexing) Moved() []Target {
	return i.moved
}

// Held is what the item's block index holds once this index is written, which a second index of
// the same item in one transaction plans against, so it sees the rows the first one queued
// (PlanAskParts). It reads the plan alone: the state this index records, the blocks the source
// holds in its order followed by the removed ones, the ones this index removes first, as a read
// after the write orders them (storedItemBlocks), the excerpt of each block the source holds,
// and the links its blocks hold once the reconciliation has run.
func (i ItemIndexing) Held() ItemIndex {
	held := ItemIndex{
		state: itemState{
			indexed: true, revision: i.revision, nextBlock: i.nextBlock,
			bodySHA256: i.bodySHA256, edited: i.index.state.edited,
		},
		stored:   make([]itemblocks.Stored, 0, len(i.index.stored)+len(i.written)),
		excerpts: i.current,
		held:     make([]itemBlockLink, 0, len(i.pairs)),
	}
	for _, rows := range [][]itemBlockRow{i.written, i.kept} {
		for _, row := range rows {
			held.stored = append(held.stored, itemblocks.Stored{
				ID: row.id, Type: row.nodeType, Hash: row.sum, Position: row.position,
			})
		}
	}
	slices.SortFunc(held.stored, func(first, second itemblocks.Stored) int {
		return first.Position - second.Position
	})
	// A block this index removes loses its position at a removed_at later than every earlier
	// removal's, so a read after the write puts it before them, and among themselves by id, the
	// order storedItemBlocks takes. Each keeps the type and the text it was written with.
	var earlier []itemblocks.Stored
	removing := len(held.stored)
	for _, block := range i.index.stored {
		if _, holds := i.current[block.ID]; holds {
			continue
		}
		removed := block.Position < 0
		block.Position = -1
		if removed {
			earlier = append(earlier, block)
			continue
		}
		held.stored = append(held.stored, block)
	}
	slices.SortFunc(held.stored[removing:], func(first, second itemblocks.Stored) int {
		return cmp.Or(cmp.Compare(len(first.ID), len(second.ID)), cmp.Compare(first.ID, second.ID))
	})
	held.stored = append(held.stored, earlier...)
	for _, pair := range i.pairs {
		held.held = append(held.held, itemBlockLink{blockID: pair.blockID, kind: pair.kind, target: pair.target})
	}
	return held
}

// Block is the node id and excerpt of block blockID as the index leaves it, the row its insert
// writes (queueBlocks): what a reply naming a block of an item this transaction is indexing
// reads in place of the stored block (CurrentItemBlock). found is false when the body holds no
// such block.
func (i ItemIndexing) Block(blockID string) (nodeID, excerpt string, found bool) {
	excerpt, found = i.current[blockID]
	if !found {
		return "", "", false
	}
	return string(i.kind) + "/" + i.itemID + "#" + blockID, excerpt, true
}

// BlockText is the whole text of block blockID as the index leaves it, where Block gives the
// excerpt its row stores: the text a reply's quote of that block is checked against. found is
// false when the body holds no such block.
func (i ItemIndexing) BlockText(blockID string) (text string, found bool) {
	for _, rows := range [][]itemBlockRow{i.written, i.kept} {
		for _, row := range rows {
			if row.id == blockID {
				return row.text, true
			}
		}
	}
	return "", false
}

// SettlingForms is the index settling what the forms queues hold for the item (RefsFormsOwed, and
// RefsOneSourceOwed, RefsResultFormsOwed, RefsStoreFormsOwed and RefsDecisionsFormsOwed, which a
// delete from it relays into) in the statement that records it indexed (queueRecordIndexed) and
// the one after it, so the settle costs the write one statement beyond its own. A writer asks for
// it where this index is the last of the writes that index the item's whole text, queued after the
// reconciliation of the
// item's own references: an ask's parts after its question's (Replacement.SettlingForms is the other order).
// That statement is the index's last, so the settle follows every delete of its block edges and
// the references' delete before it, each of which owes the first queue the item (migrations
// 20261117025906-20261117025910).
func (i ItemIndexing) SettlingForms() ItemIndexing {
	i.settleForms = true
	return i
}

// SettlingGrammar is the index settling what the whole grammar's queue holds for the item
// (RefsGrammarOwed) in the statement that records it indexed (queueRecordIndexed), as the
// reconciliation of the item's own references settles it there (queueSettleSourceOwed). A writer
// asks for it, with SettlingForms, where it queues no such reconciliation because it would change
// none of the references the write's read of the item found: an answer to an ask whose question
// still cites what it cited (asks' queueAnswer). The index's settle is then the write's,
// and a row an older build left in that queue is settled as that reconciliation would settle it.
func (i ItemIndexing) SettlingGrammar() ItemIndexing {
	i.settleGrammar = true
	return i
}

// Queue queues the index's writes on a write phase's batch: the item's state row taken first,
// the blocks the body changed and removed, the block texts of a kind that records them, the links
// its blocks hold, and last the statement that records the item indexed (queueRecordIndexed). An
// index that changed what a reply shows of a block of a comment or an ask (replyShown) also names
// the item for the mark of the replies naming those blocks, which the batch sends after every
// other statement (queueReplyListsRaise).
func (i ItemIndexing) Queue(b *store.WriteBatch) {
	i.queueStateLock(b)
	if i.changed {
		i.queueBlocks(b)
		if i.replyShown {
			store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) { queueReplyListsRaise(b, i.kind, i.itemID) })
		}
	}
	store.QueueAsOwner(b, store.OwnerWritesTextReferences, i.queueBlockRefs)
	if i.settles() {
		store.QueueAsOwner(b, store.OwnerWritesTextReferences, i.queueRecordIndexed)
	} else {
		i.queueRecordIndexed(b)
	}
}

func (i ItemIndexing) settles() bool { return i.settleForms || i.settleGrammar }

// replyListsRaise is the key under which every index of a batch names its item for the batch's
// one mark of the replies naming the items' blocks (store.WriteBatch.QueueLast).
const replyListsRaise = "mark the replies naming the blocks a batch indexed"

// raisedItem is a comment or an ask whose blocks an index of the batch changed.
type raisedItem struct {
	kind ItemKind
	id   string
}

// queueReplyListsRaise names the comment or ask itemID for the mark of each reply that names one
// of its blocks (comment_list_mark, migration 20261213074229), which raises the watermark of the
// reply's comment list and marks the reply with it. A reply carries the text of the block it
// answers, and whether it is removed, read from these rows (ReplyBlocks): a block of the comment
// it answers, or a part of the ask it was asked under. The list's validator stands on that
// watermark (api's ReadCommentListBasis), and the triggers that mark a comment watch comments,
// comment_mentions and comment_deliveries, none of which an index of an item's blocks writes. The
// block-index reconciliation (IndexOwedItemBlocks) and a re-index under this build's grammar
// (ReindexOwed, ReindexScopeSource) write an item's blocks with no event and no row of those tables, so without
// this mark a reader of the list kept the old text, or was answered 304 for it, until the list's
// next write (INFRA-4345 R22). The mark names the reply, as a write of the reply's own row would,
// so a list kept at the old watermark is read again from the marked rows (api's
// commentList.continuedBy refuses a raise that marks no comment).
//
// The mark holds each list's watermark row until the transaction commits, and a writer of a
// comment marks under the same row at its own commit, while it may hold a row this batch takes
// later: the state row of the next item the batch indexes, an item of another owner where no one
// owner lock covers the batch, as at the boot's restoration, which holds the copy locks alone. So
// the batch marks every reply once, in one statement sent after every other statement of the
// batch (store.WriteBatch.QueueLast), in the order of the replies' lists.
func queueReplyListsRaise(b *store.WriteBatch, kind ItemKind, itemID string) {
	if kind != ItemComment && kind != ItemAsk {
		return
	}
	b.QueueLast(replyListsRaise, raisedItem{kind: kind, id: itemID}, replyListsRaiseStatement)
}

// replyListsRaiseStatement is the one statement of the batch's mark over the items its indexes
// named (queueReplyListsRaise): the replies are read by their indexed replies_to_block, so items
// whose blocks no reply names mark nothing, and each reply is marked once, in the order of its
// list and then of its id. The mark is volatile, so Postgres runs it after the sort
// (make_sort_input_target), reply by reply in that order.
func replyListsRaiseStatement(values []any) (string, string, []any) {
	comments, asks := []string{}, []string{}
	for _, value := range values {
		if item := value.(raisedItem); item.kind == ItemAsk {
			asks = append(asks, item.id)
		} else {
			comments = append(comments, item.id)
		}
	}
	return fmt.Sprintf("mark the replies naming the blocks of %d comments and %d asks", len(comments), len(asks)), `
		select comment_list_mark(replies.issue_key, replies.artifact_id, replies.id)
		from (
			select reply.issue_key, reply.artifact_id, reply.id
			from comment_blocks b join comments reply on reply.replies_to_block = b.node_id
			where b.comment_id = any($1::uuid[])
			union
			select reply.issue_key, reply.artifact_id, reply.id
			from ask_blocks b join comments reply on reply.replies_to_block = b.node_id
			where b.ask_id = any($2::uuid[])
		) replies
		order by replies.issue_key, replies.artifact_id, replies.id
	`, []any{comments, asks}
}

// queueRecordIndexed queues the statement that records the item indexed from the text whose sum
// is bodySHA256, at the revision with nextBlock as the next block number, clears the block index's
// marker and leaves the window arm's standing. With
// settleForms it also deletes the item's row of refs_forms_owed, in the same statement
// (SettlingForms): the statement is the index's last, so the delete follows every delete of its
// block edges. With settleGrammar it deletes the item's row of refs_grammar_owed there too
// (SettlingGrammar), which relays nothing. The item's rows of refs_one_source_owed,
// refs_result_forms_owed, refs_store_forms_owed and refs_decisions_forms_owed, which the forms
// delete relays at the end of its statement, and its rows of the two bootstrap queues are deleted
// by a statement after it (settleRelayedFormsStatement), never by the one that relays them.
//
// The windows of these blocks are not written by this index. The block-index tick's window arm
// writes them in a transaction of its own (docs.windowItem, WriteItemWindows), so a write holds
// the owner it took - the lock every writer of the item takes - for its own rows alone.
//
// What a reader meets for it: a comment's windows, and so its hits in meaning search, appear one
// reconciliation tick after the write rather than within it, and a window of text an edit removed
// stands until that tick rewrites the owner's set.
//
// The two markers part here. owed_at is this write's to settle: the blocks it names are the
// blocks this transaction wrote. windows_owed_at is not, since the windows of those blocks are
// the window arm's, and only the statement that writes them clears it (clearItemWindowsOwed,
// ItemsOwedWindows). It is left at the time it already carries - the trigger of the write that
// owes these blocks set it in that write's own transaction - and set to now() for an index no
// such write marked, a rebuild or an item an older build left behind, so that an index and the
// marker for the windows it did not write are one statement of one transaction: a crash after it
// leaves the item owed its windows rather than silently windowless.
//
// An item indexed to no block is marked like any other, and the arm lists it: a comment whose
// body is empty holds none (api's WriteComment takes such a comment when it carries a
// suggestion), and so does one whose last block an edit removed, which still holds the windows
// of the text it had. The sum written here is what the arm finds it by, since it has no current
// block row to be found by (ItemsOwedWindows, INFRA-988).
//
// A document's version write does the same, in the same shape: it records the blocks and marks
// the document owed its windows in the one transaction, for the tick's arm to write
// (BlockIndexing.Queue, DocumentsOwedWindows). That write is the statement INFRA-988 measured as
// the write path's blocker - 9.7% of an hour's database time over 31,241 calls at a 114.3 ms
// mean, holding the issue row while a comment's `select status, closed_at is null from issues
// where key = $1 for no key update` waited on it - and the two window writes are told apart in
// pg_stat_statements by their state query: an item's reads `with state as ( update
// comment_block_state s set …)`, a document's `with state as ( update document_block_versions v
// set windows_owed_at = null …)`.
func (i ItemIndexing) queueRecordIndexed(b *store.WriteBatch) {
	const owed = `owed_at = null, windows_owed_at = coalesce(windows_owed_at, now())`
	what := fmt.Sprintf("record the blocks of %s %s indexed", i.kind, i.itemID)
	statement := `
		update ` + i.tables.state + ` set revision = $2, next_block = $3, body_sha256 = $4, ` + owed + `
		where ` + i.tables.item + ` = $1::uuid
	`
	args := []any{i.itemID, i.revision, i.nextBlock, i.bodySHA256}
	if i.settles() {
		args = append(args, string(i.kind))
		var settles []string
		if i.settleGrammar {
			settles = append(settles, fmt.Sprintf(`grammar as (delete from refs_grammar_owed where kind = $%d and id = $1::uuid)`, len(args)))
		}
		if i.settleForms {
			settles = append(settles, fmt.Sprintf(`settled as (delete from refs_forms_owed where kind = $%d and id = $1::uuid)`, len(args)))
		}
		statement = `with ` + strings.Join(settles, ", ") + ` ` + statement
	}
	b.Queue(what, statement, args...)
	// kept for one release: decisions-ref-repair
	// kept for one release: store-forms-ref-repair
	// kept for one release: result-forms-ref-repair
	// kept for one release: one-source-ref-repair
	if i.settleForms {
		b.Queue(fmt.Sprintf("settle the relayed forms index owed by %s %s", i.kind, i.itemID),
			settleRelayedFormsStatement, string(i.kind), i.itemID)
	}
}
