package refs

import (
	"context"
	"fmt"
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
// blocks the item holds, the maker each records (made_by, for a kind whose blocks have one: nil,
// or an entry per block, null where the item's own author made it), and the links the blocks hold
// once their ids are known. The context the blocks are embedded with is not read here: the index
// records the blocks alone, and the window arm reads that context for itself when it writes the
// windows (itemWindowText).
type itemBlockSource struct {
	blocks  []itemblocks.Block
	bodySum string
	origins text.Origins
	ids     func(stored []itemblocks.Stored, next []itemblocks.Block, revision, counter int) ([]string, int, error)
	madeBy  []*string
	pairs   func(next []itemblocks.Block, ids []string) []blockPair
}

// itemBodySource is the reading of an item's blocks that a body makes, which PlanItemIndex
// plans: the blocks body splits into, the sum its state row records, the ids the
// carried spans or the text give them, and the links the mentions of located write. A comment's
// blocks record no maker of their own, so the source names none.
func itemBodySource(kind ItemKind, body string, origins text.Origins, located []text.Located, carried *CarriedEdit) itemBlockSource {
	return itemBlockSource{
		blocks:  itemblocks.Split(body),
		bodySum: itemblocks.BodySHA256(body),
		origins: origins,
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
// The body has four copies beside that column, and the delete takes it out of each in its one
// transaction:
//
//   - the block index, which the caller indexes again from the empty body, planned in its read
//     phase (api's clearDeletedPostBody, PlanItemWrite): the empty body splits into no block, so
//     each block's position is nulled, removed_at is stamped, a null text is written at the new
//     revision for a kind that records one, and each block mention goes (PlanItemIndex,
//     ItemIndexing.Queue).
//   - each block's stored excerpt, which a removal keeps and which is what a reply read serves
//     as the text of the block it answers (ReplyBlocks), so without this clear a reply still
//     prints the deleted text.
//   - the text each revision recorded of a block, for a kind that records them, which a pinned
//     block reference serves the latest of at or before its revision (ItemBlockAt) and which
//     the null text the re-index wrote at this revision does not reach.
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
// The excerpts and the texts belong to the delete alone: an ordinary edit keeps the excerpt of a
// block it removed, and the texts it recorded are what a pin to an earlier revision of an item
// that stands reads. It reads nothing.
func TombstoneItem(b *store.WriteBatch, kind ItemKind, itemID string) error {
	tables, err := kind.tables()
	if err != nil {
		return err
	}
	b.Queue(fmt.Sprintf("clear the stored excerpts of %s %s", kind, itemID), `
		update `+tables.blocks+` set excerpt = '' where `+tables.item+` = $1::uuid and excerpt <> ''
	`, itemID)
	b.Queue(fmt.Sprintf("clear the recorded block texts of %s %s", kind, itemID), `
		update `+tables.texts+` set text = null where `+tables.item+` = $1::uuid and text is not null
	`, itemID)
	return queueWindows(b, kind.WindowKind(), kind.WindowOwnerKey(itemID), nil, clearItemWindowsOwed(tables, itemID))
}

// ItemIndex is what a comment's or an ask's block index holds: its state row, every
// block the item ever held with the stored excerpt of each current one, and the block mentions
// those blocks hold; for an ask, also the targets of its own references, read beside them
// (HeldRefs).
type ItemIndex struct {
	state    itemState
	stored   []itemblocks.Stored
	excerpts map[string]string
	held     []itemBlockLink
	refs     []Target
	refsRead bool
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
	state, err := readItemState(ctx, q, kind, tables, itemID)
	if err != nil {
		return ItemIndex{}, err
	}
	return readIndexOf(ctx, q, kind, tables, itemID, state)
}

// ItemIndexRead is ReadItemIndex with its first read, the item's state row, queued on a batch
// (QueueItemIndex) that its caller sends with other reads in one round trip, and with the reads
// after it queued there too where the caller asked for the whole index (QueueWholeItemIndex).
type ItemIndexRead struct {
	kind   ItemKind
	tables itemTables
	itemID string
	state  itemState
	// whole says the item's blocks and their mentions were queued beside its state row, and
	// index holds what those two reads found.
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
	b.Queue(itemStateStatement(tables), itemID).QueryRow(func(row pgx.Row) error {
		var err error
		read.state, err = scanItemState(row, kind, tables, itemID)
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
	b.Queue(storedItemBlocksStatement(read.tables), itemID).Query(func(rows pgx.Rows) error {
		var err error
		if read.index.stored, read.index.excerpts, err = scanStoredItemBlocks(rows, kind, itemID); err != nil {
			return fmt.Errorf("read the blocks of %s %s: %w", kind, itemID, err)
		}
		return nil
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
	if !r.whole || !r.state.indexed {
		return readIndexOf(ctx, q, r.kind, r.tables, r.itemID, r.state)
	}
	index := r.index
	index.state = r.state
	return index, nil
}

// readIndexOf is the item's index given its state row: the blocks it holds and their mentions,
// read in q only for an item the state says is indexed, and none for one it says is not.
func readIndexOf(ctx context.Context, q store.Queryer, kind ItemKind, tables itemTables, itemID string, state itemState) (ItemIndex, error) {
	index := ItemIndex{state: state, stored: []itemblocks.Stored{}}
	if !state.indexed {
		return index, nil
	}
	var err error
	if index.stored, index.excerpts, err = storedItemBlocks(ctx, q, kind, tables, itemID); err != nil {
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

//carry:part item_indexing.go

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

//carry:part item_indexing.go

//carry:part item_window_rows.go

//carry:part item_block_rows.go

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

//carry:part item_block_rows.go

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

//carry:part item_block_rows.go

//carry:part owed_item_blocks.go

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

//carry:part item_window_rows.go

//carry:part owed_item_blocks.go

//carry:part item_window_rows.go
