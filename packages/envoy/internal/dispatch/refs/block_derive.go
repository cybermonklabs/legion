package refs

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The derived read of a document's block index. A pass over
// one version's blocks compares each of them with the row the index holds for it
// (BlockIndexing.planBlockTexts), and the whole read of those rows builds a map of every one of
// them (ReadBlockIndex, storedBlocks), which costs a version write what the document holds rather
// than what it changed: 580 bytes a row, 5.8 MB for a document of 10,000 blocks.
//
// DeriveBlockIndex makes that comparison as it reads instead. It streams the stored rows in
// whatever order the database reads them and finds each row's block of the version through a
// permutation of the version's blocks by id (4 bytes a block), hashing that
// block's own range of the markdown into one reused buffer. What it keeps is what the pass goes
// on to use: the row of each block whose text the version changed, of each block the store holds
// no row for and of each whose row names no node, the ids the version no longer holds, the ids
// the version holds in another block than their row names, and nothing at all for a block that
// stands as the index holds it. The stream allocates nothing per row: the merge reads each row's
// id, state and parent through pgx's raw values, which point into the connection's own buffer,
// and decodes a row whole only where the comparison found a difference.
//
// The stored rows are the one source of truth: no pass keeps a cache of the sums it read, and
// every pass, warm or cold, streams them.

// DeriveBlockIndex is what a pass over the blocks of one version of document artifactID needs of
// the document's block index, read through q in the read phase of the write that plans the
// indexing (PlanBlocks), where ReadBlockIndex reads it whole: the version the document's blocks
// stand at, its links, and, of its blocks, the rows of those the version changed, dropped, holds
// no node for or holds in another block than their row names (the derived blocks). blocks are the
// version's rendered blocks in document order, each parent before its children, and markdown the
// text they index into, the two the pass plans against. PlanBlocks over the index takes these same
// blocks and markdown. queued is what an earlier indexing of the same document in this
// transaction left (BlockIndexing.Held), which the comparison reads before the stored rows, since
// that indexing's writes are queued and no read of the tables answers for them.
//
// A caller that holds no block list - a document this build cannot read, which the reconciliation
// indexes from its stored markdown with no block at all - reads the index whole instead
// (ReadBlockIndexOver): there is nothing to compare the rows with.
func DeriveBlockIndex(ctx context.Context, q store.Queryer, artifactID, markdown string, blocks []model.ArtifactBlock, queued BlockIndex) (BlockIndex, error) {
	// The rows an earlier indexing of this transaction wrote travel on: the pass that reads this
	// index writes what it changes over them and leaves both for the indexing after it (Held).
	// What that indexing left of the document as a whole - the links its blocks hold, where its
	// blocks stand and where it placed them - stands for the stored rows entirely, as it does
	// for a whole read (docs' versionBlockIndex): its writes are queued, so no read of the
	// tables answers for them.
	index := BlockIndex{
		blocks:      maps.Clone(queued.blocks),
		dropped:     queued.dropped,
		respellable: map[string]int{},
		links:       queued.links,
		stand:       queued.stand,
		placed:      queued.placed,
		partial:     true,
		derived:     &derivation{blocks: map[string]struct{}{}},
	}
	if index.blocks == nil {
		index.blocks = map[string]storedBlock{}
	}
	if !queued.overlay {
		var err error
		if index.links, err = readBlockLinks(ctx, q, artifactID); err != nil {
			return BlockIndex{}, err
		}
		if index.stand, err = readBlockStand(ctx, q, artifactID); err != nil {
			return BlockIndex{}, err
		}
	}
	if err := index.deriveBlocks(ctx, q, artifactID, markdown, blocks, queued); err != nil {
		return BlockIndex{}, err
	}
	return index, nil
}

