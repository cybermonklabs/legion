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

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type ItemKind string

const (
	ItemComment ItemKind = "comment"
	ItemMessage ItemKind = "message"
	ItemAsk     ItemKind = "ask"
)

type itemTables struct {
	kind                                    ItemKind
	items, blocks, item, state, refs, texts string
	makers                                  bool
}

func (kind ItemKind) tables() (itemTables, error) {
	switch kind {
	case ItemComment:
		return itemTables{kind: ItemComment, items: "comments", blocks: "comment_blocks", item: "comment_id", state: "comment_block_state", refs: "comment_block_refs", texts: "comment_block_texts"}, nil
	case ItemMessage:
		return itemTables{kind: ItemMessage, items: "messages", blocks: "message_blocks", item: "message_id", state: "message_block_state", refs: "message_block_refs"}, nil
	case ItemAsk:
		return itemTables{kind: ItemAsk, items: "asks", blocks: "ask_blocks", item: "ask_id", state: "ask_block_state", refs: "ask_block_refs", texts: "ask_block_texts", makers: true}, nil
	}
	return itemTables{}, fmt.Errorf("index the blocks of a %q: not an item kind", string(kind))
}

func (tables itemTables) revisions() bool { return tables.texts != "" }

func (kind ItemKind) postMarkColumns(alias string) string {
	if kind == ItemAsk {
		return `null::timestamptz, null::timestamptz, null::jsonb`
	}
	return alias + `.edited_at, ` + alias + `.deleted_at, ` + alias + `.deleted_by`
}

type postMarks struct {
	editedAt, deletedAt *time.Time
	deletedBy           []byte
}

func (marks *postMarks) targets() []any {
	return []any{&marks.editedAt, &marks.deletedAt, &marks.deletedBy}
}

func (marks postMarks) deleted() (*time.Time, *model.Actor, error) {
	return model.DeletedPostMark(marks.deletedAt, marks.deletedBy)
}

func (kind ItemKind) ItemTable() (items, item string, err error) {
	tables, err := kind.tables()
	if err != nil {
		return "", "", err
	}
	return tables.items, tables.item, nil
}

func (kind ItemKind) BlockKind() string {
	return string(kind) + "_block"
}

func (kind ItemKind) WindowKind() string {
	if kind == ItemAsk {
		return "ask_part"
	}
	return kind.BlockKind()
}

func (kind ItemKind) refsHoldBlockLinks() bool {
	return kind == ItemComment || kind == ItemMessage
}

func (kind ItemKind) WindowOwnerKey(itemID string) string {
	return string(kind) + "/" + itemID
}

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
	if _, err := kind.tables(); err != nil {
		return "", "", "", false
	}
	return kind, itemID, blockID, true
}

type CarriedEdit struct {
	BaseRevision int
	Blocks       []itemblocks.Carried
}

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
	indexing, err := planItemBlocks(index, kind, itemID, at, itemBodySource(kind, body, origins, located, carried))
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

type itemBlockSource struct {
	blocks  []itemblocks.Block
	bodySum string
	origins text.Origins
	ids     func(stored []itemblocks.Stored, next []itemblocks.Block, revision, counter int) ([]string, int, error)
	madeBy  []*string
	pairs   func(next []itemblocks.Block, ids []string) []blockPair
}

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

func TombstoneItem(b *store.WriteBatch, kind ItemKind, itemID string) error {
	tables, err := kind.tables()
	if err != nil {
		return err
	}
	b.Queue(fmt.Sprintf("clear the stored excerpts of %s %s", kind, itemID), `
		update `+tables.blocks+` set excerpt = '' where `+tables.item+` = $1::uuid and excerpt <> ''
	`, itemID)
	if tables.revisions() {
		b.Queue(fmt.Sprintf("clear the recorded block texts of %s %s", kind, itemID), `
			update `+tables.texts+` set text = null where `+tables.item+` = $1::uuid and text is not null
		`, itemID)
	}
	return queueWindows(b, kind.WindowKind(), kind.WindowOwnerKey(itemID), nil, clearItemWindowsOwed(tables, itemID))
}

