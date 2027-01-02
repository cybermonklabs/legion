package refs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ItemKind is the kind of item whose blocks a call of this file writes: a comment, or an ask,
// whose blocks are the parts of its question, options and answer (PlanAskParts). It names the
// tables a call writes and is never caller input. ItemMessage names a message of a build before
// release 1 in the graph's node and edge kinds alone: a message is a moved post, whose blocks are
// its comment's, and no call writes or reads a message's own tables.
type ItemKind string

const (
	ItemComment ItemKind = "comment"
	ItemMessage ItemKind = "message"
	ItemAsk     ItemKind = "ask"
)

// itemTables is the storage of one item kind and its blocks: the items table, the blocks table,
// the column naming the item in every block table, the state table, the block mentions table and
// the table of each revision's block texts. makers is whether a block of the kind records its own
// maker (made_by): an ask's answer part was made by whoever answered, where every block of a
// comment was made by its author.
type itemTables struct {
	kind                                    ItemKind
	items, blocks, item, state, refs, texts string
	makers                                  bool
}

func (kind ItemKind) tables() (itemTables, error) {
	switch kind {
	case ItemComment:
		return itemTables{kind: ItemComment, items: "comments", blocks: "comment_blocks", item: "comment_id", state: "comment_block_state", refs: "comment_block_refs", texts: "comment_block_texts"}, nil
	case ItemAsk:
		return itemTables{kind: ItemAsk, items: "asks", blocks: "ask_blocks", item: "ask_id", state: "ask_block_state", refs: "ask_block_refs", texts: "ask_block_texts", makers: true}, nil
	}
	return itemTables{}, fmt.Errorf("index the blocks of a %q: not an item kind", string(kind))
}

// postMarkColumns is the three columns of alias, a row of the kind's items table, that a read
// carries beside a comment's text, a message's among them: edited_at, deleted_at and deleted_by,
// in that order, which postMarks reads. An ask is no post a correction marks - no author deletes one, and
// its own edit (asks.edited_at) is its question's, which its own reads carry - so for an ask
// they are three nulls.
func (kind ItemKind) postMarkColumns(alias string) string {
	if kind == ItemAsk {
		return `null::timestamptz, null::timestamptz, null::jsonb`
	}
	return alias + `.edited_at, ` + alias + `.deleted_at, ` + alias + `.deleted_by`
}

func (kind ItemKind) andOwned(alias string) string {
	if kind != ItemComment {
		return ""
	}
	return ` and ` + ownedComment(alias)
}

// postMarks is the three columns postMarkColumns selects as a read carries them: the time of the
// last edit as it stands, and the delete mark as model.DeletedPostMark decodes it, the one
// decoder of that mark.
type postMarks struct {
	editedAt, deletedAt *time.Time
	deletedBy           []byte
}

// targets are the scan targets of postMarkColumns' three columns, in its order.
func (marks *postMarks) targets() []any {
	return []any{&marks.editedAt, &marks.deletedAt, &marks.deletedBy}
}

// deleted is the delete mark the columns hold, nil and nil for a post that stands.
func (marks postMarks) deleted() (*time.Time, *model.Actor, error) {
	return model.DeletedPostMark(marks.deletedAt, marks.deletedBy)
}

// ItemTable is where the items of this kind are stored: the table holding the items themselves
// ("comments"), and the column naming one of them, which every table keyed by an item carries
// ("comment_id"). It is the one map of a kind to its storage, which a caller outside this
// package reads rather than restating (api's postHistoryOwner, whose post_body_history is keyed
// by this column).
func (kind ItemKind) ItemTable() (items, item string, err error) {
	tables, err := kind.tables()
	if err != nil {
		return "", "", err
	}
	return tables.items, tables.item, nil
}

// windowsMark is the kind under which refs_forms_owed says that the windows of a comment or a question are owed.
func (kind ItemKind) windowsMark() string { return string(kind) + "_windows" }

// BlockKind is the storage kind of a block of an item of this kind, in graph_edges and refs:
// comment_block, message_block or ask_block. The API names every block node kind block; the
// storage kind keeps a build that predates item blocks from counting or resolving their rows
// (TargetOf).
func (kind ItemKind) BlockKind() string {
	return string(kind) + "_block"
}

