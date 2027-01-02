package refs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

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

// readItemState is the item's state row as the index finds it, read under no lock: the index's
// write phase takes the row (queueStateLock) and the owner's lock the caller holds, the
// reconciliation included, excludes every other writer of the item until then (PlanItemIndex). An
// item with no state row, one no block-aware build indexed, and one whose insert the calling
// transaction has queued, read as never indexed.
func readItemState(ctx context.Context, q store.Queryer, kind ItemKind, tables itemTables, itemID string) (itemState, error) {
	return scanItemState(q.QueryRow(ctx, itemStateStatement(tables), itemID), kind, tables, itemID)
}

func itemStateStatement(tables itemTables) string {
	return `
		select coalesce(s.revision, 0), coalesce(s.next_block, 1), s.body_sha256,
		       i.edited_at is not null
		from ` + tables.items + ` i left join ` + tables.state + ` s on s.` + tables.item + ` = i.id
		where i.id = $1::uuid
	`
}

// scanItemState is the state readItemState answers for the row itemStateStatement returns.
func scanItemState(row pgx.Row, kind ItemKind, tables itemTables, itemID string) (itemState, error) {
	state := itemState{nextBlock: 1}
	var sum *string
	err := row.Scan(&state.revision, &state.nextBlock, &sum, &state.edited)
	state.indexed = state.revision > 0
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

// queueStateLock queues the item's state row, the first statements of the index's write phase:
// its insert when it has none, then the row `for no key update`, which the reconciliation takes
// as well (IndexOwedItemBlocks), so the index of one item is written by one transaction at a
// time. Its row is not read back: the index was planned from the state the read phase found. The
// lock's wait lifts the session's default statement_timeout and keeps any bound the transaction
// set of its own (store.WriteBatch.QueueLockWait): another index of the item ahead holds the row
// through its whole transaction.
func (i ItemIndexing) queueStateLock(b *store.WriteBatch) {
	b.Queue(fmt.Sprintf("create the block state of %s %s", i.kind, i.itemID), `
		insert into `+i.tables.state+` (`+i.tables.item+`) values ($1::uuid) on conflict do nothing
	`, i.itemID)
	b.QueueLockWait(fmt.Sprintf("lock the block state of %s %s", i.kind, i.itemID), `
		select 1 from `+i.tables.state+` where `+i.tables.item+` = $1::uuid for no key update
	`, i.itemID)
}

// storedItemBlocks is every block the item ever held, current ones first in body order, then
// removed ones, the most recently removed first, so Align's first untaken match prefers the block
// in place and, among removed blocks of equal text, the last removed.
func storedItemBlocks(ctx context.Context, q store.Queryer, kind ItemKind, tables itemTables, itemID string) ([]itemblocks.Stored, map[string]string, error) {
	rows, err := q.Query(ctx, storedItemBlocksStatement(tables), itemID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the blocks of %s %s: %w", kind, itemID, err)
	}
	return scanStoredItemBlocks(rows, kind, itemID)
}

// storedItemBlocksStatement is storedItemBlocks' read over tables, $1 the item's id.
func storedItemBlocksStatement(tables itemTables) string {
	return `
		select block_id, type, text_sha256, coalesce(position, -1), excerpt from ` + tables.blocks + `
		where ` + tables.item + ` = $1::uuid
		order by position nulls last, removed_at desc, length(block_id), block_id
	`
}

// scanStoredItemBlocks reads the rows storedItemBlocksStatement returns: every block, and the
// excerpt of each current one by its id.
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
// excerpt, text and, for a kind whose blocks record one, its maker as the json its made_by column
// holds (nil: the item's own author made it).
type itemBlockRow struct {
	id       string
	position int
	nodeType string
	sum      string
	excerpt  string
	text     string
	madeBy   *string
}

// queueBlocks queues one new revision of the item's blocks: written (new, changed or restored
// blocks) take the revision and `at` as their changed facts, and a new one madeAt; kept blocks
// move their position, type and excerpt; removed ones lose their position at `at`. Each written
// block's text, and null for each removed one, is recorded at the revision. A
// kind whose blocks record a maker writes each written block's; a kept block keeps the maker it
// was written with, as it keeps its text.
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
		// Only a kind whose blocks record a maker has the column, so the three fragments are
		// empty for the others; kind is this package's own constant, never caller input.
		maker, makerValue, makerUpdate := "", "", ""
		if tables.makers {
			maker, makerValue, makerUpdate = ", made_by", ", b.made_by::jsonb", ", made_by = excluded.made_by"
		}
		b.Queue(fmt.Sprintf("record the blocks of %s %s", kind, itemID), `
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
	}
	if len(i.kept) > 0 {
		ids, positions, types, _, excerpts, _ := itemBlockColumns(i.kept)
		b.QueueList(len(i.kept), fmt.Sprintf("move the unchanged blocks of %s %s", kind, itemID), `
			update `+tables.blocks+` b set position = k.position, type = k.type, excerpt = k.excerpt
			from unnest($2::text[], $3::int[], $4::text[], $5::text[]) as k (id, position, type, excerpt)
			where b.`+tables.item+` = $1::uuid and b.block_id = k.id
		`, itemID, ids, positions, types, excerpts)
	}
	if len(i.written)+len(i.removed) == 0 {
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

// itemBlockColumns is rows as the parallel arrays an unnest reads.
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