type ItemIndex struct {
	state    itemState
	stored   []itemblocks.Stored
	excerpts map[string]string
	held     []itemBlockLink
	refs     []Target
	refsRead bool
}

type itemBlockLink struct {
	blockID string
	kind    string
	target  Target
}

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

type ItemIndexRead struct {
	kind   ItemKind
	tables itemTables
	itemID string
	state  itemState
	whole  bool
	index  ItemIndex
}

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

func QueueWholeItemIndex(b *pgx.Batch, kind ItemKind, itemID string) (*ItemIndexRead, error) {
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
	b.Queue(query, args...).Query(func(rows pgx.Rows) error {
		var err error
		if read.index.held, read.index.refs, err = scanHeldItemBlockLinks(rows, kind, itemID); err != nil {
			return err
		}
		read.index.refsRead = refsRead
		return nil
	})
	return read, nil
}

func (r *ItemIndexRead) Index(ctx context.Context, q store.Queryer) (ItemIndex, error) {
	if !r.whole || !r.state.indexed {
		return readIndexOf(ctx, q, r.kind, r.tables, r.itemID, r.state)
	}
	index := r.index
	index.state = r.state
	return index, nil
}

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

func (i ItemIndex) HeldRefs() ([]Target, bool) {
	return i.refs, i.refsRead
}

func (i ItemIndex) Edited() ItemIndex {
	i.state.edited = true
	return i
}

type ItemIndexing struct {
	kind                       ItemKind
	tables                     itemTables
	itemID                     string
	at                         time.Time
	madeAt                     *time.Time
	revision, nextBlock        int
	bodySHA256                 string
	changed                    bool
	written, kept              []itemBlockRow
	removed                    []string
	pairs                      []blockPair
	firstIndexing              bool
	replyShown                 bool
	moved                      []Target
	current                    map[string]string
	index                      ItemIndex
	settleForms, settleGrammar bool
}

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

type NewItemPlan struct {
	indexing ItemIndexing
}

func PlanNewItemIndex(kind ItemKind, body string, origins text.Origins, located []text.Located) (NewItemPlan, error) {
	fresh := ItemIndex{state: itemState{nextBlock: 1}, stored: []itemblocks.Stored{}}
	indexing, err := planItemBlocks(fresh, kind, "", time.Time{}, itemBodySource(kind, body, origins, located, nil))
	if err != nil {
		return NewItemPlan{}, err
	}
	return NewItemPlan{indexing: indexing}, nil
}

func (p NewItemPlan) For(itemID string, at time.Time) ItemIndexing {
	indexing := p.indexing
	indexing.itemID, indexing.at = itemID, at
	if indexing.madeAt != nil {
		indexing.madeAt = &at
	}
	return indexing
}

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
		if !state.indexed && tables.revisions() && state.edited {
			indexing.madeAt = nil
		}
	}

	indexing.pairs = source.pairs(next, ids)
	written := make(map[blockPairKey]struct{}, len(indexing.pairs))
	for _, pair := range indexing.pairs {
		written[pair.key()] = struct{}{}
	}
	stillHeld := make(map[blockPairKey]struct{}, len(index.held))
	for _, link := range index.held {
		pair := blockPairKey{blockID: link.blockID, kind: link.kind, target: link.target}
		stillHeld[pair] = struct{}{}
		if _, still := written[pair]; !still {
			indexing.moved = append(indexing.moved, pair.target)
		}
	}
	for _, pair := range indexing.pairs {
		if _, already := stillHeld[pair.key()]; !already {
			indexing.moved = append(indexing.moved, pair.target)
		}
	}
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

func (i ItemIndexing) Moved() []Target {
	return i.moved
}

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