// WindowKind is the embeddings kind of a window of an item's blocks: comment_block,
// message_block, and ask_part for an ask, whose blocks are the parts of its question, options
// and answer rather than blocks of a body.
func (kind ItemKind) WindowKind() string {
	if kind == ItemAsk {
		return "ask_part"
	}
	return kind.BlockKind()
}

// refsHoldBlockLinks is whether an item's own refs rows hold every mention its blocks hold: a
// comment's do, since its row and its blocks are read from the one body, and an ask's do not,
// since its row holds its question's links alone, so a link written in an option
// or in the answer is in ask_block_refs and in no refs row of the ask. The out statement of the
// references read reads the links of an item's blocks from its block mentions table where this is
// false, and from its refs rows alone where it is true (linksOutQuery).
func (kind ItemKind) refsHoldBlockLinks() bool {
	return kind == ItemComment
}

// WindowOwnerKey is the owner key of the windows of item itemID: `<kind>/<uuid>`, the id
// grammar the item's block nodes already use (ParseItemBlockNode), so a window's id reads as
// `<kind>/<uuid>#<the first block it covers>`.
func (kind ItemKind) WindowOwnerKey(itemID string) string {
	return string(kind) + "/" + itemID
}

// ParseItemBlockNode reads an item block's node id: the kind of item it is a block of, that
// item's uuid and the block's id. That id is `<item kind>/<item uuid>#<block id>` -
// `comment/<uuid>#b2`, `message/<uuid>#b1`, `ask/<uuid>#b3` for a part of an ask - the one
// shape every block table's node_id column holds, which text.TargetID writes for a reference to
// one and the index writes into the rows. ok is false for any other text — a document block's
// node id, which is its document's ref_key and names no item kind (`KEY/slug#b2`), and a kind
// this build does not know among them.
func ParseItemBlockNode(nodeID string) (kind ItemKind, itemID, blockID string, ok bool) {
	item, blockID, found := strings.Cut(nodeID, "#")
	if !found {
		return "", "", "", false
	}
	name, itemID, found := strings.Cut(item, "/")
	if !found {
		return "", "", "", false
	}
	kind = ItemKind(name)
	if kind != ItemComment && kind != ItemMessage && kind != ItemAsk {
		return "", "", "", false
	}
	return kind, itemID, blockID, true
}

// CarriedEdit is the block ids an edit of a comment carries (PATCH /api/v1/comments/{id}'s and
// PATCH /api/v2/comments/{id}'s `blocks` and `base_revision`): the comment's revision the editor
// read its blocks at, and each carried block's id with its From in UTF-16 code units into the body
// the edit writes, in body order.
type CarriedEdit struct {
	BaseRevision int
	Blocks       []itemblocks.Carried
}

// itemBlockSource is one reading of an item's blocks, which the index writes: the blocks in
// order, the sum of the text they were read from (the state row's body_sha256), the server's
// origins, whose dashboard URLs each block's excerpt is cut around, how each takes its id against the
// blocks the item holds, and the links the blocks hold
// once their ids are known. The context the blocks are embedded with is not read here: the index
// records the blocks alone, and the window arm reads that context for itself when it writes the
// windows (itemWindowText).
type itemBlockSource struct {
	blocks  []itemblocks.Block
	bodySum string
	origins text.Origins
	ids     func(stored []itemblocks.Stored, next []itemblocks.Block, revision, counter int) ([]string, int, error)
	// from and to are the places of a comment's blocks in its body, in characters, and answeredBy is who
	// gave a question's answer.
	from, to   []int32
	answeredBy *string
	pairs      func(next []itemblocks.Block, ids []string) []blockPair
}