// ReadBlockIndexOver is ReadBlockIndex with what an earlier indexing of the same document in
// this transaction left written over the stored rows (BlockIndexing.Held): the rows it wrote
// stand for the stored ones, the ids it deleted are ids the index no longer holds, and what it
// left of the document as a whole - the links its blocks hold, the version they stand at and
// where it placed them - stands for the tables entirely, since neither its writes nor its delete
// has run. That is the overlay rule DeriveBlockIndex reads the same queued index by, and a read
// under it asks the tables for the document's rows alone. It is the read of a pass that holds no
// block of the version to compare those rows with (docs' versionBlockIndex).
func ReadBlockIndexOver(ctx context.Context, q store.Queryer, artifactID string, queued BlockIndex) (BlockIndex, error) {
	if !queued.overlay {
		return ReadBlockIndex(ctx, q, artifactID)
	}
	blocks, respellable, err := storedBlocks(ctx, q, artifactID)
	if err != nil {
		return BlockIndex{}, err
	}
	index := BlockIndex{
		blocks: blocks, respellable: respellable, dropped: queued.dropped,
		links: queued.links, stand: queued.stand, placed: queued.placed,
	}
	if index.blocks == nil {
		index.blocks = map[string]storedBlock{}
	}
	maps.Copy(index.blocks, queued.blocks)
	if len(queued.respellable) > 0 {
		if index.respellable == nil {
			index.respellable = map[string]int{}
		}
		maps.Copy(index.respellable, queued.respellable)
	}
	for id := range queued.dropped {
		delete(index.blocks, id)
		delete(index.respellable, id)
	}
	return index, nil
}

// derivation is what a derived read found of a version's blocks against the rows the index holds:
// which of them the pass must read the text of, which ids the index holds that the version does
// not, and whether the index holds any row of the document at all.
type derivation struct {
	// blocks is each id the pass reads and writes: its text's sum differs from the row's, the
	// index holds no row for it, or its row names no node. A block the index holds as it stands
	// is in no entry, and the pass reads nothing of it.
	blocks map[string]struct{}
	// deleted is the ids the index holds that the version does not, in block-id order.
	deleted []string
	// moved is each id the pass places whatever its text says: the row the index holds for it
	// names another block than the version's own blocks hold it in, which is a block a version
	// moved without changing a byte of it (blockHolders, blockPlacements). A block the index
	// holds no row for is in no entry: the pass writes its row and places it as a block the
	// version changed.
	moved map[string]struct{}
	// rows says the index holds a row of the document - stored, or written by an earlier
	// indexing of this transaction - which is what says this is not the document's first
	// indexing (BlockIndexing.firstIndexing).
	rows bool
	// repeated is, for each id more than one block of the version holds, the position of the
	// first block holding it, as the permutation the merge ordered the blocks by found them
	// (blockIDOrder). The plan over the same blocks takes them from here
	// (BlockIndex.repeatedBlocks) rather than ordering those blocks again, so one pass over a
	// document builds one permutation.
	repeated map[string]int
	// parentsCompared says the stream checked every stored parent projection
	// against the graph. A mismatch is in moved, even when the version did not
	// move the block, so the parent planner still reads and repairs it.
	parentsCompared bool
}

// places records that the pass places the block id whatever its text says: the index holds the
// block in another block than the version's own blocks do (deriveBlocks).
func (d *derivation) places(id string) {
	if d.moved == nil {
		d.moved = map[string]struct{}{}
	}
	d.moved[id] = struct{}{}
}

// derives reports whether the pass reads block id: every block for a whole read (ReadBlockIndex,
// which compared nothing), and the derived blocks alone for a derived read.
func (i BlockIndex) derives(id string) bool {
	if i.derived == nil {
		return true
	}
	_, found := i.derived.blocks[id]
	return found
}

// droppedBlocks is the ids the version no longer holds as a derived read found them, and false
// for a whole read, whose caller works them out from the rows it holds.
func (i BlockIndex) droppedBlocks() ([]string, bool) {
	if i.derived == nil {
		return nil, false
	}
	return i.derived.deleted, true
}

// derivedIDs is the ids a derived read found this version changed, dropped or holds no node
// for, and false for a whole read, which compared nothing: a pass over such a read places every
// node of the version, as it writes every block's row (blockPlacements).
func (i BlockIndex) derivedIDs() (map[string]struct{}, bool) {
	if i.derived == nil {
		return nil, false
	}
	return i.derived.blocks, true
}

// movedBlocks is the ids a derived read found the version holds in another block than the index
// does, which the pass places whatever their text says, and nothing for a whole read, which
// compared nothing: a pass over such a read places every node of the version (blockPlacements).
func (i BlockIndex) movedBlocks() map[string]struct{} {
	if i.derived == nil {
		return nil
	}
	return i.derived.moved
}

// holdsRows reports whether the index holds a row of the document, which a derived read counts as
// it streams and a whole read reads off the rows it holds.
func (i BlockIndex) holdsRows() bool {
	if i.derived == nil {
		return len(i.blocks) > 0
	}
	return i.derived.rows
}