func (i ItemIndexing) Block(blockID string) (nodeID, excerpt string, found bool) {
	excerpt, found = i.current[blockID]
	if !found {
		return "", "", false
	}
	return string(i.kind) + "/" + i.itemID + "#" + blockID, excerpt, true
}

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

func (i ItemIndexing) SettlingForms() ItemIndexing {
	i.settleForms = true
	return i
}

func (i ItemIndexing) SettlingGrammar() ItemIndexing {
	i.settleGrammar = true
	return i
}

func (i ItemIndexing) Queue(b *store.WriteBatch) {
	i.queueStateLock(b)
	if i.changed {
		i.queueBlocks(b)
		if i.replyShown {
			queueReplyListsRaise(b, i.kind, i.itemID)
		}
	}
	i.queueBlockRefs(b)
	i.queueRecordIndexed(b)
}

const replyListsRaise = "mark the replies naming the blocks a batch indexed"

type raisedItem struct {
	kind ItemKind
	id   string
}

func queueReplyListsRaise(b *store.WriteBatch, kind ItemKind, itemID string) {
	if kind != ItemComment && kind != ItemAsk {
		return
	}
	b.QueueLast(replyListsRaise, raisedItem{kind: kind, id: itemID}, replyListsRaiseStatement)
}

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

func (i ItemIndexing) queueRecordIndexed(b *store.WriteBatch) {
	const owed = `owed_at = null, windows_owed_at = coalesce(windows_owed_at, now())`
	what := fmt.Sprintf("record the blocks of %s %s indexed", i.kind, i.itemID)
	statement := `
		update ` + i.tables.state + ` set body_sha256 = $2, ` + owed + `
		where ` + i.tables.item + ` = $1::uuid
	`
	args := []any{i.itemID, i.bodySHA256}
	if i.tables.revisions() {
		statement = `
			update ` + i.tables.state + ` set revision = $2, next_block = $3, body_sha256 = $4, ` + owed + `
			where ` + i.tables.item + ` = $1::uuid
		`
		args = []any{i.itemID, i.revision, i.nextBlock, i.bodySHA256}
	}
	if i.settleForms || i.settleGrammar {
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

const itemBlockState = `coalesce(s.body_sha256, '')`

func clearItemWindowsOwed(tables itemTables, itemID string) blockState {
	return blockState{
		query: `update ` + tables.state + ` s set windows_owed_at = null
		        where s.` + tables.item + ` = $5::uuid returning ` + itemBlockState + ` as block_state`,
		args: []any{itemID},
	}
}

type itemState struct {
	indexed    bool
	revision   int
	nextBlock  int
	bodySHA256 string
	edited     bool
}

func readItemState(ctx context.Context, q store.Queryer, kind ItemKind, tables itemTables, itemID string) (itemState, error) {
	return scanItemState(q.QueryRow(ctx, itemStateStatement(tables), itemID), kind, tables, itemID)
}

func itemStateStatement(tables itemTables) string {
	if tables.revisions() {
		return `
			select coalesce(s.revision, 0), coalesce(s.next_block, 1), s.body_sha256,
			       i.edited_at is not null
			from ` + tables.items + ` i left join ` + tables.state + ` s on s.` + tables.item + ` = i.id
			where i.id = $1::uuid
		`
	}
	return `
			select s.body_sha256
			from ` + tables.items + ` i left join ` + tables.state + ` s on s.` + tables.item + ` = i.id
			where i.id = $1::uuid
		`
}

func scanItemState(row pgx.Row, kind ItemKind, tables itemTables, itemID string) (itemState, error) {
	state := itemState{nextBlock: 1}
	var sum *string
	var err error
	if tables.revisions() {
		err = row.Scan(&state.revision, &state.nextBlock, &sum, &state.edited)
		state.indexed = state.revision > 0
	} else {
		err = row.Scan(&sum)
		state.indexed = sum != nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return itemState{nextBlock: 1}, nil
	}
	if err != nil {
		return itemState{}, fmt.Errorf("read the block state of %s %s: %w", kind, itemID, err)
	}
	if sum != nil {
		state.bodySHA256 = *sum
	}
	return state, nil
}

func heldItemBlockLinks(ctx context.Context, q store.Queryer, kind ItemKind, tables itemTables, itemID string) (held []itemBlockLink, refs []Target, read bool, err error) {
	query, args, read := heldItemBlockLinksQuery(kind, tables, itemID)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, false, fmt.Errorf("read the block mentions of %s %s: %w", kind, itemID, err)
	}
	if held, refs, err = scanHeldItemBlockLinks(rows, kind, itemID); err != nil {
		return nil, nil, false, err
	}
	return held, refs, read, nil
}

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
		held = append(held, itemBlockLink{blockID: *blockID, kind: *linkKind, target: target})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the block mentions of %s %s: %w", kind, itemID, err)
	}
	return held, refs, nil
}