// itemBodySource is the reading of an item's blocks that a body makes, which PlanItemIndex
// plans: the blocks body splits into, the sum its state row records, the ids the
// carried spans or the text give them, and the links the mentions of located write. A comment's
// blocks record no maker of their own, so the source names none.
func itemBodySource(kind ItemKind, body string, origins text.Origins, located []text.Located, carried *CarriedEdit) itemBlockSource {
	blocks := itemblocks.Split(body)
	var from, to []int32
	if kind == ItemComment {
		from, to = inCharacters(body, blocks)
	}
	return itemBlockSource{
		blocks:  blocks,
		bodySum: itemblocks.BodySHA256(body),
		origins: origins,
		from:    from,
		to:      to,
		ids: func(stored []itemblocks.Stored, next []itemblocks.Block, revision, counter int) ([]string, int, error) {
			if carried != nil && kind == ItemComment && carried.BaseRevision == revision {
				spans, err := itemblocks.ReadCarried(stored, body, carried.Blocks)
				if err != nil {
					return nil, 0, err
				}
				ids, counter := itemblocks.Carry(stored, next, spans, counter)
				return ids, counter, nil
			}
			ids, counter := itemblocks.Align(stored, next, counter, nil)
			return ids, counter, nil
		},
		pairs: func(next []itemblocks.Block, ids []string) []blockPair {
			return itemBlockPairs(next, ids, located)
		},
	}
}

// TombstoneItem queues, on a write phase's batch, what the delete of comment itemID
// writes to the tables of its blocks besides the index of its cleared body. The caller holds the
// item's owner lock, as every writer of the item does (LockItemOwner), and has queued before this
// the update that clears the item's own body column and the index of that empty body.
//
// The body has three copies beside that column, and the delete takes it out of each in its one
// transaction:
//
//   - the present edition, which the caller indexes again from the empty body, planned in its read
//     phase (api's clearDeletedPostBody, PlanItemWrite): the empty body splits into no block, so
//     the next edition has no part and no words, and each block mention goes (PlanItemIndex,
//     ItemIndexing.Queue). The words that it replaces stay, as the words of an edit do
//     (ItemIndexing.Replacing).
//   - the excerpts and the texts of its blocks in the old tables, which the release before serves.
//     The trigger of text_editions clears them for a comment that is deleted (text_editions_to_old).
//   - the item's embedding windows. The windows of an item left with no block are none, so the
//     statement that writes an item's windows (writeWindows) deletes every window the item held,
//     enqueues none, stamps the empty state the index leaves its blocks in and clears the marker
//     that listed it (clearItemWindowsOwed), so no meaning search finds the deleted item once
//     the delete commits. It is the write the window arm makes (WriteItemWindows) with nothing
//     of the item to read - the cleared body and its blocks are rows this transaction has only
//     queued - and it is queued after the index, whose record of the item indexed leaves that
//     marker set (queueRecordIndexed). The keyword arm drops the item with its body, and for a
//     hit of a deleted item all the same, which no path of this build produces, search stamps
//     the item's delete mark as the backstop (api's stampSearchPostMarks).
//
// It reads nothing.
func TombstoneItem(b *store.WriteBatch, kind ItemKind, itemID string) error {
	tables, err := kind.tables()
	if err != nil {
		return err
	}
	return queueWindows(b, kind.WindowKind(), kind.WindowOwnerKey(itemID), nil, clearItemWindowsOwed(tables, itemID))
}

// ItemIndex is what a comment's or an ask's block index holds: its state row, every
// block the item ever held with the stored excerpt of each current one, and the block mentions
// those blocks hold; for an ask, also the targets of its own references, read beside them
// (HeldRefs). The state row is the row of the item's present edition in text_editions.
type ItemIndex struct {
	state    itemState
	stored   []itemblocks.Stored
	excerpts map[string]string
	held     []itemBlockLink
	refs     []Target
	refsRead bool
	edition  presentEdition
}

// itemBlockLink is one stored block mention of an item: the block holding it, the edge kind and
// the target, the columns the reconciliation matches a link on.
type itemBlockLink struct {
	blockID string
	kind    graphstore.LinkKind
	target  Target
}

// ReadItemIndex reads what q holds of comment or ask itemID's block index: its state
// row, the blocks it holds and their mentions. An item no block-aware build indexed holds no block
// and no block mention - the index writes them in the transaction that marks the state indexed, and
// a state row goes only with its item - and so does one whose row q does not hold yet, the item
// whose insert the calling transaction has queued.
func ReadItemIndex(ctx context.Context, q store.Queryer, kind ItemKind, itemID string) (ItemIndex, error) {
	tables, err := kind.tables()
	if err != nil {
		return ItemIndex{}, err
	}
	index, err := scanPresentEdition(q.QueryRow(ctx, presentEditionStatement(tables), itemID), tables, itemID)
	if err != nil {
		return ItemIndex{}, err
	}
	return readIndexOf(ctx, q, kind, tables, itemID, index)
}