// ScannedBlocks is, of blocks, the position of each top-level block whose own bytes a pass over
// this derived index reads for the mentions it holds, in document order, and whether those blocks
// hold every mention the version's index stands on. candidates is the byte offset in the
// version's markdown of every reference the markdown writes, in order
// (mentions.CandidateOffsets).
//
// They are the blocks the version changed (the derived blocks), the blocks that hold a link the
// index already holds, and every block that writes a reference at all. Whether a bare issue key,
// a `#id` or a short id is a mention depends on what resolves at this version - the issue may
// exist only now, the question map may name the id only now - so a block that writes one is read
// again whether or not the version changed it and whether or not the index holds a link of it: an
// unchanged paragraph writing `#q1` and CORE-120 before either exists holds both mentions once the
// ask and the issue do. A block that writes no reference holds no mention at any version, so it is
// the only kind the pass leaves unread, and an edit reads the references of the blocks it changed
// and of the blocks that write one.
//
// It answers false where the index does not account for every mention of the document: a whole
// read, which compared nothing; a reference written outside every top-level block of blocks (a
// top-level block that carries no id is not among them), which no position here reads; and a
// document whose own edges (held, HeldTargets) name a target no block of it holds a link to. Its
// caller then reads the whole markdown, as the whole pass does.
func (i BlockIndex) ScannedBlocks(blocks []model.ArtifactBlock, held []Target, candidates []int) ([]int, bool) {
	if i.derived == nil {
		return nil, false
	}
	read := make(map[string]struct{}, len(i.derived.blocks)+len(i.links))
	maps.Copy(read, i.derived.blocks)
	linked := make(map[Target]struct{}, len(i.links))
	for _, link := range i.links {
		read[link.blockID] = struct{}{}
		linked[link.target] = struct{}{}
	}
	for _, target := range held {
		if _, found := linked[target]; !found {
			return nil, false
		}
	}
	var scan []int
	top, next := -1, 0
	mark := func(position int) {
		if len(scan) == 0 || scan[len(scan)-1] != position {
			scan = append(scan, position)
		}
	}
	for position, block := range blocks {
		if top < 0 || block.From > blocks[top].To {
			top = position
			// A reference before this block's start stood in no top-level block of blocks.
			if next < len(candidates) && candidates[next] < block.From {
				return nil, false
			}
			for next < len(candidates) && candidates[next] < block.To {
				mark(top)
				next++
			}
		}
		if _, found := read[block.ID]; found {
			mark(top)
		}
	}
	if next < len(candidates) {
		return nil, false
	}
	return scan, true
}

// repeatedBlocks is, for each id more than one block of blocks holds, the position of the first
// block holding it, which is the node the index keys (uniqueBlocks). A derived read merged the
// stored rows against a permutation of the version's blocks by id and found them as it went
// (deriveBlocks), and a plan over a derived index plans the blocks it was derived over
// (DeriveBlockIndex), so it takes them from there and orders the same blocks no second time. A
// whole read compared no block of the version, and a plan over it builds the permutation it needs
// itself (repeatedBlockIDs).
func (i BlockIndex) repeatedBlocks(blocks []model.ArtifactBlock) map[string]int {
	if i.derived != nil {
		return i.derived.repeated
	}
	return repeatedBlockIDs(blocks)
}