func (i ItemIndexing) queueStateLock(b *store.WriteBatch) {
	b.Queue(fmt.Sprintf("create the block state of %s %s", i.kind, i.itemID), `
		insert into `+i.tables.state+` (`+i.tables.item+`) values ($1::uuid) on conflict do nothing
	`, i.itemID)
	b.QueueLockWait(fmt.Sprintf("lock the block state of %s %s", i.kind, i.itemID), `
		select 1 from `+i.tables.state+` where `+i.tables.item+` = $1::uuid for no key update
	`, i.itemID)
}

func storedItemBlocks(ctx context.Context, q store.Queryer, kind ItemKind, tables itemTables, itemID string) ([]itemblocks.Stored, map[string]string, error) {
	rows, err := q.Query(ctx, storedItemBlocksStatement(tables), itemID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the blocks of %s %s: %w", kind, itemID, err)
	}
	return scanStoredItemBlocks(rows, kind, itemID)
}

func storedItemBlocksStatement(tables itemTables) string {
	return `
		select block_id, type, text_sha256, coalesce(position, -1), excerpt from ` + tables.blocks + `
		where ` + tables.item + ` = $1::uuid
		order by position nulls last, removed_at desc, length(block_id), block_id
	`
}

func scanStoredItemBlocks(rows pgx.Rows, kind ItemKind, itemID string) ([]itemblocks.Stored, map[string]string, error) {
	defer rows.Close()
	stored := []itemblocks.Stored{}
	excerpts := map[string]string{}
	for rows.Next() {
		var block itemblocks.Stored
		var excerpt string
		if err := rows.Scan(&block.ID, &block.Type, &block.Hash, &block.Position, &excerpt); err != nil {
			return nil, nil, fmt.Errorf("scan a block of %s %s: %w", kind, itemID, err)
		}
		stored = append(stored, block)
		if block.Position >= 0 {
			excerpts[block.ID] = excerpt
		}
	}
	return stored, excerpts, rows.Err()
}

func blockNumber(id string) (int, bool) {
	digits, ok := strings.CutPrefix(id, "b")
	if !ok {
		return 0, false
	}
	number, err := strconv.Atoi(digits)
	return number, err == nil
}

type itemBlockRow struct {
	id       string
	position int
	nodeType string
	sum      string
	excerpt  string
	text     string
	madeBy   *string
}