// ItemIndexRead is ReadItemIndex with its first read, the item's state row, queued on a batch
// (QueueItemIndex) that its caller sends with other reads in one round trip, and with the reads
// after it queued there too where the caller asked for the whole index (QueueWholeItemIndex).
type ItemIndexRead struct {
	kind   ItemKind
	tables itemTables
	itemID string
	// whole says the item's blocks and their mentions were queued beside its state row.
	whole bool
	index ItemIndex
}

// QueueItemIndex queues in b the first read of ReadItemIndex for comment or ask itemID,
// its state row. Once the caller has sent b, the read's Index answers the index.
func QueueItemIndex(b *pgx.Batch, kind ItemKind, itemID string) (*ItemIndexRead, error) {
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	read := &ItemIndexRead{kind: kind, tables: tables, itemID: itemID}
	b.Queue(presentEditionStatement(tables), itemID).QueryRow(func(row pgx.Row) error {
		var err error
		read.index, err = scanPresentEdition(row, tables, itemID)
		return err
	})
	return read, nil
}

// QueueWholeItemIndex is QueueItemIndex with every read of ReadItemIndex queued in b, in its
// order: the state row, the item's blocks, and their mentions (for an ask, with the targets of its
// own references, HeldRefs). The two reads after the state go out before it is known, so they run
// whatever it says, and Index answers what they found only where it says a block-aware build
// indexed the item, as ReadItemIndex reads them only then: an item never indexed holds no block
// and no mention, so for it they are two statements of the batch that find nothing. Once the
// caller has sent b, Index reads nothing more.
func QueueWholeItemIndex(ctx context.Context, tx pgx.Tx, b *pgx.Batch, kind ItemKind, itemID string) (*ItemIndexRead, error) {
	read, err := QueueItemIndex(b, kind, itemID)
	if err != nil {
		return nil, err
	}
	read.whole = true
	b.Queue(removedPartsStatement(read.tables), itemID).Query(func(rows pgx.Rows) error {
		return read.index.scanRemovedParts(rows, read.tables, itemID)
	})
	query, args, refsRead := heldItemBlockLinksQuery(kind, read.tables, itemID)
	err = store.QueueReadAsOwner(ctx, tx, b, store.OwnerWritesTextReferences, func(b *pgx.Batch) {
		b.Queue(query, args...).Query(func(rows pgx.Rows) error {
			var err error
			if read.index.held, read.index.refs, err = scanHeldItemBlockLinks(rows, kind, itemID); err != nil {
				return err
			}
			read.index.refsRead = refsRead
			return nil
		})
	})
	return read, err
}

// Index is what ReadItemIndex answers, once the batch QueueItemIndex queued the state read on has
// run. As ReadItemIndex does, it reads the item's blocks and their mentions in q only when that
// state says a block-aware build indexed the item, so an item never indexed costs no more read;
// a read QueueWholeItemIndex queued has read them already, and reads nothing in q.
func (r *ItemIndexRead) Index(ctx context.Context, q store.Queryer) (ItemIndex, error) {
	if !r.whole || !r.index.state.indexed || r.index.edition.open != nil {
		return readIndexOf(ctx, q, r.kind, r.tables, r.itemID, r.index)
	}
	return r.index, nil
}

// readIndexOf is the item's index given its state row: the blocks it holds and their mentions,
// read in q only for an item the state says is indexed, and none for one it says is not. A text
// that stood in table_copy_open can have mentions and no edition, so its mentions are read too.
func readIndexOf(ctx context.Context, q store.Queryer, kind ItemKind, tables itemTables, itemID string, index ItemIndex) (ItemIndex, error) {
	if tx, inTx := q.(pgx.Tx); inTx && index.edition.open != nil {
		if err := buildOpenEditions(ctx, tx, kind, itemID, *index.edition.open); err != nil {
			return ItemIndex{}, err
		}
		var err error
		if index, err = scanPresentEdition(tx.QueryRow(ctx, presentEditionStatement(tables), itemID), tables, itemID); err != nil {
			return ItemIndex{}, err
		}
		index.edition.late = true
	}
	if !index.state.indexed && !index.edition.late {
		return ItemIndex{state: index.state, stored: []itemblocks.Stored{}, edition: index.edition}, nil
	}
	err := index.readRemovedParts(ctx, q, tables, itemID)
	if err != nil {
		return ItemIndex{}, err
	}
	if index.held, index.refs, index.refsRead, err = heldItemBlockLinks(ctx, q, kind, tables, itemID); err != nil {
		return ItemIndex{}, err
	}
	return index, nil
}