// deriveBlocks streams the stored rows of the document, compares each of the version's blocks
// with the row the index holds for it and records on the index the ids the pass must read, the
// ids it must place and the ids the version no longer holds. The stream reads each
// row's id, state and parent without decoding it. While an owed or stale stand
// remains, it also compares every projected parent against the graph and retains
// mismatches for the parent planner. Other passes join nothing to the block rows.
// Rows whose text or node differs are read whole afterwards (storedBlocksOf).
//
// The buffer it takes is the passes' shared one (blockPositions): the permutation of the
// version's blocks by id, which the plan after it reads for the ids more than one block holds
// (BlockIndex.repeatedBlocks) rather than ordering the same blocks again, and beside it the block
// each of the version's blocks sits in (blockHolders), which the merge compares each row's parent
// against. A pass that finds no buffer to take builds 8 bytes a block once and no more.
func (i *BlockIndex) deriveBlocks(ctx context.Context, q store.Queryer, artifactID, markdown string, blocks []model.ArtifactBlock, queued BlockIndex) error {
	buffer := takeBlockPositions(2 * len(blocks))
	defer putBlockPositions(buffer)
	order, repeated := blockIDOrder(blocks, buffer[:0:len(blocks)])
	holders := blockHolders(blocks, repeated, buffer[len(blocks):])
	i.derived.repeated = repeated
	i.derived.rows = len(queued.blocks) > 0 || len(queued.dropped) > 0
	var sums blockSummer
	// The blocks of the version a stored row named, a bit a block: what is left are the blocks
	// the index holds no row for, which the version writes afresh.
	matched := make([]uint64, (len(blocks)+63)/64)
	query := derivedBlocksQuery
	if i.stand.owed || i.stand.stale() {
		query = derivedBlocksWithParentsQuery
		i.derived.parentsCompared = true
	}
	rows, err := q.Query(ctx, query, artifactID)
	if err != nil {
		return fmt.Errorf("stream the blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		raw := rows.RawValues()
		id, state, parent := raw[0], raw[1], raw[2]
		i.derived.rows = true
		position, held := blockPositionOf(blocks, order, id)
		if held {
			matched[position/64] |= 1 << (position % 64)
			if !holdsBlockID(blocks, holders[position], parent) ||
				i.derived.parentsCompared && string(raw[3]) != "1" {
				// A projected move or an unproved graph parent needs the full
				// parent comparison, even when the block's text did not change.
				i.derived.places(blocks[position].ID)
			}
		}
		if _, dropped := queued.dropped[string(id)]; dropped {
			// An earlier indexing of this transaction deleted the id, so the index no longer
			// holds the row the stream reads. A version that holds the id again writes it afresh.
			if held {
				i.derived.blocks[blocks[position].ID] = struct{}{}
			}
			continue
		}
		if _, overlaid := queued.blocks[string(id)]; overlaid {
			// The row that indexing left stands for the stored one; deriveQueued compares it.
			continue
		}
		if !held {
			i.derived.deleted = append(i.derived.deleted, string(id))
			continue
		}
		block := blocks[position]
		if sums.differs(markdown[block.From:block.To], state) {
			i.derived.blocks[block.ID] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("stream the blocks of %s: %w", artifactID, err)
	}
	rows.Close()
	for at, position := range order {
		if at > 0 && blocks[order[at-1]].ID == blocks[position].ID {
			continue
		}
		if matched[position/64]&(1<<(position%64)) == 0 {
			i.derived.blocks[blocks[position].ID] = struct{}{}
		}
	}
	if err := i.readDerivedRows(ctx, q, artifactID, queued); err != nil {
		return err
	}
	i.deriveQueued(markdown, blocks, order, queued, &sums)
	return nil
}

// blockPositions holds the buffer of block positions the passes share: the one buffer no pass is
// reading, the largest a pass has handed back. A pass takes it where it is big enough, builds one
// of its own where it is not, and hands back the bigger of the two once it has read it
// (deriveBlocks, repeatedBlockIDs); nothing outlives that read, and a pass running beside another
// takes none, builds its own and hands that back.
//
// It is held here rather than in a sync.Pool because the collector empties a pool, and a pass that
// finds it empty pays 8 bytes a block, 80 KB over a document of 10,000 blocks: the cost this
// buffer exists to spare, which TestAnEditsIndexAllocatesInProportion would read as the
// document's own.
var blockPositions struct {
	sync.Mutex
	held []int32
}

// takeBlockPositions is a buffer of positions positions long: the shared one where it is big
// enough, which no other pass then takes until it is handed back, and a new one otherwise.
func takeBlockPositions(positions int) []int32 {
	blockPositions.Lock()
	if held := blockPositions.held; cap(held) >= positions {
		blockPositions.held = nil
		blockPositions.Unlock()
		return held[:positions]
	}
	blockPositions.Unlock()
	return make([]int32, positions)
}

// putBlockPositions hands buffer back once its pass has read it, kept where it is bigger than the
// buffer held.
func putBlockPositions(buffer []int32) {
	blockPositions.Lock()
	if cap(buffer) > cap(blockPositions.held) {
		blockPositions.held = buffer
	}
	blockPositions.Unlock()
}

// readDerivedRows reads the rows the index holds of the blocks the comparison named, and of no
// others: each one's sum, the time it was written and whether it names the block's node, with the
// version its text last changed in where another renderer version stored that version or none
// stamped it (pmdoc.OtherRenderer), which makes the block a respell candidate (PlanBlocks). A
// block the version writes afresh has no row and answers none.
//
// The rows of the ids an earlier indexing of this transaction deleted are left out: that
// indexing's delete is queued and has not run, so the tables still answer rows the index no
// longer holds, and a version holding such an id again writes its row afresh rather than reading
// back the row that delete takes away (queued.dropped, as ReadBlockIndexOver reads it).
func (i *BlockIndex) readDerivedRows(ctx context.Context, q store.Queryer, artifactID string, queued BlockIndex) error {
	if len(i.derived.blocks) == 0 {
		return nil
	}
	stored, respellable, err := storedBlocksOf(ctx, q, artifactID, slices.Sorted(maps.Keys(i.derived.blocks)))
	if err != nil {
		return err
	}
	for id := range queued.dropped {
		delete(stored, id)
		delete(respellable, id)
	}
	maps.Copy(i.blocks, stored)
	maps.Copy(i.respellable, respellable)
	return nil
}

// blockPositionOf is the position among blocks of the first block holding id, found through the
// permutation of the version's blocks by id (blockIDOrder): the merge reads the raw bytes of a
// stored row where they stand, and the comparison against what an earlier indexing of this
// transaction left reads an id that indexing holds (compareIDBytes). The permutation holds every
// block of a repeated id, in document order, and the search answers the first of them, which is
// the node the index keys (uniqueBlocks); an id no block of the version holds finds none.
func blockPositionOf[ID string | []byte](blocks []model.ArtifactBlock, order []int32, id ID) (int, bool) {
	at, found := slices.BinarySearchFunc(order, id, func(position int32, id ID) int {
		return compareIDBytes(blocks[position].ID, id)
	})
	if !found {
		return 0, false
	}
	return int(order[at]), true
}

// blockHolders is, for each of the version's blocks, the position of the block that holds it -
// the innermost block above it that is a node of the index - and -1 for a block the document
// itself holds: where the version's own blocks put each of them, which the merge compares each
// stored row's parent_block_id against (deriveBlocks, holdsBlockID). It is written into holders,
// which is as long as blocks, and it keeps nothing but the holders open above the block it
// stands at, so nothing it holds grows with the document's blocks, only with their nesting.
//
// It is the rule placeBlocks walks, read here over every block rather than over the blocks a
// pass places, and without the store's key bound: a holder whose address is past that bound
// holds the block here and holds nothing there (versionNodes.fits), which makes the row's parent
// differ and places a block the whole pass would leave. Placing a block the store already places
// the same way states nothing (heldBlockParentDifferences), so the difference costs a row of the
// probe and no statement.
//
// repeated is the ids more than one block of the version holds (blockIDOrder): a later holder of
// such an id is no node of the index, as uniqueBlocks leaves it out, so it holds nothing and
// nothing holds it.
func blockHolders(blocks []model.ArtifactBlock, repeated map[string]int, holders []int32) []int32 {
	nodes := versionNodes{blocks: blocks, repeated: repeated}
	open := make([]int, 0, 8)
	for position, block := range blocks {
		holders[position] = -1
		if !nodes.node(position) {
			continue
		}
		for len(open) > 0 && blocks[open[len(open)-1]].To <= block.From {
			open = open[:len(open)-1]
		}
		if len(open) > 0 {
			holders[position] = int32(open[len(open)-1])
		}
		open = append(open, position)
	}
	return holders
}

// holdsBlockID reports whether parent, the parent_block_id of the row the merge is reading where
// its bytes stand, names the block at holder, which is where the version's own blocks put that
// row's block (blockHolders): a row of a block the document itself holds carries no parent, and
// holder is -1 there.
func holdsBlockID(blocks []model.ArtifactBlock, holder int32, parent []byte) bool {
	if holder < 0 {
		return len(parent) == 0
	}
	return len(parent) > 0 && compareIDBytes(blocks[holder].ID, parent) == 0
}

// deriveQueued compares the version's blocks with the rows an earlier indexing of this
// transaction left (BlockIndexing.Held), which stand for the stored rows of the ids they name: a
// block whose text that indexing wrote stands as it wrote it, and an id it wrote that the version
// no longer holds is one this pass deletes. The stream passed over the rows of the ids that
// indexing holds, so the ids it found deleted and the ids found here are two sets with nothing in
// common, and the sort below is all the order the delete needs.
func (i *BlockIndex) deriveQueued(markdown string, blocks []model.ArtifactBlock, order []int32, queued BlockIndex, sums *blockSummer) {
	for id, previous := range queued.blocks {
		position, held := blockPositionOf(blocks, order, id)
		if !held {
			i.derived.deleted = append(i.derived.deleted, id)
			continue
		}
		block := blocks[position]
		if previous.node != "" && string(sums.of(markdown[block.From:block.To])) == previous.sum {
			// The block stands as that indexing wrote it: this one reads nothing of it, and
			// carries its row on for the indexing after it (planBlockTexts' held).
			delete(i.derived.blocks, id)
			continue
		}
		i.derived.blocks[id] = struct{}{}
		i.blocks[id] = previous
		if version, respellable := queued.respellable[id]; respellable {
			i.respellable[id] = version
		}
	}
	slices.Sort(i.derived.deleted)
}

// derivedBlockColumns are read as raw bytes by the derived scan: the state ends
// in whether the row names its node, beside the text sum and projected parent.
const derivedBlockColumns = `
	select b.block_id,
	       b.text_sha256 || case when b.node_kind is not null and b.node_address is not null then '1' else '0' end,
	       b.parent_block_id`

const derivedBlocksQuery = derivedBlockColumns + `
	from document_blocks b
	where b.artifact_id = $1
`

// derivedBlocksWithParentsQuery verifies every stored projection against the
// graph during a drain or stale-index pass. The extra byte costs no per-row
// decoding or retained record. A missing parent or an extra asserted parent
// selects the block for planBlockParents, which uses the version's own parent,
// including an answered reading's ask rather than its projected block.
var derivedBlocksWithParentsQuery = derivedBlockColumns + `,
	       (select case when coalesce(bool_or(current.wanted), false)
	                              and count(*) filter (where not current.wanted) = 0
	                       then '1' else '0' end
	        from (
	            select held.to_kind = case when b.parent_block_id is null then 'artifact' else '` + BlockNodeKind + `' end
	                   and held.to_id = case when b.parent_block_id is null then a.ref_key
	                                        else a.ref_key || '#' || b.parent_block_id end as wanted
	            from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
	`t.from_kind = '`+BlockNodeKind+`' and t.from_id = a.ref_key || '#' || b.block_id
	 and t.kind = '`+graphstore.TuplePartOf+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	            ) held
	            where held.asserted
	        ) current)
	from document_blocks b
	join artifacts a on a.id = b.artifact_id
	where b.artifact_id = $1