func (i ItemIndexing) queueBlocks(b *store.WriteBatch) {
	kind, tables, itemID, revision := i.tables.kind, i.tables, i.itemID, i.revision
	if len(i.removed) > 0 {
		b.Queue(fmt.Sprintf("remove the blocks %s %s no longer holds", kind, itemID), `
			update `+tables.blocks+` set position = null, removed_at = $2
			where `+tables.item+` = $1::uuid and block_id = any($3)
		`, itemID, i.at, i.removed)
	}
	if len(i.written) > 0 {
		ids, positions, types, sums, excerpts, makers := itemBlockColumns(i.written)
		what := fmt.Sprintf("record the blocks of %s %s", kind, itemID)
		if tables.revisions() {
			maker, makerValue, makerUpdate := "", "", ""
			if tables.makers {
				maker, makerValue, makerUpdate = ", made_by", ", b.made_by::jsonb", ", made_by = excluded.made_by"
			}
			b.Queue(what, `
				insert into `+tables.blocks+` (`+tables.item+`, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at`+maker+`)
				select $1::uuid, b.id, '`+string(kind)+`/' || $1::uuid::text || '#' || b.id, b.position, b.type, b.sum, b.excerpt, $2, $3, $4`+makerValue+`
				from unnest($5::text[], $6::int[], $7::text[], $8::text[], $9::text[], $10::text[]) as b (id, position, type, sum, excerpt, made_by)
				on conflict (`+tables.item+`, block_id) do update set
					position = excluded.position,
					type = excluded.type,
					text_sha256 = excluded.text_sha256,
					excerpt = excluded.excerpt,
					changed_revision = excluded.changed_revision,
					changed_at = excluded.changed_at,
					removed_at = null`+makerUpdate+`
			`, itemID, i.madeAt, revision, i.at, ids, positions, types, sums, excerpts, makers)
		} else {
			b.Queue(what, `
				insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
				select $1::uuid, b.id, 'message/' || $1::uuid::text || '#' || b.id, b.position, b.type, b.sum, b.excerpt, $2, $2
				from unnest($3::text[], $4::int[], $5::text[], $6::text[], $7::text[]) as b (id, position, type, sum, excerpt)
				on conflict (message_id, block_id) do update set
					position = excluded.position,
					type = excluded.type,
					text_sha256 = excluded.text_sha256,
					excerpt = excluded.excerpt,
					changed_at = excluded.changed_at,
					removed_at = null
			`, itemID, i.at, ids, positions, types, sums, excerpts)
		}
	}
	if len(i.kept) > 0 {
		ids, positions, types, _, excerpts, _ := itemBlockColumns(i.kept)
		b.Queue(fmt.Sprintf("move the unchanged blocks of %s %s", kind, itemID), `
			update `+tables.blocks+` b set position = k.position, type = k.type, excerpt = k.excerpt
			from unnest($2::text[], $3::int[], $4::text[], $5::text[]) as k (id, position, type, excerpt)
			where b.`+tables.item+` = $1::uuid and b.block_id = k.id
		`, itemID, ids, positions, types, excerpts)
	}
	if !tables.revisions() || len(i.written)+len(i.removed) == 0 {
		return
	}
	textIDs := make([]string, 0, len(i.written)+len(i.removed))
	texts := make([]*string, 0, len(i.written)+len(i.removed))
	for index := range i.written {
		textIDs, texts = append(textIDs, i.written[index].id), append(texts, &i.written[index].text)
	}
	for _, id := range i.removed {
		textIDs, texts = append(textIDs, id), append(texts, nil)
	}
	b.Queue(fmt.Sprintf("record the block texts of revision %d of %s %s", revision, kind, itemID), `
		insert into `+tables.texts+` (`+tables.item+`, block_id, revision, text)
		select $1::uuid, t.id, $2, t.text from unnest($3::text[], $4::text[]) as t (id, text)
		on conflict (`+tables.item+`, block_id, revision) do update set text = excluded.text
	`, itemID, revision, textIDs, texts)
}

func itemBlockColumns(rows []itemBlockRow) (ids []string, positions []int32, types, sums, excerpts []string, makers []*string) {
	for _, row := range rows {
		ids = append(ids, row.id)
		positions = append(positions, int32(row.position))
		types = append(types, row.nodeType)
		sums = append(sums, row.sum)
		excerpts = append(excerpts, row.excerpt)
		makers = append(makers, row.madeBy)
	}
	return ids, positions, types, sums, excerpts, makers
}

func itemBlockPairs(next []itemblocks.Block, ids []string, located []text.Located) []blockPair {
	nodes := make([]model.ArtifactBlock, len(next))
	for index, block := range next {
		nodes[index] = model.ArtifactBlock{ID: ids[index], From: block.From, To: block.To}
	}
	return blockPairs(nodes, located, nil)
}