// HeldRefs is the targets of the item's own references as the read of its index found them,
// with HeldTargets' predicate, and whether that read made them: the read of an indexed ask's
// index makes them in the statement that reads its parts' links (heldItemBlockLinks), so a write
// of the ask's parts alone plans its question's reconciliation against them (PlanReplaceFrom)
// with no read of its own. An index that did not read them - another kind's, an ask's no
// block-aware build indexed, one planned rather than read (ItemIndexing.Held) - answers false,
// and its caller reads them (HeldTargets).
func (i ItemIndex) HeldRefs() ([]Target, bool) {
	return i.refs, i.refsRead
}

// Edited is the index with the item marked edited, which an edit's own read of the item does not
// show when the update that sets edited_at is queued and has not run. It matters at a first
// indexing alone: the blocks of a comment or an ask edited before this write were made at a time
// the item never recorded, so they record none (PlanItemIndex, madeAt).
func (i ItemIndex) Edited() ItemIndex {
	i.state.edited = true
	return i
}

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
	// from and to are the places of a comment's blocks in its body, in characters, and answeredBy is who
	// gave a question's answer.
	from, to   []int32
	answeredBy *string
	replaced   []replacedWords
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
// drain of the owed indexes takes too (ReindexOwed) - and the index's first queued statement takes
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