`

// compareIDBytes compares a block id with a stored one, as strings.Compare compares two ids,
// reading the stored id where it stands: the merge reads the raw bytes of a row, which point
// into the connection's own buffer, and a conversion of them to a string would allocate a copy
// for every row it reads, since a block id runs to 256 bytes (text.MaxBlockIDBytes) and the
// stack buffer a conversion allocating nothing is given holds 32.
func compareIDBytes[ID string | []byte](id string, stored ID) int {
	shared := min(len(id), len(stored))
	for at := range shared {
		if id[at] != stored[at] {
			return cmp.Compare(id[at], stored[at])
		}
	}
	return cmp.Compare(len(id), len(stored))
}

// blockIDOrder is the version's blocks by block id in Go's byte order, each as its position among
// blocks, and the ids more than one of those blocks holds, each as the position of the first block
// holding it (repeatedBlockIDs): the permutation the derived read merges the stored rows against,
// 4 bytes a block. Blocks the index can key no row for are left out, as uniqueBlocks leaves them
// out, and every holder of a repeated id is kept, in document order, so the merge stands at the
// first of them as uniqueBlocks does. It appends into order, which its caller allocates.
func blockIDOrder(blocks []model.ArtifactBlock, order []int32) ([]int32, map[string]int) {
	for position, block := range blocks {
		if !blockIDIndexable(block.ID) {
			continue
		}
		order = append(order, int32(position))
	}
	slices.SortFunc(order, func(a, b int32) int {
		if found := strings.Compare(blocks[a].ID, blocks[b].ID); found != 0 {
			return found
		}
		return cmp.Compare(a, b)
	})
	var repeated map[string]int
	for position := 1; position < len(order); position++ {
		id := blocks[order[position]].ID
		if blocks[order[position-1]].ID != id {
			continue
		}
		if repeated == nil {
			repeated = map[string]int{}
		}
		if _, held := repeated[id]; !held {
			repeated[id] = int(order[position-1])
		}
	}
	return order, repeated
}