func (i ItemIndexing) queueBlockRefs(b *store.WriteBatch) {
	kind, tables, itemID, pairs := i.kind, i.tables, i.itemID, i.pairs
	blockIDs := make([]string, len(pairs))
	kinds := make([]string, len(pairs))
	toKinds := make([]string, len(pairs))
	toIDs := make([]string, len(pairs))
	for index, pair := range pairs {
		blockIDs[index], kinds[index], toKinds[index], toIDs[index] = pair.blockID, pair.kind, pair.target.Kind, pair.target.ID
	}
	if !i.firstIndexing {
		b.Queue(fmt.Sprintf("delete the block mentions %s %s dropped", kind, itemID), `
			delete from `+tables.refs+` r
			where r.`+tables.item+` = $1::uuid and not exists (
				select 1 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
				where p.block_id = r.block_id and p.kind = r.kind and p.to_kind = r.to_kind and p.to_id = r.to_id)
		`, itemID, blockIDs, kinds, toKinds, toIDs)
	}
	if len(pairs) == 0 {
		return
	}
	b.Queue(fmt.Sprintf("record the block mentions of %s %s", kind, itemID), `
		insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
		select $1::uuid, p.block_id, $6::text || '/' || $1::uuid::text || '#' || p.block_id, p.to_kind, p.to_id, p.kind,
		       coalesce(case when $8::boolean then r.created_at end, $7::timestamptz), case when $8::boolean then r.source_seq end
		from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
		left join refs r on r.from_kind = $6 and r.from_id = $1::uuid::text
		                and r.to_kind = p.to_kind and r.to_id = p.to_id
		on conflict (`+tables.item+`, block_id, to_kind, to_id, kind) do nothing
	`, itemID, blockIDs, kinds, toKinds, toIDs, string(kind), i.at, i.firstIndexing)
}

type OwedItemBlock struct {
	Kind ItemKind
	ID   string
}

func OwedItemBlocks(ctx context.Context, q store.Queryer, limit int) ([]OwedItemBlock, error) {
	rows, err := q.Query(ctx, `
		select kind, id from (
			(select 'comment' as kind, comment_id::text as id, owed_at from comment_block_state
			 where owed_at is not null order by owed_at limit $1)
			union all
			(select 'message', message_id::text, owed_at from message_block_state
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

func IndexOwedItemBlocks(ctx context.Context, pool Pool, item OwedItemBlock, origins text.Origins) (bool, error) {
	tables, err := item.Kind.tables()
	if err != nil {
		return false, err
	}
	tx, err := pool.Begin(ctx)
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

func LockItemOwner(ctx context.Context, tx pgx.Tx, kind ItemKind, itemID string) (bool, error) {
	owner, found, err := sourceOwner(ctx, tx, string(kind), itemID)
	if err != nil || !found {
		return false, err
	}
	if owner == nil {
		return true, nil
	}
	return true, store.LockOwner(ctx, tx, *owner)
}

func WriteItemWindows(ctx context.Context, tx pgx.Tx, kind ItemKind, itemID string) (bool, error) {
	tables, err := kind.tables()
	if err != nil {
		return false, err
	}
	found, err := LockItemOwner(ctx, tx, kind, itemID)
	if err != nil || !found {
		return false, err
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
	if len(stored) > len(blocks) && stored[len(blocks)].Position >= 0 {
		return nil, false, nil
	}
	return ids, true, nil
}

func markItemBlocksOwed(ctx context.Context, tx pgx.Tx, kind ItemKind, tables itemTables, itemID string) error {
	if _, err := tx.Exec(ctx, `
		update `+tables.state+` set owed_at = coalesce(owed_at, now()) where `+tables.item+` = $1::uuid
	`, itemID); err != nil {
		return fmt.Errorf("mark %s %s owed a block index: %w", kind, itemID, err)
	}
	return nil
}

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