// IndexItem is ReadItemIndex, PlanItemIndex and ItemIndexing.Queue back to back, the queued
// statements run at once as a batch of their own (store.RunWrite), and returns the targets of the
// block mentions it moved (ItemIndexing.Moved). A transaction that decides everything before it
// writes calls the three apart and queues the writes in its write phase.
func IndexItem(
	ctx context.Context,
	tx pgx.Tx,
	kind ItemKind,
	itemID, body string,
	origins text.Origins,
	at time.Time,
	located []text.Located,
	carried *CarriedEdit,
) ([]Target, error) {
	index, err := ReadItemIndex(ctx, tx, kind, itemID)
	if err != nil {
		return nil, err
	}
	indexing, err := PlanItemIndex(index, kind, itemID, body, origins, at, located, carried)
	if err != nil {
		return nil, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		return nil
	}); err != nil {
		return nil, err
	}
	return indexing.Moved(), nil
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
		from: source.from, to: source.to, answeredBy: source.answeredBy,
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
		indexing.current[row.id] = row.excerpt
		previous, held := byID[row.id]
		delete(byID, row.id)
		if held && previous.Position >= 0 && previous.Hash == row.sum {
			indexing.kept = append(indexing.kept, row)
			if previous.Position != position || previous.Type != block.Type {
				indexing.changed = true
			}
			if previous.Type != block.Type || index.excerptChanges(row, source.origins) {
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
	rewritten := make(map[string]bool, len(indexing.written))
	for _, row := range indexing.written {
		rewritten[row.id] = index.excerptChanges(row, source.origins)
	}
	for _, pair := range indexing.pairs {
		if rewritten[pair.blockID] {
			indexing.moved = append(indexing.moved, pair.target)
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
// after the write orders them (removedPartsStatement), the excerpt of each block the source holds,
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
	held.edition = i.nextEdition()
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
	// order removedPartsStatement takes. Each keeps the type and the text it was written with.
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
// other statement (queueReplyListsRaise). So does an index of words that had no edition until now: the lists
// showed the item with the parts of its older words.
func (i ItemIndexing) Queue(b *store.WriteBatch) {
	i.queueEdition(b)
	if late := i.index.edition.late; late || i.changed && i.replyShown {
		store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {
			queueReplyListsRaise(b, raisedItem{kind: i.kind, id: i.itemID, late: late})
		})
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

// raisedItem is a comment or an ask whose blocks an index of the batch changed. A late one had words without an
// edition of them, so its own row in the comment list changes too.
type raisedItem struct {
	kind ItemKind
	id   string
	late bool
}

// queueReplyListsRaise names a comment or an ask for the mark of each reply that names one
// of its blocks (comment_list_mark, migration 20261213074229), which raises the watermark of the
// reply's comment list and marks the reply with it. A reply carries the text of the block it
// answers, and whether it is removed, read from these rows (ReplyBlocks): a block of the comment
// it answers, or a part of the ask it was asked under. The list's validator stands on that
// watermark (api's ReadCommentListBasis), and the triggers that mark a comment watch comments,
// comment_mentions and comment_deliveries, none of which an index of an item's blocks writes. The
// drain of the owed indexes (ReindexOwed) and the re-index after a change of scope
// (ReindexScopeSource) write an item's blocks with no event and no row of those tables, so without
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
func queueReplyListsRaise(b *store.WriteBatch, item raisedItem) {
	if item.kind != ItemComment && item.kind != ItemAsk {
		return
	}
	b.QueueLast(replyListsRaise, item, replyListsRaiseStatement)
}

// replyListsRaiseStatement is the one statement of the batch's mark over the items its indexes
// named (queueReplyListsRaise): the replies are read by their indexed replies_to_block, so items
// whose blocks no reply names mark nothing, and each reply is marked once, in the order of its
// list and then of its id. The mark is volatile, so Postgres runs it after the sort
// (make_sort_input_target), reply by reply in that order.
func replyListsRaiseStatement(values []any) (string, string, []any) {
	comments, asks, late := []string{}, []string{}, []string{}
	for _, value := range values {
		if item := value.(raisedItem); item.kind == ItemAsk {
			asks = append(asks, item.id)
		} else {
			comments = append(comments, item.id)
			if item.late {
				late = append(late, item.id)
			}
		}
	}
	return fmt.Sprintf("mark the replies naming the blocks of %d comments and %d asks", len(comments), len(asks)), `
		select comment_list_mark(replies.issue_key, replies.artifact_id, replies.id)
		from (
			select reply.issue_key, reply.artifact_id, reply.id
			from (
				select distinct 'comment/' || e.comment_id || '#' || part.id as node_id
				from text_editions e cross join unnest(e.part_ids) as part (id)
				where e.comment_id = any($1::uuid[])
				union all
				select distinct 'ask/' || e.ask_id || '#' || part.id
				from text_editions e cross join unnest(e.part_ids) as part (id)
				where e.ask_id = any($2::uuid[])
			) b join comments reply on reply.replies_to_block = b.node_id
			union
			select c.issue_key, c.artifact_id, c.id from comments c where c.id = any($3::uuid[])
		) replies
		order by replies.issue_key, replies.artifact_id, replies.id
	`, []any{comments, asks, late}
}

func (i ItemIndexing) queueRecordIndexed(b *store.WriteBatch) {
	what := fmt.Sprintf("mark %s %s owed its windows", i.kind, i.itemID)
	statement := `insert into refs_forms_owed (kind, id) values ($2, $1::uuid) on conflict (kind, id) do nothing`
	args := []any{i.itemID, i.kind.windowsMark()}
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

func clearItemWindowsOwed(tables itemTables, itemID string) blockState {
	return blockState{
		before: `cleared as (delete from refs_forms_owed where kind = $6 and id = $5::uuid),`,
		query: `select coalesce(max(e.text_sha256), '') as block_state from text_editions e
		        where e.` + tables.item + ` = $5::uuid and e.words_in = 'item'`,
		args: []any{itemID, tables.kind.windowsMark()},
	}
}

// itemState is an item's state row as the index found it: whether a block-aware build indexed it
// before (a revision above 0), its revision and next block number, the sum of the text it was
// last indexed from, and whether the item was edited (edited_at set).
type itemState struct {
	indexed    bool
	revision   int
	nextBlock  int
	bodySHA256 string
	edited     bool
}

// heldItemBlockLinks is the block mentions the item's blocks hold, so the index knows what it
// moves before it writes. For an ask the same statement reads the targets of the ask's own refs rows
// too, with the predicate HeldTargets reads them by (refs, read true): a write of an ask's parts
// alone reconciles its question's references after them (PlanAskParts), and plans that against
// these rows rather than a read of its own (ItemIndex.HeldRefs).
func heldItemBlockLinks(ctx context.Context, q store.Queryer, kind ItemKind, tables itemTables, itemID string) (held []itemBlockLink, refs []Target, read bool, err error) {
	query, args, read := heldItemBlockLinksQuery(kind, tables, itemID)
	rows, err := queryAsOwner(ctx, q, store.OwnerWritesTextReferences, query, args...)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read the block mentions of %s %s: %w", kind, itemID, err)
	}
	if held, refs, err = scanHeldItemBlockLinks(rows, kind, itemID); err != nil {
		return nil, nil, false, err
	}
	return held, refs, read, nil
}

// heldItemBlockLinksQuery is heldItemBlockLinks' statement and its arguments, and whether it
// reads the targets of the item's own references too, which it does for an ask alone.
func heldItemBlockLinksQuery(kind ItemKind, tables itemTables, itemID string) (query string, args []any, refsRead bool) {
	if kind == ItemAsk {
		return `
			select block_id, kind, to_kind, to_id from ask_block_refs where ask_id = $1::uuid
			union all
			select null, null, to_kind, to_id from refs where from_kind = 'ask' and from_id = $2 and to_kind = any($3)
		`, []any{itemID, itemID, nodeKinds}, true
	}
	return `
		select block_id, kind, to_kind, to_id from ` + tables.refs + ` where ` + tables.item + ` = $1::uuid
	`, []any{itemID}, false
}

// scanHeldItemBlockLinks reads the rows heldItemBlockLinksQuery's statement returns: the block
// mentions, and apart from them each row that names no block, a target of the item's own refs.
func scanHeldItemBlockLinks(rows pgx.Rows, kind ItemKind, itemID string) ([]itemBlockLink, []Target, error) {
	defer rows.Close()
	held, refs := []itemBlockLink{}, []Target{}
	for rows.Next() {
		var blockID, linkKind *string
		var target Target
		if err := rows.Scan(&blockID, &linkKind, &target.Kind, &target.ID); err != nil {
			return nil, nil, fmt.Errorf("scan a block mention of %s %s: %w", kind, itemID, err)
		}
		if blockID == nil || linkKind == nil {
			refs = append(refs, target)
			continue
		}
		held = append(held, itemBlockLink{blockID: *blockID, kind: graphstore.SchemaLink(*linkKind), target: target})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the block mentions of %s %s: %w", kind, itemID, err)
	}
	return held, refs, nil
}

// blockNumber is the number of block id b<N>.
func blockNumber(id string) (int, bool) {
	digits, ok := strings.CutPrefix(id, "b")
	if !ok {
		return 0, false
	}
	number, err := strconv.Atoi(digits)
	return number, err == nil
}

// itemBlockRow is one current block the index writes: its id, position, type, identity hash,
// excerpt and text.
type itemBlockRow struct {
	id       string
	position int
	nodeType string
	sum      string
	excerpt  string
	text     string
}

// itemBlockPairs is each distinct link the mentions in located write from the block of next
// (whose ids are ids) whose [From, To) holds the mention's start. A mention no block holds, and
// an external URL, write none. next's blocks are top-level, apart and in body order, and located
// is in offset order, so blockPairs' innermost holder is the one block holding each start.
func itemBlockPairs(next []itemblocks.Block, ids []string, located []text.Located) []blockPair {
	nodes := make([]pmdoc.BlockOffset, len(next))
	for index, block := range next {
		nodes[index] = pmdoc.BlockOffset{ID: ids[index], From: block.From, To: block.To}
	}
	return blockPairs(everyBlock(nodes), located, nil)
}

func (i ItemIndexing) queueBlockRefs(b *store.WriteBatch) {
	kind, tables, itemID, pairs := i.kind, i.tables, i.itemID, i.pairs
	if len(i.dropped) > 0 {
		blockIDs, kinds, toKinds, toIDs := pairColumns(i.dropped)
		b.QueueList(len(i.dropped), fmt.Sprintf("delete the block mentions %s %s dropped", kind, itemID), `
			`+namedLinks("", "")+`
			delete from `+tables.refs+` r using p where r.`+tables.item+` = p.owner_id and `+isLinkOfItsBlock+`
		`, itemID, blockIDs, kinds, toKinds, toIDs)
	}
	if len(pairs) == 0 {
		return
	}
	blockIDs, kinds, toKinds, toIDs := pairColumns(pairs)
	b.QueueList(len(pairs), fmt.Sprintf("record the block mentions of %s %s", kind, itemID), `
		`+namedLinks("", "")+`
		insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
		select $1::uuid, p.block_id, $6::text || '/' || $1::uuid::text || '#' || p.block_id, p.to_kind, p.to_id, p.kind,
		       coalesce(case when $8::boolean then r.created_at end, $7::timestamptz), case when $8::boolean then r.source_seq end
		from p
		left join refs r on r.from_kind = $6 and r.from_id = any(array[p.owner_id::text]) and `+isNamedTarget+`
		where true`+store.EndListPlan(len(pairs))+`
		on conflict (`+tables.item+`, block_id, to_kind, to_id, kind) do nothing
	`, itemID, blockIDs, kinds, toKinds, toIDs, string(kind), i.at, i.firstIndexing)
}

// LockItemOwner takes the lock of the owner of comment or ask itemID - its issue, or
// the document a comment or an ask on a document hangs on - which every writer of the item
// takes, and returns it with whether the item is still there: one deleted since it was listed took
// the rows of its parts with it (on delete cascade), so nothing is owed of it. A direct post, whose
// conversation is no owner, has none: it takes the post's row instead (LockCommentOwners), the
// lock its drains (readSourceUnderOwner) and its api writers (lockDirectPost) take.
//
// It is the lock every writer of a comment, an ask or one of the rows of their parts
// takes before it writes that row, inside and outside this package: the window arm here
// (WriteItemWindows), the serving routes through their own helpers (api's lockedComment and
// lockCommentOwner, docs' lockArtifactOwner), and the anchor artifact spelling fill, which
// takes it here, one row at a time (docs.respellAnchorArtifact). A writer that reads what it writes reads
// it in a statement after this one, never in the same one.
//
// It takes no row lock of an item an owner holds. main took the item's row `for no key update`
// where this lock now stands, which gives the transaction a transaction id to hold through
// everything it then reads and plans; an advisory lock gives it none (store.LockOwner). The reads
// this lock guards come in the statements after it, so each sees what the lock's previous holder
// committed.
//
// What main's row lock covered and this lock does not: the row lock excluded every writer of
// that row, whether or not that writer held the owner's lock, where an advisory lock excludes
// exactly the writers that take it. So this lock rests on an invariant of the whole server -
// every writer of a comment, an ask or one of the rows of their parts takes that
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
	index, err := scanPresentEdition(tx.QueryRow(ctx, presentEditionStatement(tables), itemID), tables, itemID)
	if err != nil {
		return nil, false, err
	}
	stored := index.stored
	ids := make([]string, 0, len(blocks))
	for place, block := range blocks {
		if place >= len(stored) || stored[place].Position != place || stored[place].Hash != block.Hash {
			return nil, false, nil
		}
		ids = append(ids, stored[place].ID)
	}
	// A block that the text no longer holds.
	if len(stored) > len(blocks) && stored[len(blocks)].Position >= 0 {
		return nil, false, nil
	}
	return ids, true, nil
}

func markItemBlocksOwed(ctx context.Context, tx pgx.Tx, kind ItemKind, tables itemTables, itemID string) error {
	mark := `
		insert into refs_forms_owed (kind, id) select '` + string(kind) + `', id from ` + tables.items + ` where id = $1::uuid
		on conflict (kind, id) do nothing`
	if _, err := tx.Exec(ctx, mark, itemID); err != nil {
		return fmt.Errorf("mark %s %s owed a block index: %w", kind, itemID, err)
	}
	return nil
}

// ItemsOwedWindows lists the id of at most limit comments or asks of kind whose windows are owed, in id
// order past after (empty: from the start), for the block-index tick's window arm.
//
// It reads the mark for the windows alone (windowsMark). Each write of a text sets that mark, by its trigger or by
// its index, and the one statement that writes the windows clears it (WriteItemWindows), so the two cannot come
// apart. An item without a part has the mark too, since it can still hold the windows of the words it had. The mark
// for the index is another question: it lists the items whose parts are not read yet.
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

func itemsOwedWindowsQuery(tables itemTables) string {
	return `
		select o.id::text from refs_forms_owed o
		where o.kind = '` + tables.kind.windowsMark() + `' and o.id > $1::uuid
		order by o.id limit $2`
}
